package transfer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"suox/internal/core/store"
	"suox/internal/core/vfs"
)

const (
	defaultChunkSize         int64 = 1024 * 1024
	defaultWriteWorkers            = 4
	watermarkPersistStep     int64 = 2 * 1024 * 1024
	fullSnapshotPrefix             = "sha256:"
	rsyncSourceSnapshot            = "rsync-metadata"
	serverCopySourceSnapshot       = "server-copy-metadata"
)

var (
	ErrSourceModified      = errors.New("transfer: source file changed since task started")
	ErrVerifyMismatch      = errors.New("transfer: integrity checksum mismatch before commit")
	ErrInjectedCrash       = errors.New("transfer: injected fault crash")
	ErrSameSourceAndTarget = errors.New("transfer: source and destination resolve to the same path")
	ErrTargetInsideSource  = errors.New("transfer: destination cannot be inside source directory")
	errSkippedTargetExists = errors.New("transfer: target already exists; skipped")
)

type EndpointInfo struct {
	FS   vfs.FileSystem
	Site store.Site
}

type FSResolver func(endpointID string) (EndpointInfo, error)

type ProgressEvent struct {
	TaskID           string          `json:"taskId"`
	ItemID           string          `json:"itemId"`
	State            store.ItemState `json:"state"`
	RouteMode        store.RouteMode `json:"routeMode"`
	TransferredBytes int64           `json:"transferredBytes"`
	TotalBytes       int64           `json:"totalBytes"`
	BytesPerSec      int64           `json:"bytesPerSec"`
	Message          string          `json:"message,omitempty"`
}

// FaultHooks are optional test-only hooks for deterministic crash-window verification.
type FaultHooks struct {
	OnAfterChunkWrite               func(offset, length int64, committed int64) error
	OnBeforePublish                 func(item store.TransferItem) error
	OnAfterBackupMoveBeforePublish  func(item store.TransferItem) error
	OnAfterTargetRenameBeforeCommit func(item store.TransferItem) error
	OnAfterVerifyBeforeQuarantine   func(item store.TransferItem) error
	OnAfterQuarantineBeforeDeleting func(item store.TransferItem) error
	OnAfterDeleteBeforeDone         func(item store.TransferItem) error
}

type Engine struct {
	db         *store.DB
	resolve    FSResolver
	onProgress func(ProgressEvent)
	ChunkSize  int64
	Workers    int
	Faults     *FaultHooks
}

func NewEngine(db *store.DB, resolve FSResolver, onProgress func(ProgressEvent)) *Engine {
	return &Engine{
		db:         db,
		resolve:    resolve,
		onProgress: onProgress,
		ChunkSize:  defaultChunkSize,
		Workers:    defaultWriteWorkers,
	}
}

func (e *Engine) effectiveChunkSize() int64 {
	if e.ChunkSize > 0 {
		return e.ChunkSize
	}
	return defaultChunkSize
}

func (e *Engine) emit(ev ProgressEvent) {
	if e.onProgress != nil {
		e.onProgress(ev)
	}
}

// ExecuteItem runs or resumes a single TransferItem through the complete crash-safe state machine
// using SFTP/local chunked transfer.
func (e *Engine) ExecuteItem(ctx context.Context, task store.TransferTask, item store.TransferItem) (store.TransferItem, error) {
	return e.ExecuteItemWithS2S(ctx, task, item, nil)
}

// ExecuteItemWithS2S runs or resumes a single TransferItem, optionally using an active S2S direct-transfer
// transport (writing to an exclusive staging path before entering the unified §3.4 verification & commit pipeline).
func (e *Engine) ExecuteItemWithS2S(ctx context.Context, task store.TransferTask, item store.TransferItem, s2s S2STransport) (store.TransferItem, error) {
	// Older versions overwrote commit progress with Failed on transient errors.
	// The persisted intent and verification evidence let us resume safely.
	if item.State == store.StateFailed && item.VerifyMode != "" && item.ExpectedDigest != "" {
		item.State = store.StateCommitting
		if task.Kind == store.TaskMove && item.QuarantinePath != "" {
			item.State = store.StateQuarantiningSource
		}
	}
	srcEp, err := e.resolve(task.SrcEndpoint)
	if err != nil {
		return e.failItem(item, fmt.Errorf("resolve source endpoint: %w", err))
	}
	dstEp, err := e.resolve(task.DstEndpoint)
	if err != nil {
		return e.failItem(item, fmt.Errorf("resolve target endpoint: %w", err))
	}
	srcFS := srcEp.FS
	dstFS := dstEp.FS

	if item.ConflictPolicy == "" {
		item.ConflictPolicy = task.ConflictPolicy
	}

	// Defense-in-depth guard: NEVER allow source and destination to resolve to the same underlying file
	// (catches plain path equality, symlink aliases, and hard links — preventing self-overwrite + source deletion).
	if vfs.SharesNamespace(srcFS, dstFS) {
		if same, _ := srcFS.SameFile(ctx, item.SrcPath, item.DstPath); same {
			return e.failItem(item, ErrSameSourceAndTarget)
		}
	}

	// Directory item: ensure target directory exists (supports empty directories and nested empty subdirs).
	if item.IsDir {
		if item.State.IsTerminal() {
			return item, nil
		}
		if st, err := dstFS.Stat(ctx, item.DstPath); err == nil {
			if !st.IsDir {
				if item.ConflictPolicy == store.ConflictSkip {
					return e.finishSkipped(ctx, task, dstFS, item)
				}
				return e.failItem(item, fmt.Errorf("destination %q exists as non-directory", item.DstPath))
			}
		} else {
			if err := dstFS.MkdirAll(ctx, item.DstPath); err != nil {
				return e.failItem(item, fmt.Errorf("create directory %q: %w", item.DstPath, err))
			}
		}
		item.State = store.StateDone
		item.ErrorMsg = ""
		if task.Kind == store.TaskMove && srcEp.Site.ConservativeMove {
			item.State = store.StateCompletedSourceRetain
		}
		return item, e.db.UpsertItem(item)
	}

	// Older direct commits stored a full digest without distinguishing remote-only verification.
	if isCommitPhase(item.State) && item.VerifyMode == store.VerifyFullSHA256 &&
		(item.RouteMode == store.RouteS2SPush || item.RouteMode == store.RouteS2SPull) {
		item.VerifyMode = store.VerifyRemoteSHA256
	}
	// Finish an existing commit before a transport change can alter its stage path.
	switch item.State {
	case store.StateDone, store.StateCompletedSourceRetain, store.StateCompletedSourceChanged, store.StateCanceled:
		return item, nil
	case store.StateTargetCommitted, store.StateQuarantiningSource, store.StateDeletingSource:
		if task.Kind == store.TaskCopy {
			e.cleanupBackupBestEffort(ctx, dstFS, item.BackupPath)
			item.State = store.StateDone
			return item, e.db.UpsertItem(item)
		}
		return e.completeMoveSourceCleanup(ctx, srcEp, dstEp, item)
	case store.StateCommitting:
		return e.recoverOrCommit(ctx, task, srcEp, dstEp, item, false)
	}
	if task.SnapshotDownload {
		return e.downloadSnapshot(ctx, task, srcEp, dstEp, item)
	}

	useS2S := s2s != nil && (item.RouteMode == store.RouteS2SPush || item.RouteMode == store.RouteS2SPull)
	if useS2S && item.SourceSampleHash != "" && item.SourceSampleHash != rsyncSourceSnapshot && !strings.HasPrefix(item.SourceSampleHash, fullSnapshotPrefix) {
		// Older checkpoints contain a client-side sample. Continue as relay rather
		// than reading remote file bytes while still advertising direct transfer.
		useS2S = false
		item.RouteMode = store.RouteRelay
	}
	var srcEntry vfs.Entry
	sourceStatLoaded := false
	if useS2S && task.Kind == store.TaskCopy && (!srcFS.SupportsRemoteFullHash() || !dstFS.SupportsRemoteFullHash()) {
		// Regular copies can use rsync alone. Keep the legacy path for other
		// file types when the peer cannot perform remote content verification.
		srcEntry, err = srcFS.Stat(ctx, item.SrcPath)
		if err != nil {
			return e.failItem(item, fmt.Errorf("stat source: %w", err))
		}
		sourceStatLoaded = true
		if !os.FileMode(srcEntry.Mode).IsRegular() {
			useS2S = false
			item.RouteMode = store.RouteRelay
		}
	}
	s2sStageDir := dstFS.Join(dstFS.Dir(item.DstPath), fmt.Sprintf(".tuu-stage.%s", item.ID))
	s2sStageFile := dstFS.Join(s2sStageDir, dstFS.Base(item.DstPath))
	relayStageFile := dstFS.Join(dstFS.Dir(item.DstPath), fmt.Sprintf("%s.tuu-part.%s", dstFS.Base(item.DstPath), item.ID))

	if item.StagePath == "" {
		if useS2S {
			item.StagePath = s2sStageFile
		} else {
			item.StagePath = relayStageFile
		}
	} else if !useS2S && item.StagePath == s2sStageFile {
		// Cross-mode switch (S2S -> Relay): never reuse S2S staging half-file; clean it and restart from offset 0.
		_ = dstFS.Remove(ctx, s2sStageDir, true)
		item.StagePath = relayStageFile
		item.CommittedOffset = 0
		item.State = store.StateTransferring
		_ = e.db.UpsertItem(item)
	} else if useS2S && item.StagePath == relayStageFile {
		// Cross-mode switch (Relay -> S2S): never reuse Relay half-file; clean it and restart from offset 0.
		_ = dstFS.Remove(ctx, relayStageFile, false)
		item.StagePath = s2sStageFile
		item.CommittedOffset = 0
		item.State = store.StateTransferring
		_ = e.db.UpsertItem(item)
	}

	// Same-host pure rename fast path for move tasks (only when item hasn't entered two-phase states yet).
	if task.Kind == store.TaskMove && !srcEp.Site.ConservativeMove && srcFS.ID() == dstFS.ID() && item.State == store.StatePending {
		done, fastItem, fastErr := e.trySameHostFastMove(ctx, task, srcFS, item)
		if done {
			return fastItem, fastErr
		}
		item = fastItem
	}

	wasPending := item.State == store.StatePending

	// Ensure target parent directory exists.
	parentDir := dstFS.Dir(item.DstPath)
	if !isCreatedDir(ctx, dstFS.CleanPath(parentDir)) {
		if err := dstFS.MkdirAll(ctx, parentDir); err != nil {
			return e.failItem(item, fmt.Errorf("create target dir: %w", err))
		}
	}

	// Check conflict policy if official destination already exists and we are starting fresh.
	if item.CommittedOffset == 0 && wasPending {
		if item.ConflictPolicy == store.ConflictSkip || item.ConflictPolicy == store.ConflictRename {
			if _, err := dstFS.Stat(ctx, item.DstPath); err == nil {
				switch item.ConflictPolicy {
				case store.ConflictSkip:
					return e.finishSkipped(ctx, task, dstFS, item)
				case store.ConflictRename:
					item.DstPath = e.findAvailableName(ctx, dstFS, item.DstPath)
					relayStageFile = dstFS.Join(dstFS.Dir(item.DstPath), fmt.Sprintf("%s.tuu-part.%s", dstFS.Base(item.DstPath), item.ID))
					s2sStageFile = dstFS.Join(s2sStageDir, dstFS.Base(item.DstPath))
					item.StagePath = relayStageFile
					if useS2S {
						item.StagePath = s2sStageFile
					}
					_ = e.db.UpsertItem(item)
				}
			}
		}
	}

	// Inspect and validate source snapshot before transferring/resuming.
	if !sourceStatLoaded {
		srcEntry, err = srcFS.Stat(ctx, item.SrcPath)
		if err != nil {
			return e.failItem(item, fmt.Errorf("stat source: %w", err))
		}
	}
	rsyncCopy := useS2S && task.Kind == store.TaskCopy && os.FileMode(srcEntry.Mode).IsRegular()
	sameHostCopy := !useS2S && task.Kind == store.TaskCopy && item.RouteMode == store.RouteSameHostCopy && os.FileMode(srcEntry.Mode).IsRegular() && !dstEp.Site.SftpCopyFullHash
	skipPreSample := task.Kind == store.TaskCopy && !useS2S && !rsyncCopy && !sameHostCopy &&
		item.RouteMode != store.RouteSameHostCopy &&
		item.SourceSampleHash == "" && item.CommittedOffset == 0 && srcEntry.Size <= e.effectiveChunkSize()
	if err := e.captureSourceSnapshot(ctx, srcFS, &item, srcEntry, useS2S, rsyncCopy, sameHostCopy, skipPreSample); err != nil {
		return e.failItem(item, err)
	}

	fastSmallCopy := task.Kind == store.TaskCopy && task.IsDir && e.Faults == nil && !useS2S &&
		item.RouteMode != store.RouteSameHostCopy && wasPending && item.CommittedOffset == 0 &&
		srcEntry.Size <= e.effectiveChunkSize()

	// Transfer phase: S2S rsync into exclusive staging path (with automatic single-file fallback to Relay)
	// OR server-side copy OR concurrent chunked writes with contiguous committed_offset watermark.
	var streamDigest string
	if item.State != store.StateVerifying {
		item.State = store.StateTransferring
		item.ErrorMsg = ""
		if !fastSmallCopy {
			if err := e.db.UpsertItem(item); err != nil {
				return item, err
			}
		}

		if useS2S {
			if err := dstFS.MkdirAll(ctx, s2sStageDir); err != nil {
				return e.failItem(item, fmt.Errorf("create S2S stage dir: %w", err))
			}
			partialDir := fmt.Sprintf(".tuu-partial.%s", item.ID)
			s2sErr := s2s.TransferFile(ctx, item, s2sStageFile, partialDir, func(prog RsyncProgress) {
				e.emit(ProgressEvent{
					TaskID:           task.ID,
					ItemID:           item.ID,
					State:            store.StateTransferring,
					RouteMode:        s2s.Mode(),
					TransferredBytes: prog.TransferredBytes,
					TotalBytes:       item.SourceSize,
					BytesPerSec:      prog.BytesPerSec,
				})
			})
			if s2sErr != nil {
				if err := ctx.Err(); err != nil {
					return item, err
				}
				if errors.Is(s2sErr, context.Canceled) {
					return item, s2sErr
				}
				_ = s2s.Close()
				// S2S failed mid-file -> clean ONLY this item's S2S staging dir and seamlessly fall back to Relay from offset 0.
				_ = dstFS.Remove(ctx, s2sStageDir, true)
				item.RouteMode = store.RouteRelay
				item.StagePath = relayStageFile
				item.CommittedOffset = 0
				item.ErrorMsg = fmt.Sprintf("S2S fallback to local relay: %v", s2sErr)
				if rsyncCopy {
					srcEntry, err = srcFS.Stat(ctx, item.SrcPath)
					if err != nil {
						return e.failItem(item, fmt.Errorf("stat source before relay: %w", err))
					}
					if err := e.captureSourceSnapshot(ctx, srcFS, &item, srcEntry, false, false, false, false); err != nil {
						return e.failItem(item, err)
					}
					rsyncCopy = false
				}
				_ = e.db.UpsertItem(item)
				e.emit(ProgressEvent{
					TaskID:           task.ID,
					ItemID:           item.ID,
					State:            store.StateTransferring,
					RouteMode:        store.RouteRelay,
					TransferredBytes: 0,
					TotalBytes:       item.SourceSize,
					Message:          item.ErrorMsg,
				})
				useS2S = false
				item, streamDigest, err = e.transferChunks(ctx, task, srcFS, dstFS, item, os.FileMode(srcEntry.Mode).Perm(), false, false)
				if err != nil {
					if errors.Is(err, context.Canceled) {
						return item, err
					}
					return e.failItem(item, err)
				}
			} else {
				// S2S rsync succeeded into exclusive staging path; clean partial dir and advance into §3.4 verification.
				item.RouteMode = s2s.Mode()
				_ = dstFS.Remove(ctx, dstFS.Join(s2sStageDir, partialDir), true)
				item.CommittedOffset = item.SourceSize
				_ = e.db.UpsertItem(item)
			}
		} else {
			mode := os.FileMode(srcEntry.Mode)
			if task.Kind == store.TaskCopy && (item.RouteMode == store.RouteSameHostCopy || serverCopyStageDir(dstFS, item) != "") {
				item, streamDigest, err = e.transferSameServerCopy(ctx, task, srcFS, dstFS, item, relayStageFile, mode)
			} else {
				freshStage := wasPending && item.CommittedOffset == 0
				item, streamDigest, err = e.transferChunks(ctx, task, srcFS, dstFS, item, mode.Perm(), freshStage, fastSmallCopy)
			}
			if err != nil {
				if errors.Is(err, context.Canceled) {
					// Let Queue decide whether this cancellation is Pause or Cancel
					// (committed_offset is already persisted inside transferChunks).
					return item, err
				}
				return e.failItem(item, err)
			}
		}
	}

	// Pre-commit integrity verification phase.
	item.State = store.StateVerifying
	if !fastSmallCopy {
		if err := e.db.UpsertItem(item); err != nil {
			return item, err
		}
	}
	if agg := progressAggregatorFromContext(ctx); agg != nil {
		agg.UpdateItem(item.ID, item.SourceSize, item.RouteMode, store.StateTransferring)
	} else {
		e.emit(ProgressEvent{
			TaskID:           task.ID,
			ItemID:           item.ID,
			State:            store.StateVerifying,
			RouteMode:        item.RouteMode,
			TransferredBytes: item.SourceSize,
			TotalBytes:       item.SourceSize,
			Message:          "verifying integrity before commit",
		})
	}
	if rsyncCopy {
		return e.commitMetadataCopy(ctx, task, srcEp, dstEp, item, store.VerifyRsync, s2sStageDir)
	}
	if sameHostCopy && item.RouteMode == store.RouteSameHostCopy {
		return e.commitMetadataCopy(ctx, task, srcEp, dstEp, item, store.VerifyServerCopy, serverCopyStageDir(dstFS, item))
	}

	verifyMode := e.chooseVerifyMode(task, dstEp)
	if useS2S || item.RouteMode == store.RouteSameHostCopy {
		verifyMode = store.VerifyRemoteSHA256
	} else if strings.HasPrefix(item.SourceSampleHash, fullSnapshotPrefix) {
		verifyMode = store.VerifyFullSHA256
	}

	var expectedDigest string
	if streamDigest != "" && verifyMode == store.VerifyFullSHA256 && task.Kind == store.TaskCopy {
		// Fresh transfer from offset 0 already hashed every byte read from source.
		// Confirm source metadata did not change during the transfer to avoid a second full source read.
		curSrc, serr := srcFS.Stat(ctx, item.SrcPath)
		if serr != nil {
			if errors.Is(serr, context.Canceled) {
				return item, serr
			}
			return e.failItem(item, fmt.Errorf("stat source after transfer: %w", serr))
		}
		if curSrc.Size != item.SourceSize || curSrc.ModTimeUnix != item.SourceMtime {
			return e.failItem(item, ErrSourceModified)
		}
		expectedDigest = streamDigest
	} else {
		expectedDigest, err = e.computeDigest(ctx, srcFS, item.SrcPath, item.SourceSize, verifyMode)
		if err != nil {
			if errors.Is(err, context.Canceled) {
				return item, err
			}
			return e.failItem(item, fmt.Errorf("compute source digest: %w", err))
		}
	}
	if original, ok := strings.CutPrefix(item.SourceSampleHash, fullSnapshotPrefix); ok && expectedDigest != original {
		return e.failItem(item, ErrSourceModified)
	}
	stageEntry, err := dstFS.Stat(ctx, item.StagePath)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return item, err
		}
		return e.failItem(item, fmt.Errorf("stat stage file: %w", err))
	}
	if stageEntry.Size != item.SourceSize || item.CommittedOffset != item.SourceSize {
		return e.failItem(item, fmt.Errorf("%w: size mismatch (stage=%d committed=%d src=%d)", ErrVerifyMismatch, stageEntry.Size, item.CommittedOffset, item.SourceSize))
	}
	actualDigest, err := e.computeDigest(ctx, dstFS, item.StagePath, stageEntry.Size, verifyMode)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return item, err
		}
		return e.failItem(item, fmt.Errorf("compute target stage digest: %w", err))
	}
	if actualDigest != expectedDigest {
		return e.failItem(item, fmt.Errorf("%w: expected %s got %s", ErrVerifyMismatch, expectedDigest, actualDigest))
	}

	stageDir := ""
	if useS2S {
		stageDir = s2sStageDir
	} else if dir := serverCopyStageDir(dstFS, item); dir != "" {
		stageDir = dir
	}
	return e.commitVerifiedWithOpts(ctx, task, srcEp, dstEp, item, verifyMode, expectedDigest, stageDir, fastSmallCopy)
}

func (e *Engine) captureSourceSnapshot(ctx context.Context, fs vfs.FileSystem, item *store.TransferItem, entry vfs.Entry, useS2S, rsyncCopy, sameHostCopy, skipPreSample bool) error {
	previous := item.SourceSampleHash
	if previous != "" && (entry.Size != item.SourceSize || entry.ModTimeUnix != item.SourceMtime ||
		((previous == rsyncSourceSnapshot || previous == serverCopySourceSnapshot) && !os.FileMode(entry.Mode).IsRegular())) {
		return ErrSourceModified
	}
	snapshot := rsyncSourceSnapshot
	if sameHostCopy {
		snapshot = serverCopySourceSnapshot
	} else if skipPreSample {
		// Fresh single-pass copies (<= 1 chunk) stream the entire file once and verify
		// post-transfer metadata + full digest, avoiding a redundant pre-transfer SFTP read.
		snapshot = ""
	} else if !rsyncCopy {
		mode := store.VerifySampleSHA256
		if useS2S || item.RouteMode == store.RouteSameHostCopy {
			mode = store.VerifyRemoteSHA256
		} else if strings.HasPrefix(previous, fullSnapshotPrefix) {
			mode = store.VerifyFullSHA256
		}
		digest, err := e.computeDigest(ctx, fs, item.SrcPath, entry.Size, mode)
		if err != nil {
			return fmt.Errorf("hash source snapshot: %w", err)
		}
		snapshot = digest
		if mode != store.VerifySampleSHA256 {
			snapshot = fullSnapshotPrefix + digest
		}
		if previous != "" && previous != rsyncSourceSnapshot && previous != serverCopySourceSnapshot && previous != snapshot {
			return ErrSourceModified
		}
	}
	item.SourceSize = entry.Size
	item.SourceMtime = entry.ModTimeUnix
	item.SourceSampleHash = snapshot
	return nil
}

func (e *Engine) commitMetadataCopy(ctx context.Context, task store.TransferTask, srcEp, dstEp EndpointInfo, item store.TransferItem, mode store.VerifyMode, stageDir string) (store.TransferItem, error) {
	// Verify source metadata did not change while rsync / server-side cp was reading it.
	source, err := srcEp.FS.Stat(ctx, item.SrcPath)
	if err != nil {
		return e.failItem(item, fmt.Errorf("stat source after copy: %w", err))
	}
	if source.Size != item.SourceSize || source.ModTimeUnix != item.SourceMtime || !os.FileMode(source.Mode).IsRegular() {
		return e.failItem(item, ErrSourceModified)
	}
	stage, err := dstEp.FS.Stat(ctx, item.StagePath)
	if err != nil {
		return e.failItem(item, fmt.Errorf("stat copy stage: %w", err))
	}
	if stage.Size != item.SourceSize || item.CommittedOffset != item.SourceSize || !os.FileMode(stage.Mode).IsRegular() {
		return e.failItem(item, fmt.Errorf("%w: copy stage metadata does not match the source", ErrVerifyMismatch))
	}
	// For server-side copy, avoid an extra SSH Exec FileID round-trip on the normal commit path
	// (we still record metadata for stage integrity; rsync retains FileID for crash recovery).
	id := ""
	if mode == store.VerifyRsync {
		id = rsyncFileID(ctx, dstEp.FS, item.StagePath)
		if err := ctx.Err(); err != nil {
			return item, err
		}
	}
	evidence := rsyncFileMetadata(stage) + "|" + id
	return e.commitVerified(ctx, task, srcEp, dstEp, item, mode, evidence, stageDir)
}

func rsyncFileMetadata(entry vfs.Entry) string {
	return fmt.Sprintf("%d:%d:%d", entry.Size, entry.ModTimeUnix, entry.Mode)
}

func rsyncFileID(ctx context.Context, fs vfs.FileSystem, path string) string {
	if identified, ok := fs.(interface {
		FileID(context.Context, string) (string, error)
	}); ok {
		if id, err := identified.FileID(ctx, path); err == nil {
			return id
		}
	}
	return ""
}

func (e *Engine) matchesCommitEvidence(ctx context.Context, fs vfs.FileSystem, filePath string, entry vfs.Entry, item store.TransferItem, published bool) (bool, error) {
	if item.VerifyMode != store.VerifyRsync && item.VerifyMode != store.VerifyServerCopy {
		actual, err := e.computeDigest(ctx, fs, filePath, entry.Size, item.VerifyMode)
		return actual == item.ExpectedDigest, err
	}
	metadata, id, ok := strings.Cut(item.ExpectedDigest, "|")
	if !ok || (item.VerifyMode == store.VerifyRsync && published && id == "") {
		return false, errors.New("copy commit recovery requires the verified staging file identity")
	}
	if !os.FileMode(entry.Mode).IsRegular() || rsyncFileMetadata(entry) != metadata {
		return false, nil
	}
	if id == "" {
		return true, nil
	}
	actualID := rsyncFileID(ctx, fs, filePath)
	return id == actualID, ctx.Err()
}

func (e *Engine) commitVerified(ctx context.Context, task store.TransferTask, srcEp, dstEp EndpointInfo, item store.TransferItem, mode store.VerifyMode, evidence, stageDir string) (store.TransferItem, error) {
	return e.commitVerifiedWithOpts(ctx, task, srcEp, dstEp, item, mode, evidence, stageDir, false)
}

func (e *Engine) commitVerifiedWithOpts(ctx context.Context, task store.TransferTask, srcEp, dstEp EndpointInfo, item store.TransferItem, mode store.VerifyMode, evidence, stageDir string, skipCommittingPersist bool) (store.TransferItem, error) {
	// Persist committing intent and verification evidence before publishing.
	// Small directory copies (where the source is untouched) can skip the
	// intermediate committing write and persist directly upon completion.
	item.VerifyMode = mode
	item.ExpectedDigest = evidence
	item.State = store.StateCommitting
	if !skipCommittingPersist {
		if err := e.db.UpsertItem(item); err != nil {
			return item, err
		}
	}

	res, cerr := e.recoverOrCommit(ctx, task, srcEp, dstEp, item, true)
	// Clean empty staging directory best-effort after commit/skip.
	if stageDir != "" && (res.State.IsTerminal() || res.State == store.StateTargetCommitted) {
		_ = dstEp.FS.Remove(ctx, stageDir, false)
	}
	return res, cerr
}

func (e *Engine) chooseVerifyMode(task store.TransferTask, dstEp EndpointInfo) store.VerifyMode {
	// Move tasks ALWAYS require full SHA-256 (even on SFTP-only via sequential readback).
	if task.Kind == store.TaskMove {
		return store.VerifyFullSHA256
	}
	// Copy tasks use full SHA-256 when remote/local full hash is available or user opted in.
	if dstEp.FS.SupportsRemoteFullHash() || dstEp.Site.SftpCopyFullHash {
		return store.VerifyFullSHA256
	}
	return store.VerifySampleSHA256
}

func (e *Engine) computeDigest(ctx context.Context, fs vfs.FileSystem, path string, size int64, mode store.VerifyMode) (string, error) {
	switch mode {
	case store.VerifyRemoteSHA256:
		return fs.RemoteFullHash(ctx, path)
	case store.VerifyFullSHA256:
		return fs.FullHash(ctx, path)
	default:
		return fs.SampleHash(ctx, path, size)
	}
}

// trySameHostFastMove attempts a pure rename (never GNU mv).
// On generic failure (including OpenSSH mapping EXDEV -> SSH_FX_FAILURE), it inspects
// source and destination state before deciding whether to fall back to two-phase move.
func (e *Engine) trySameHostFastMove(ctx context.Context, task store.TransferTask, fs vfs.FileSystem, item store.TransferItem) (bool, store.TransferItem, error) {
	dstExists := false
	if _, err := fs.Stat(ctx, item.DstPath); err == nil {
		dstExists = true
		switch item.ConflictPolicy {
		case store.ConflictSkip:
			skipped, serr := e.finishSkipped(ctx, task, fs, item)
			return true, skipped, serr
		case store.ConflictRename:
			item.DstPath = e.findAvailableName(ctx, fs, item.DstPath)
			item.StagePath = fs.Join(fs.Dir(item.DstPath), fmt.Sprintf("%s.tuu-part.%s", fs.Base(item.DstPath), item.ID))
			_ = e.db.UpsertItem(item)
			dstExists = false
		}
	}

	var renameErr error
	if dstExists && item.ConflictPolicy == store.ConflictOverwrite {
		renameErr = fs.AtomicReplace(ctx, item.SrcPath, item.DstPath)
	} else if !dstExists {
		renameErr = fs.RenameNoReplace(ctx, item.SrcPath, item.DstPath)
	} else {
		// Policy is resume/unknown and target exists: fall through to two-phase handling.
		return false, item, nil
	}

	if renameErr == nil {
		item.RouteMode = store.RouteSameHost
		item.State = store.StateDone
		_ = e.db.UpsertItem(item)
		return true, item, nil
	}

	// Non-recoverable errors must fail immediately, never fall back to copy+delete.
	if errors.Is(renameErr, vfs.ErrPermission) || errors.Is(renameErr, vfs.ErrNotFound) {
		failed, err := e.failItem(item, fmt.Errorf("same-host rename failed: %w", renameErr))
		return true, failed, err
	}

	// Generic failure (e.g. OpenSSH SSH_FX_FAILURE for EXDEV) or unsupported AtomicReplace:
	// verify source still exists and target state is well-defined before entering two-phase flow.
	if _, err := fs.Stat(ctx, item.SrcPath); err != nil {
		failed, ferr := e.failItem(item, fmt.Errorf("same-host rename ambiguous (source stat failed after error %v): %w", renameErr, err))
		return true, failed, ferr
	}
	if _, err := fs.Stat(ctx, fs.Dir(item.DstPath)); err != nil {
		failed, ferr := e.failItem(item, fmt.Errorf("same-host rename target parent missing: %w", err))
		return true, failed, ferr
	}
	if _, err := fs.Stat(ctx, item.DstPath); err == nil && item.ConflictPolicy != store.ConflictOverwrite && item.ConflictPolicy != store.ConflictResume {
		failed, ferr := e.failItem(item, fmt.Errorf("same-host rename blocked: target exists and policy=%s", item.ConflictPolicy))
		return true, failed, ferr
	}

	// Safe to hand over to two-phase copy-verify-commit-delete state machine.
	return false, item, nil
}

func (e *Engine) transferChunks(
	ctx context.Context,
	task store.TransferTask,
	srcFS, dstFS vfs.FileSystem,
	item store.TransferItem,
	perm os.FileMode,
	freshStage bool,
	fastSmallCopy bool,
) (store.TransferItem, string, error) {
	// Reconcile persisted committed_offset against actual remote stage file size (including startOffset == 0).
	// Fresh pending items have a unique item.ID staging path and can skip the initial Stat RTT.
	startOffset := item.CommittedOffset
	if !freshStage || startOffset > 0 {
		if st, err := dstFS.Stat(ctx, item.StagePath); err == nil {
			if st.Size < startOffset {
				// Stage file externally truncated below committed_offset: restart cleanly from 0.
				startOffset = 0
				item.CommittedOffset = 0
				_ = dstFS.Truncate(ctx, item.StagePath, 0)
				_ = e.db.UpsertItem(item)
			} else if st.Size > startOffset {
				// Truncate out-of-order tail written past the contiguous watermark before resuming.
				if err := dstFS.Truncate(ctx, item.StagePath, startOffset); err != nil {
					return item, "", fmt.Errorf("truncate stage to committed offset %d: %w", startOffset, err)
				}
			}
		} else if startOffset > 0 {
			// Stage file missing despite committed_offset > 0: restart cleanly from 0.
			startOffset = 0
			item.CommittedOffset = 0
			_ = e.db.UpsertItem(item)
		}
	}

	wFile, err := dstFS.OpenWriteAt(ctx, item.StagePath, perm)
	if err != nil {
		return item, "", fmt.Errorf("open stage for write: %w", err)
	}

	if item.SourceSize == 0 {
		if !fastSmallCopy || dstFS.Kind() != vfs.EndpointLocal {
			_ = wFile.Sync()
		}
		_ = wFile.Close()
		item.CommittedOffset = 0
		emptySum := sha256.Sum256(nil)
		if fastSmallCopy {
			return item, hex.EncodeToString(emptySum[:]), nil
		}
		return item, hex.EncodeToString(emptySum[:]), e.db.UpsertItem(item)
	}

	if startOffset >= item.SourceSize {
		_ = wFile.Close()
		return item, "", nil
	}

	rFile, err := srcFS.OpenRead(ctx, item.SrcPath, startOffset)
	if err != nil {
		_ = wFile.Close()
		return item, "", fmt.Errorf("open source for read at %d: %w", startOffset, err)
	}

	var streamHash = sha256.New()
	trackStreamHash := startOffset == 0
	agg := progressAggregatorFromContext(ctx)

	chunkSize := e.effectiveChunkSize()
	remaining := item.SourceSize - startOffset

	// Fast single-pass path for small files (<= chunkSize): avoids spawning a
	// per-file write worker pool and channel for every small file in a directory.
	if remaining <= chunkSize {
		buf := make([]byte, remaining)
		n, rerr := io.ReadFull(rFile, buf)
		if rerr == nil || errors.Is(rerr, io.EOF) || errors.Is(rerr, io.ErrUnexpectedEOF) {
			asyncCloseOrSync(ctx, rFile)
		} else {
			_ = rFile.Close()
			_ = wFile.Close()
			return item, "", fmt.Errorf("read source at %d: %w", startOffset, rerr)
		}
		var writeErr error
		finalCommitted := startOffset
		if n > 0 {
			if trackStreamHash {
				_, _ = streamHash.Write(buf[:n])
			}
			nw, werr := wFile.WriteAt(buf[:n], startOffset)
			if werr != nil {
				writeErr = fmt.Errorf("write chunk at %d: %w", startOffset, werr)
			} else if nw != n {
				writeErr = fmt.Errorf("short write at %d: %d/%d", startOffset, nw, n)
			} else {
				finalCommitted = startOffset + int64(nw)
				if e.Faults != nil && e.Faults.OnAfterChunkWrite != nil {
					if ferr := e.Faults.OnAfterChunkWrite(startOffset, int64(nw), finalCommitted); ferr != nil {
						writeErr = ferr
					}
				}
			}
		}
		var syncErr error
		if !fastSmallCopy || dstFS.Kind() != vfs.EndpointLocal {
			syncErr = wFile.Sync()
		}
		closeErr := wFile.Close()
		item.CommittedOffset = finalCommitted
		if !fastSmallCopy {
			_ = e.db.UpsertItem(item)
		}
		if agg != nil {
			agg.UpdateItem(item.ID, finalCommitted, item.RouteMode, store.StateTransferring)
		} else {
			e.emit(ProgressEvent{
				TaskID:           task.ID,
				ItemID:           item.ID,
				State:            store.StateTransferring,
				RouteMode:        item.RouteMode,
				TransferredBytes: finalCommitted,
				TotalBytes:       item.SourceSize,
			})
		}
		if writeErr != nil {
			return item, "", writeErr
		}
		if ctx.Err() != nil {
			return item, "", ctx.Err()
		}
		if syncErr != nil {
			return item, "", syncErr
		}
		if closeErr != nil {
			return item, "", closeErr
		}
		digest := ""
		if trackStreamHash && finalCommitted == item.SourceSize {
			digest = hex.EncodeToString(streamHash.Sum(nil))
		}
		return item, digest, nil
	}

	workers := e.Workers
	if workers <= 0 {
		workers = defaultWriteWorkers
	}

	tracker := NewWatermarkTracker(startOffset)
	type writeJob struct {
		offset int64
		data   []byte
	}

	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()

	jobs := make(chan writeJob, workers*2)
	var firstErr error
	var errOnce sync.Once
	setErr := func(err error) {
		if err != nil {
			errOnce.Do(func() {
				firstErr = err
				cancelRun()
			})
		}
	}

	var persistMu sync.Mutex
	lastPersisted := startOffset
	lastPersistTime := time.Now()
	startedAt := time.Now()

	persistProgress := func(committed int64, force bool) {
		persistMu.Lock()
		defer persistMu.Unlock()
		now := time.Now()
		if !force && committed-lastPersisted < watermarkPersistStep && now.Sub(lastPersistTime) < 500*time.Millisecond {
			return
		}
		if committed > lastPersisted || force {
			item.CommittedOffset = committed
			_ = e.db.UpsertItem(item)
			lastPersisted = committed
			lastPersistTime = now
			if agg != nil {
				agg.UpdateItem(item.ID, committed, item.RouteMode, store.StateTransferring)
			} else {
				elapsed := now.Sub(startedAt).Seconds()
				var bps int64
				if elapsed > 0 {
					bps = int64(float64(committed-startOffset) / elapsed)
				}
				e.emit(ProgressEvent{
					TaskID:           task.ID,
					ItemID:           item.ID,
					State:            store.StateTransferring,
					RouteMode:        item.RouteMode,
					TransferredBytes: committed,
					TotalBytes:       item.SourceSize,
					BytesPerSec:      bps,
				})
			}
		}
	}

	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for job := range jobs {
				if runCtx.Err() != nil {
					continue
				}
				n, werr := wFile.WriteAt(job.data, job.offset)
				if werr != nil {
					setErr(fmt.Errorf("write chunk at %d: %w", job.offset, werr))
					continue
				}
				if n != len(job.data) {
					setErr(fmt.Errorf("short write at %d: %d/%d", job.offset, n, len(job.data)))
					continue
				}
				committed := tracker.Ack(job.offset, job.offset+int64(n))
				persistProgress(committed, false)
				if e.Faults != nil && e.Faults.OnAfterChunkWrite != nil {
					if ferr := e.Faults.OnAfterChunkWrite(job.offset, int64(n), committed); ferr != nil {
						setErr(ferr)
					}
				}
			}
		}()
	}

	// Producer reads sequentially from source and dispatches chunk jobs to concurrent write workers.
	curOff := startOffset
	for curOff < item.SourceSize && runCtx.Err() == nil {
		toRead := chunkSize
		if rem := item.SourceSize - curOff; rem < toRead {
			toRead = rem
		}
		buf := make([]byte, toRead)
		n, rerr := io.ReadFull(rFile, buf)
		if rerr != nil && !errors.Is(rerr, io.EOF) && !errors.Is(rerr, io.ErrUnexpectedEOF) {
			setErr(fmt.Errorf("read source at %d: %w", curOff, rerr))
			break
		}
		if n > 0 {
			if trackStreamHash {
				_, _ = streamHash.Write(buf[:n])
			}
			select {
			case jobs <- writeJob{offset: curOff, data: buf[:n]}:
				curOff += int64(n)
			case <-runCtx.Done():
			}
		}
		if errors.Is(rerr, io.EOF) || errors.Is(rerr, io.ErrUnexpectedEOF) {
			break
		}
	}

	close(jobs)
	wg.Wait()
	_ = rFile.Close()
	syncErr := wFile.Sync()
	closeErr := wFile.Close()

	// Persist final contiguous committed offset before returning.
	finalCommitted := tracker.Committed()
	persistProgress(finalCommitted, true)
	item.CommittedOffset = finalCommitted

	if firstErr != nil {
		return item, "", firstErr
	}
	if ctx.Err() != nil {
		return item, "", ctx.Err()
	}
	if syncErr != nil {
		return item, "", syncErr
	}
	if closeErr != nil {
		return item, "", closeErr
	}
	digest := ""
	if trackStreamHash && curOff == item.SourceSize && finalCommitted == item.SourceSize {
		digest = hex.EncodeToString(streamHash.Sum(nil))
	}
	return item, digest, nil
}

// recoverOrCommit handles both normal commit and Crash Window A recovery (state == committing).
// Always follows: persist target_committed/done FIRST, then clean up backup file.
func (e *Engine) recoverOrCommit(ctx context.Context, task store.TransferTask, srcEp, dstEp EndpointInfo, item store.TransferItem, justVerified bool) (store.TransferItem, error) {
	dstFS := dstEp.FS

	// Fast 1-RTT publish for freshly verified overwrite/resume items when POSIX
	// AtomicReplace is supported: skips redundant Stat(stage) + Stat(dst) + Lstat(dst).
	if justVerified && e.Faults == nil && item.BackupPath == "" &&
		(item.ConflictPolicy == store.ConflictOverwrite || item.ConflictPolicy == store.ConflictResume) {
		if err := dstFS.AtomicReplace(ctx, item.StagePath, item.DstPath); err == nil {
			return e.finalizeCommitted(ctx, task, srcEp, dstEp, item)
		} else if !errors.Is(err, vfs.ErrUnsupported) {
			return e.failItem(item, fmt.Errorf("atomic replace target: %w", err))
		}
	}

	stEntry, stageErr := dstFS.Stat(ctx, item.StagePath)
	if stageErr != nil && !errors.Is(stageErr, vfs.ErrNotFound) {
		return e.failItem(item, fmt.Errorf("stat stage before commit: %w", stageErr))
	}
	stageExists := stageErr == nil
	dstStat, dstErr := dstFS.Stat(ctx, item.DstPath)
	if dstErr != nil && !errors.Is(dstErr, vfs.ErrNotFound) {
		return e.failItem(item, fmt.Errorf("stat target before commit: %w", dstErr))
	}
	dstExists := dstErr == nil

	if !stageExists && dstExists {
		// Crash Window A2: rename already happened before crash; verify official target using persisted verify_mode & digest.
		if dstStat.Size != item.SourceSize {
			return e.failItem(item, fmt.Errorf("%w: committed target size %d != expected %d", ErrVerifyMismatch, dstStat.Size, item.SourceSize))
		}
		if item.VerifyMode == "" || item.ExpectedDigest == "" {
			return e.failItem(item, errors.New("committing recovery missing verify_mode or expected_digest"))
		}
		matches, err := e.matchesCommitEvidence(ctx, dstFS, item.DstPath, dstStat, item, true)
		if err != nil {
			return e.failItem(item, fmt.Errorf("verify official target during committing recovery: %w", err))
		}
		if !matches {
			return e.failItem(item, fmt.Errorf("%w: official target differs from the verified stage during committing recovery", ErrVerifyMismatch))
		}
		return e.finalizeCommitted(ctx, task, srcEp, dstEp, item)
	}

	if !stageExists && !dstExists {
		// Restore backup if one exists and fail cleanly.
		if item.BackupPath != "" {
			if _, berr := dstFS.Stat(ctx, item.BackupPath); berr == nil {
				_ = dstFS.Rename(ctx, item.BackupPath, item.DstPath)
			}
		}
		return e.failItem(item, errors.New("stage and destination both missing during commit recovery"))
	}

	// Scene A1: stage file exists. During crash recovery (!justVerified), re-verify stage
	// before publishing to guard against external tampering across restarts.
	if stEntry.Size != item.SourceSize {
		return e.failItem(item, fmt.Errorf("%w: stage size changed before publish", ErrVerifyMismatch))
	}
	if !justVerified {
		matches, err := e.matchesCommitEvidence(ctx, dstFS, item.StagePath, stEntry, item, false)
		if err != nil {
			return e.failItem(item, fmt.Errorf("re-verify stage before publish: %w", err))
		}
		if !matches {
			// If backup was already moved out of official path, restore it before failing.
			e.restoreBackupIfTargetMissing(ctx, dstFS, item)
			return e.failItem(item, fmt.Errorf("%w: stage changed after verification", ErrVerifyMismatch))
		}
	}

	if e.Faults != nil && e.Faults.OnBeforePublish != nil {
		if ferr := e.Faults.OnBeforePublish(item); ferr != nil {
			return item, ferr
		}
	}

	// Publish stage -> dstPath (re-checking conflict policy live at publish time).
	if err := e.publishStageFile(ctx, dstFS, &item, dstExists); err != nil {
		if errors.Is(err, errSkippedTargetExists) {
			return e.finishSkipped(ctx, task, dstFS, item)
		}
		return e.failItem(item, err)
	}

	if e.Faults != nil && e.Faults.OnAfterTargetRenameBeforeCommit != nil {
		if ferr := e.Faults.OnAfterTargetRenameBeforeCommit(item); ferr != nil {
			return item, ferr
		}
	}

	return e.finalizeCommitted(ctx, task, srcEp, dstEp, item)
}

func (e *Engine) publishStageFile(ctx context.Context, dstFS vfs.FileSystem, item *store.TransferItem, dstExists bool) error {
	// Strict ConflictSkip: NEVER overwrite a destination file that appeared during transfer.
	if item.ConflictPolicy == store.ConflictSkip {
		if dstExists {
			return errSkippedTargetExists
		}
		if err := dstFS.RenameNoReplace(ctx, item.StagePath, item.DstPath); err != nil {
			if errors.Is(err, vfs.ErrAlreadyExists) {
				return errSkippedTargetExists
			}
			if _, stErr := dstFS.Stat(ctx, item.DstPath); stErr == nil {
				return errSkippedTargetExists
			}
			return fmt.Errorf("publish stage (skip policy): %w", err)
		}
		return nil
	}

	// Strict ConflictRename: NEVER overwrite a destination file that appeared during transfer.
	if item.ConflictPolicy == store.ConflictRename {
		for attempt := 0; attempt < 32; attempt++ {
			if _, stErr := dstFS.Stat(ctx, item.DstPath); stErr == nil {
				item.DstPath = e.findAvailableName(ctx, dstFS, item.DstPath)
				_ = e.db.UpsertItem(*item)
			}
			err := dstFS.RenameNoReplace(ctx, item.StagePath, item.DstPath)
			if err == nil {
				return nil
			}
			if errors.Is(err, vfs.ErrAlreadyExists) {
				item.DstPath = e.findAvailableName(ctx, dstFS, item.DstPath)
				_ = e.db.UpsertItem(*item)
				continue
			}
			return fmt.Errorf("publish stage (rename policy): %w", err)
		}
		return errors.New("exceeded rename attempts due to concurrent target creation")
	}

	// If backup already moved previously (Crash Window A1 recovery) and official path is now empty, just rename stage -> dst.
	if item.BackupPath != "" && !dstExists {
		if err := dstFS.Rename(ctx, item.StagePath, item.DstPath); err != nil {
			e.restoreBackupIfTargetMissing(ctx, dstFS, *item)
			return fmt.Errorf("publish stage after backup recovery: %w", err)
		}
		return nil
	}

	if !dstExists {
		if err := dstFS.RenameNoReplace(ctx, item.StagePath, item.DstPath); err == nil {
			return nil
		}
		// Fallback to AtomicReplace only for overwrite/resume policies.
		if err := dstFS.AtomicReplace(ctx, item.StagePath, item.DstPath); err == nil {
			return nil
		}
	}

	// Target exists under overwrite/resume policy: try POSIX atomic replace first.
	err := dstFS.AtomicReplace(ctx, item.StagePath, item.DstPath)
	if err == nil {
		return nil
	}
	if !errors.Is(err, vfs.ErrUnsupported) {
		return fmt.Errorf("atomic replace target: %w", err)
	}

	// Server lacks PosixRename: perform crash-safe Backup-Swap.
	backupPath := dstFS.Join(dstFS.Dir(item.DstPath), fmt.Sprintf("%s.tuu-bak.%s", dstFS.Base(item.DstPath), item.ID))
	item.BackupPath = backupPath
	if err := e.db.UpsertItem(*item); err != nil {
		return err
	}
	if err := dstFS.RenameNoReplace(ctx, item.DstPath, backupPath); err != nil {
		return fmt.Errorf("backup existing target: %w", err)
	}
	if e.Faults != nil && e.Faults.OnAfterBackupMoveBeforePublish != nil {
		if ferr := e.Faults.OnAfterBackupMoveBeforePublish(*item); ferr != nil {
			return ferr
		}
	}
	if err := dstFS.Rename(ctx, item.StagePath, item.DstPath); err != nil {
		// Roll back backup immediately on publish failure.
		_ = dstFS.Rename(ctx, backupPath, item.DstPath)
		return fmt.Errorf("rename stage over backed-up target: %w", err)
	}
	return nil
}

func (e *Engine) finishSkipped(ctx context.Context, task store.TransferTask, dstFS vfs.FileSystem, item store.TransferItem) (store.TransferItem, error) {
	if item.StagePath != "" {
		_ = dstFS.Remove(ctx, item.StagePath, false)
	}
	item.Skipped = true
	if task.Kind == store.TaskMove {
		item.State = store.StateCompletedSourceRetain
		item.ErrorMsg = "target already exists; skipped without deleting source"
	} else {
		item.State = store.StateDone
		item.ErrorMsg = "target already exists; skipped"
	}
	_ = e.db.UpsertItem(item)
	return item, nil
}

// finalizeCommitted ALWAYS persists target_committed / done BEFORE cleaning up backup.
func (e *Engine) finalizeCommitted(ctx context.Context, task store.TransferTask, srcEp, dstEp EndpointInfo, item store.TransferItem) (store.TransferItem, error) {
	if task.Kind == store.TaskCopy {
		item.State = store.StateDone
		if batcher := itemBatcherFromContext(ctx); batcher != nil && e.Faults == nil {
			if err := batcher.Add(item); err != nil {
				return item, err
			}
		} else if err := e.db.UpsertItem(item); err != nil {
			return item, err
		}
		e.cleanupBackupBestEffort(ctx, dstEp.FS, item.BackupPath)
		if dir := serverCopyStageDir(dstEp.FS, item); dir != "" {
			_ = dstEp.FS.Remove(ctx, dir, false)
		}
		return item, nil
	}

	// Move task: persist target_committed FIRST, then clean backup, then clean source.
	item.State = store.StateTargetCommitted
	if err := e.db.UpsertItem(item); err != nil {
		return item, err
	}
	e.cleanupBackupBestEffort(ctx, dstEp.FS, item.BackupPath)
	// Re-read the source policy in case it changed while this file was transferring.
	currentSrc, err := e.resolve(task.SrcEndpoint)
	if err != nil {
		return e.failItem(item, fmt.Errorf("refresh source policy before cleanup: %w", err))
	}
	srcEp.Site.ConservativeMove = currentSrc.Site.ConservativeMove
	return e.completeMoveSourceCleanup(ctx, srcEp, dstEp, item)
}

// completeMoveSourceCleanup implements Quarantine-Verify-Unlink with full SHA-256 verification
// and crash recovery checking BOTH srcPath and quarantinePath.
func (e *Engine) completeMoveSourceCleanup(ctx context.Context, srcEp, dstEp EndpointInfo, item store.TransferItem) (store.TransferItem, error) {
	srcFS := srcEp.FS
	dstFS := dstEp.FS

	// Final defense-in-depth guard: NEVER delete a source that resolves to the same underlying file as destination
	// (protects against symlink aliases and hard links even across crash recovery).
	if vfs.SharesNamespace(srcFS, dstFS) {
		if same, _ := srcFS.SameFile(ctx, item.SrcPath, item.DstPath); same {
			return e.failItem(item, ErrSameSourceAndTarget)
		}
	}

	// Ensure any lingering backup is cleaned (target_committed is already persisted).
	e.cleanupBackupBestEffort(ctx, dstFS, item.BackupPath)

	// Step 1: Verify official target exists and matches full SHA-256 before ever touching source.
	dstStat, err := dstFS.Stat(ctx, item.DstPath)
	if err != nil {
		return e.failItem(item, fmt.Errorf("official target missing before source cleanup: %w", err))
	}
	if dstStat.Size != item.SourceSize {
		return e.failItem(item, fmt.Errorf("%w: official target size mismatch before source cleanup", ErrVerifyMismatch))
	}
	if (item.VerifyMode != store.VerifyFullSHA256 && item.VerifyMode != store.VerifyRemoteSHA256) || item.ExpectedDigest == "" {
		return e.failItem(item, errors.New("move source cleanup requires persisted full_sha256 digest"))
	}
	dstHash, err := e.computeDigest(ctx, dstFS, item.DstPath, dstStat.Size, item.VerifyMode)
	if err != nil {
		return e.failItem(item, fmt.Errorf("verify official target full hash before source cleanup: %w", err))
	}
	if dstHash != item.ExpectedDigest {
		return e.failItem(item, fmt.Errorf("%w: official target full hash mismatch before source cleanup", ErrVerifyMismatch))
	}

	if item.QuarantinePath == "" {
		item.QuarantinePath = srcFS.Join(srcFS.Dir(item.SrcPath), fmt.Sprintf("%s.tuu-del.%s", srcFS.Base(item.SrcPath), item.ID))
	}

	// Step 2: Check BOTH srcPath and quarantinePath.
	_, qErr := srcFS.Stat(ctx, item.QuarantinePath)
	if qErr != nil && !errors.Is(qErr, vfs.ErrNotFound) {
		return e.failItem(item, fmt.Errorf("stat quarantined source: %w", qErr))
	}
	quarantineExists := qErr == nil
	_, sErr := srcFS.Stat(ctx, item.SrcPath)
	if sErr != nil && !errors.Is(sErr, vfs.ErrNotFound) {
		return e.failItem(item, fmt.Errorf("stat original source: %w", sErr))
	}
	srcExists := sErr == nil

	if !quarantineExists && !srcExists {
		// Case 2: Both source and quarantine are gone (crash happened after delete, before writing done).
		item.State = store.StateDone
		item.ErrorMsg = ""
		_ = e.db.UpsertItem(item)
		return item, nil
	}

	if srcEp.Site.ConservativeMove {
		item.State = store.StateCompletedSourceRetain
		item.ErrorMsg = "target verified and committed; source retained per conservative move policy"
		if quarantineExists {
			if srcExists || srcFS.RenameNoReplace(ctx, item.QuarantinePath, item.SrcPath) != nil {
				item.ErrorMsg = fmt.Sprintf("target verified and committed; source retained at %s", item.QuarantinePath)
			}
		}
		return item, e.db.UpsertItem(item)
	}

	if !quarantineExists && srcExists {
		// Case 3: Source still at original path -> persist quarantining_source intent BEFORE renaming.
		item.State = store.StateQuarantiningSource
		if err := e.db.UpsertItem(item); err != nil {
			return item, err
		}

		if e.Faults != nil && e.Faults.OnAfterVerifyBeforeQuarantine != nil {
			if ferr := e.Faults.OnAfterVerifyBeforeQuarantine(item); ferr != nil {
				return item, ferr
			}
		}

		if err := srcFS.RenameNoReplace(ctx, item.SrcPath, item.QuarantinePath); err != nil {
			// A lost response can leave the source already quarantined. Keep the intent
			// unless we can confirm that the original is still in place.
			_, originalErr := srcFS.Stat(ctx, item.SrcPath)
			_, quarantineErr := srcFS.Stat(ctx, item.QuarantinePath)
			if originalErr != nil || !errors.Is(quarantineErr, vfs.ErrNotFound) {
				return e.failItem(item, fmt.Errorf("quarantine source: %w", err))
			}
			// Cannot isolate exclusively -> keep source safely and prompt user.
			item.State = store.StateCompletedSourceRetain
			item.ErrorMsg = fmt.Sprintf("target committed, unable to quarantine source for safe delete: %v", err)
			_ = e.db.UpsertItem(item)
			return item, nil
		}

		if e.Faults != nil && e.Faults.OnAfterQuarantineBeforeDeleting != nil {
			if ferr := e.Faults.OnAfterQuarantineBeforeDeleting(item); ferr != nil {
				return item, ferr
			}
		}
	}

	// Case 1: Quarantine file exists -> ALWAYS run FULL SHA-256 verification before deleting.
	qStat, err := srcFS.Stat(ctx, item.QuarantinePath)
	if err != nil {
		return e.failItem(item, fmt.Errorf("stat quarantined source: %w", err))
	}
	versionMatch := qStat.Size == item.SourceSize
	if versionMatch {
		qHash, herr := e.computeDigest(ctx, srcFS, item.QuarantinePath, qStat.Size, item.VerifyMode)
		if herr != nil {
			return e.failItem(item, fmt.Errorf("full hash quarantined source: %w", herr))
		}
		versionMatch = (qHash == item.ExpectedDigest)
	}

	if !versionMatch {
		// Source was replaced by a new file version before quarantine! NEVER delete.
		if _, err := srcFS.Stat(ctx, item.SrcPath); errors.Is(err, vfs.ErrNotFound) {
			_ = srcFS.RenameNoReplace(ctx, item.QuarantinePath, item.SrcPath)
			item.ErrorMsg = "target committed, but source path was replaced by a new version; restored new file and skipped delete"
		} else {
			item.ErrorMsg = fmt.Sprintf("target committed, but source changed; preserved newer file at %s", item.QuarantinePath)
		}
		item.State = store.StateCompletedSourceChanged
		_ = e.db.UpsertItem(item)
		return item, nil
	}

	// Full SHA-256 confirmed identical to original source -> persist deleting_source, delete, then done.
	item.State = store.StateDeletingSource
	if err := e.db.UpsertItem(item); err != nil {
		return item, err
	}
	if err := srcFS.Remove(ctx, item.QuarantinePath, false); err != nil && !errors.Is(err, vfs.ErrNotFound) {
		return e.failItem(item, fmt.Errorf("delete quarantined source: %w", err))
	}

	if e.Faults != nil && e.Faults.OnAfterDeleteBeforeDone != nil {
		if ferr := e.Faults.OnAfterDeleteBeforeDone(item); ferr != nil {
			return item, ferr
		}
	}

	item.State = store.StateDone
	item.ErrorMsg = ""
	if err := e.db.UpsertItem(item); err != nil {
		return item, err
	}
	return item, nil
}

func (e *Engine) cleanupBackupBestEffort(ctx context.Context, dstFS vfs.FileSystem, backupPath string) {
	if backupPath == "" {
		return
	}
	_ = dstFS.Remove(ctx, backupPath, false)
}

func (e *Engine) restoreBackupIfTargetMissing(ctx context.Context, dstFS vfs.FileSystem, item store.TransferItem) {
	if item.BackupPath == "" {
		return
	}
	if _, dstErr := dstFS.Stat(ctx, item.DstPath); errors.Is(dstErr, vfs.ErrNotFound) {
		if _, bakErr := dstFS.Stat(ctx, item.BackupPath); bakErr == nil {
			_ = dstFS.Rename(ctx, item.BackupPath, item.DstPath)
		}
	}
}

func (e *Engine) findAvailableName(ctx context.Context, fs vfs.FileSystem, dstPath string) string {
	dir := fs.Dir(dstPath)
	base := fs.Base(dstPath)
	for i := 1; i < 10000; i++ {
		candidate := fs.Join(dir, fmt.Sprintf("%s (%d)", base, i))
		if _, err := fs.Stat(ctx, candidate); errors.Is(err, vfs.ErrNotFound) {
			return candidate
		}
	}
	// The (n) series is exhausted; a bare timestamp can collide with another rename
	// in the same second, so deduplicate the fallback too.
	stamp := time.Now().Unix()
	for i := 0; i < 10000; i++ {
		candidate := fmt.Sprintf("%s.%d", dstPath, stamp)
		if i > 0 {
			candidate = fmt.Sprintf("%s.%d.%d", dstPath, stamp, i)
		}
		_, err := fs.Stat(ctx, candidate)
		if errors.Is(err, vfs.ErrNotFound) {
			return candidate
		}
		if err != nil {
			// Cannot probe further; let the commit surface the real error.
			return candidate
		}
	}
	return fmt.Sprintf("%s.%d.%d", dstPath, stamp, 10000)
}

func (e *Engine) failItem(item store.TransferItem, err error) (store.TransferItem, error) {
	if !isCommitPhase(item.State) {
		item.State = store.StateFailed
	}
	item.ErrorMsg = err.Error()
	_ = e.db.UpsertItem(item)
	return item, err
}

func isCommitPhase(state store.ItemState) bool {
	switch state {
	case store.StateCommitting, store.StateTargetCommitted, store.StateQuarantiningSource, store.StateDeletingSource:
		return true
	default:
		return false
	}
}

// ComputeBytesSHA256 is a helper for tests and callers.
func ComputeBytesSHA256(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
