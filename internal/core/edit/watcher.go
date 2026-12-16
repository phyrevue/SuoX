package edit

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	iofs "io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"suox/internal/core/transfer"
	"suox/internal/core/vfs"
)

type EditEvent struct {
	SessionID       string `json:"sessionId"`
	EndpointID      string `json:"endpointId"`
	RemotePath      string `json:"remotePath"`
	LocalPath       string `json:"localPath"`
	Status          string `json:"status"` // "downloading", "opened", "syncing", "synced", "error", "closed"
	Message         string `json:"message,omitempty"`
	DownloadedBytes int64  `json:"downloadedBytes,omitempty"`
	TotalBytes      int64  `json:"totalBytes,omitempty"`
	UpdatedAt       int64  `json:"updatedAt"`
}

type SessionInfo struct {
	ID         string `json:"id"`
	EndpointID string `json:"endpointId"`
	RemotePath string `json:"remotePath"`
	LocalPath  string `json:"localPath"`
	LastSyncAt int64  `json:"lastSyncAt"`
	SyncCount  int    `json:"syncCount"`
}

const (
	// Files larger than this with matching remote size & mtime skip re-downloading
	// on re-open when the local cache is unmodified.
	editSkipUnchangedMinSize int64 = 64 * 1024
	// Growing files larger than this verify head/tail anchors and stream only newly
	// appended bytes instead of re-downloading the whole file.
	editIncrementalMinSize int64 = 8 * 1024
	editAnchorWindow       int64 = 4096
	// Guard against Linux coarse mtime granularity (~1-4ms) for rapid in-place writes.
	localStatSettleWindow = 25 * time.Millisecond
	// 2 MiB matches 64 * 32 KiB (MaxConcurrentRequestsPerFile * MaxPacket) so pkg/sftp
	// uses its concurrent pipelined reader instead of single-packet 32 KiB io.Copy.
	editDownloadBufSize int64 = 2 * 1024 * 1024
	editMinCopyBufSize  int64 = 64 * 1024
	editUploadBufSize   int   = 1024 * 1024
	editProgressStep          = 200 * time.Millisecond

	// Cache cleanup defaults for ~/.cache/suox/edit/<sessionID>.
	DefaultCacheMaxAge   = 24 * time.Hour
	DefaultCacheMaxBytes = 256 * 1024 * 1024 // 256 MiB
	cacheRecentGrace     = 10 * time.Minute
	runtimeCleanGrace    = time.Hour
	runtimePruneInterval = 30 * time.Minute
	editCleanMarkerName  = ".suox-clean"
)

type localFileSig struct {
	size        int64
	modTimeNano int64
	info        os.FileInfo
}

func captureLocalSig(path string) (localFileSig, error) {
	st, err := os.Stat(path)
	if err != nil {
		return localFileSig{}, err
	}
	return localFileSig{
		size:        st.Size(),
		modTimeNano: st.ModTime().UnixNano(),
		info:        st,
	}, nil
}

func sameSettledLocalSig(st os.FileInfo, prev localFileSig) bool {
	if prev.info == nil || st == nil {
		return false
	}
	if st.Size() != prev.size || st.ModTime().UnixNano() != prev.modTimeNano || !os.SameFile(st, prev.info) {
		return false
	}
	return time.Since(st.ModTime()) >= localStatSettleWindow
}

type activeSession struct {
	mu            sync.Mutex
	info          SessionInfo
	lastHash      string
	hashState     []byte
	localStat     localFileSig
	remoteSize    int64
	remoteModTime int64
	cancel        context.CancelFunc
	done          chan struct{}
}

// Manager downloads remote files to isolated cache paths, opens them in the user's local editor,
// watches for saves via path-based SHA-256 polling (safe with atomic-rename editors like Neovim/VSCode),
// and uploads edits back safely using atomic temp-file staging.
type Manager struct {
	cacheRoot    string
	resolve      transfer.FSResolver
	onEvent      func(EditEvent)
	PollInterval time.Duration
	LaunchFunc   func(ctx context.Context, localPath string, editorCmd string) error

	mu          sync.Mutex
	sessions    map[string]*activeSession
	pendingDirs map[string]bool
	openLocks   map[string]*sync.Mutex
	lastPrune   time.Time
	pruneMu     sync.Mutex
	pruneWG     sync.WaitGroup
	watchWG     sync.WaitGroup
}

func resolveAndMigrateEditCache(baseCacheDir string) string {
	newRoot := filepath.Join(baseCacheDir, "suox", "edit")
	if _, err := os.Stat(newRoot); err == nil {
		return newRoot
	}
	legacyRoot := filepath.Join(baseCacheDir, "tuu-sftp", "edit")
	if _, err := os.Stat(legacyRoot); err == nil {
		if err := os.MkdirAll(filepath.Dir(newRoot), 0o700); err == nil {
			if err := os.Rename(legacyRoot, newRoot); err == nil {
				_ = os.Remove(filepath.Dir(legacyRoot))
				return newRoot
			}
		}
	}
	return newRoot
}

func NewManager(cacheRoot string, resolve transfer.FSResolver, onEvent func(EditEvent)) *Manager {
	if cacheRoot == "" {
		if dir, err := os.UserCacheDir(); err == nil && dir != "" {
			cacheRoot = resolveAndMigrateEditCache(dir)
		} else {
			cacheRoot = filepath.Join(os.TempDir(), "suox-edit")
		}
	}
	return &Manager{
		cacheRoot:    cacheRoot,
		resolve:      resolve,
		onEvent:      onEvent,
		PollInterval: 800 * time.Millisecond,
		LaunchFunc:   defaultLaunchEditor,
		sessions:     make(map[string]*activeSession),
		pendingDirs:  make(map[string]bool),
		openLocks:    make(map[string]*sync.Mutex),
	}
}

// openLock serializes the whole reuse-check-download-register sequence per
// remote file so two concurrent opens cannot create duplicate watch sessions.
func (m *Manager) openLock(key string) *sync.Mutex {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.openLocks[key] == nil {
		m.openLocks[key] = &sync.Mutex{}
	}
	return m.openLocks[key]
}

func (m *Manager) emit(ev EditEvent) {
	ev.UpdatedAt = time.Now().Unix()
	if m.onEvent != nil {
		m.onEvent(ev)
	}
}

// OpenRemoteFile downloads remotePath into a session-isolated local temp file, opens it in an editor,
// and starts watching for changes to upload back automatically.
func (m *Manager) OpenRemoteFile(ctx context.Context, endpointID, remotePath, editorCmd string) (SessionInfo, error) {
	if endpointID == "" || endpointID == "local" {
		// For local files just launch the editor directly without sync watching.
		if m.LaunchFunc != nil {
			if err := m.LaunchFunc(ctx, remotePath, editorCmd); err != nil {
				return SessionInfo{}, err
			}
		}
		return SessionInfo{
			ID:         "local-" + uuid.NewString(),
			EndpointID: "local",
			RemotePath: remotePath,
			LocalPath:  remotePath,
		}, nil
	}

	ep, err := m.resolve(endpointID)
	if err != nil {
		return SessionInfo{}, err
	}
	st, err := ep.FS.Stat(ctx, remotePath)
	if err != nil {
		return SessionInfo{}, fmt.Errorf("stat remote file: %w", err)
	}
	if st.IsDir {
		return SessionInfo{}, errors.New("cannot open directory in text editor")
	}

	// Reuse existing watch session if already open for the same endpoint + remotePath.
	lock := m.openLock(endpointID + "\x00" + remotePath)
	lock.Lock()
	defer lock.Unlock()

	m.mu.Lock()
	var existing *activeSession
	for _, s := range m.sessions {
		if s.info.EndpointID == endpointID && s.info.RemotePath == remotePath {
			existing = s
			break
		}
	}
	m.mu.Unlock()

	if existing != nil {
		if err := m.refreshExistingSession(ctx, ep.FS, existing, st); err != nil {
			return SessionInfo{}, fmt.Errorf("refresh remote file for editing: %w", err)
		}
		existing.mu.Lock()
		info := existing.info
		existing.mu.Unlock()
		if m.LaunchFunc != nil {
			_ = m.LaunchFunc(ctx, info.LocalPath, editorCmd)
		}
		return info, nil
	}

	sessionID := uuid.NewString()[:8]
	m.mu.Lock()
	m.pendingDirs[sessionID] = true
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		delete(m.pendingDirs, sessionID)
		m.mu.Unlock()
	}()

	tempDir := filepath.Join(m.cacheRoot, sessionID)
	if err := os.MkdirAll(tempDir, 0o700); err != nil {
		return SessionInfo{}, fmt.Errorf("create edit cache dir: %w", err)
	}
	baseName := filepath.Base(ep.FS.Base(remotePath))
	if baseName == "" || baseName == "." || baseName == "/" {
		baseName = "remote-file"
	}
	localPath := filepath.Join(tempDir, baseName)

	// Download initial contents cleanly and keep the SHA-256 state for future incremental appends.
	dl, err := downloadToLocal(ctx, ep.FS, remotePath, localPath, st.Size, m.downloadProgressEmitter(sessionID, endpointID, remotePath, localPath, 0, st.Size))
	if err != nil {
		_ = os.RemoveAll(tempDir)
		return SessionInfo{}, fmt.Errorf("download remote file for editing: %w", err)
	}

	watchCtx, cancel := context.WithCancel(context.Background())
	sess := &activeSession{
		info: SessionInfo{
			ID:         sessionID,
			EndpointID: endpointID,
			RemotePath: remotePath,
			LocalPath:  localPath,
		},
		lastHash:      dl.hash,
		hashState:     dl.hashState,
		localStat:     dl.localStat,
		remoteSize:    dl.size,
		remoteModTime: st.ModTimeUnix,
		cancel:        cancel,
		done:          make(chan struct{}),
	}

	if m.LaunchFunc != nil {
		if err := m.LaunchFunc(ctx, localPath, editorCmd); err != nil {
			cancel()
			_ = os.RemoveAll(tempDir)
			return SessionInfo{}, fmt.Errorf("launch local editor: %w", err)
		}
	}
	info := sess.info
	m.mu.Lock()
	m.sessions[sessionID] = sess
	delete(m.pendingDirs, sessionID)
	m.mu.Unlock()

	m.emit(EditEvent{
		SessionID:  sessionID,
		EndpointID: endpointID,
		RemotePath: remotePath,
		LocalPath:  localPath,
		Status:     "opened",
		Message:    "Opened in local editor; changes will upload automatically on save",
	})

	m.watchWG.Add(1)
	go m.watchLoop(watchCtx, sess)
	m.maybePruneRuntime()
	return info, nil
}

func (m *Manager) ListSessions() []SessionInfo {
	m.mu.Lock()
	sessions := make([]*activeSession, 0, len(m.sessions))
	for _, s := range m.sessions {
		sessions = append(sessions, s)
	}
	m.mu.Unlock()
	out := make([]SessionInfo, 0, len(sessions))
	for _, s := range sessions {
		s.mu.Lock()
		out = append(out, s.info)
		s.mu.Unlock()
	}
	return out
}

func (m *Manager) StopSession(sessionID string) {
	m.mu.Lock()
	s, ok := m.sessions[sessionID]
	if ok {
		delete(m.sessions, sessionID)
	}
	m.mu.Unlock()
	if ok {
		s.cancel()
		// The external editor can still have unsaved changes or be in the middle of a save.
		// Keep its working file at the same path after stopping tracking or closing the app.
		m.emit(EditEvent{
			SessionID:  sessionID,
			EndpointID: s.info.EndpointID,
			RemotePath: s.info.RemotePath,
			LocalPath:  s.info.LocalPath,
			Status:     "closed",
			Message:    fmt.Sprintf("Stopped automatic uploads. Local copy retained at %s", s.info.LocalPath),
		})
	}
}

func (m *Manager) CloseAll() {
	m.mu.Lock()
	ids := make([]string, 0, len(m.sessions))
	sessions := make([]*activeSession, 0, len(m.sessions))
	for id, s := range m.sessions {
		ids = append(ids, id)
		sessions = append(sessions, s)
	}
	m.mu.Unlock()
	for _, id := range ids {
		m.StopSession(id)
	}
	// Briefly wait for all stopped watch loops (including sessions stopped earlier
	// via StopSession) to finish writing clean-session markers and any in-flight
	// background cache prune to finish before shutdown or test teardown.
	done := make(chan struct{})
	go func() {
		for _, s := range sessions {
			if s.done != nil {
				<-s.done
			}
		}
		m.watchWG.Wait()
		m.pruneWG.Wait()
		close(done)
	}()
	timer := time.NewTimer(500 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
	}
}

func (m *Manager) watchLoop(ctx context.Context, sess *activeSession) {
	defer func() {
		m.markSessionCleanIfUnmodified(sess)
		if sess.done != nil {
			close(sess.done)
		}
		m.watchWG.Done()
	}()
	interval := m.PollInterval
	if interval <= 0 {
		interval = 800 * time.Millisecond
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	failures := 0
	var retryAt time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if time.Now().Before(retryAt) {
				continue
			}

			sess.mu.Lock()
			st, statErr := os.Stat(sess.info.LocalPath)
			if statErr != nil {
				// Editor may be mid atomic-rename save; retry on next tick.
				sess.mu.Unlock()
				continue
			}
			// Fast path: skip reading/hashing the local file when stat metadata is unchanged.
			if sameSettledLocalSig(st, sess.localStat) {
				sess.mu.Unlock()
				continue
			}

			curHash, curState, err := fileSHA256WithState(sess.info.LocalPath)
			if err != nil {
				sess.mu.Unlock()
				continue
			}
			curSig, sigErr := captureLocalSig(sess.info.LocalPath)
			if curHash == sess.lastHash {
				if sigErr == nil {
					sess.localStat = curSig
				}
				sess.mu.Unlock()
				continue
			}

			m.emit(EditEvent{
				SessionID:  sess.info.ID,
				EndpointID: sess.info.EndpointID,
				RemotePath: sess.info.RemotePath,
				LocalPath:  sess.info.LocalPath,
				Status:     "syncing",
				Message:    "Save detected, uploading changes...",
			})

			if syncErr := m.syncBack(ctx, sess, curHash); syncErr != nil {
				sess.mu.Unlock()
				if ctx.Err() != nil {
					return
				}
				failures++
				delay := uploadRetryDelay(interval, failures)
				retryAt = time.Now().Add(delay)
				m.emit(EditEvent{
					SessionID:  sess.info.ID,
					EndpointID: sess.info.EndpointID,
					RemotePath: sess.info.RemotePath,
					LocalPath:  sess.info.LocalPath,
					Status:     "error",
					Message:    fmt.Sprintf("Auto-upload failed: %v (retry in %s)", syncErr, delay),
				})
				continue
			}

			failures = 0
			retryAt = time.Time{}
			sess.lastHash = curHash
			sess.hashState = curState
			if sigErr == nil {
				sess.localStat = curSig
			}
			sess.info.LastSyncAt = time.Now().Unix()
			sess.info.SyncCount++
			sess.mu.Unlock()

			m.emit(EditEvent{
				SessionID:  sess.info.ID,
				EndpointID: sess.info.EndpointID,
				RemotePath: sess.info.RemotePath,
				LocalPath:  sess.info.LocalPath,
				Status:     "synced",
				Message:    fmt.Sprintf("Uploaded %s", filepath.Base(sess.info.RemotePath)),
			})
		}
	}
}

// refreshExistingSession updates an already-watched local copy from remote when
// the user has no unsynced local modifications.
//   - Unchanged large remote files skip downloading altogether (0 bytes).
//   - Growing append-only files verify head/tail anchors and stream only newly
//     appended bytes while continuing the saved SHA-256 state.
//   - Truncated or rewritten files fall back cleanly to a full download.
func (m *Manager) refreshExistingSession(ctx context.Context, fs vfs.FileSystem, sess *activeSession, remoteStat vfs.Entry) error {
	sess.mu.Lock()
	defer sess.mu.Unlock()

	localPath := sess.info.LocalPath
	remotePath := sess.info.RemotePath

	localStat, statErr := os.Stat(localPath)
	localMissing := os.IsNotExist(statErr)
	if statErr != nil && !localMissing {
		return statErr
	}

	// Preserve unsynced local edits: never overwrite a modified local copy.
	if !localMissing && !sameSettledLocalSig(localStat, sess.localStat) {
		curHash, curState, err := fileSHA256WithState(localPath)
		if err != nil {
			return err
		}
		if curHash != sess.lastHash {
			return nil
		}
		if sig, err := captureLocalSig(localPath); err == nil {
			sess.localStat = sig
		}
		sess.hashState = curState
	}

	// Fast path 1: large remote file unchanged -> 0 network bytes.
	if !localMissing &&
		remoteStat.Size == sess.remoteSize &&
		remoteStat.ModTimeUnix == sess.remoteModTime &&
		sess.remoteSize > editSkipUnchangedMinSize {
		return nil
	}

	// Fast path 2: remote file grew -> verify head/tail anchors and append only the delta.
	if !localMissing &&
		remoteStat.Size > sess.remoteSize &&
		sess.remoteSize > editIncrementalMinSize &&
		localStat.Size() == sess.remoteSize &&
		len(sess.hashState) > 0 {
		if ok, err := verifyRemotePrefixAnchors(ctx, fs, remotePath, localPath, sess.remoteSize); err == nil && ok {
			deltaTotal := remoteStat.Size - sess.remoteSize
			dl, err := appendRemoteDelta(
				ctx,
				fs,
				remotePath,
				localPath,
				sess.remoteSize,
				sess.hashState,
				deltaTotal,
				m.downloadProgressEmitter(sess.info.ID, sess.info.EndpointID, remotePath, localPath, 0, deltaTotal),
			)
			if err == nil {
				sess.lastHash = dl.hash
				sess.hashState = dl.hashState
				sess.localStat = dl.localStat
				sess.remoteSize = dl.size
				sess.remoteModTime = remoteStat.ModTimeUnix
				return nil
			}
		}
	}

	// Fallback: full download (small file, truncated/rewritten file, or missing local copy).
	if err := os.MkdirAll(filepath.Dir(localPath), 0o700); err != nil {
		return err
	}
	dl, err := downloadToLocal(
		ctx,
		fs,
		remotePath,
		localPath,
		remoteStat.Size,
		m.downloadProgressEmitter(sess.info.ID, sess.info.EndpointID, remotePath, localPath, 0, remoteStat.Size),
	)
	if err != nil {
		return err
	}
	sess.lastHash = dl.hash
	sess.hashState = dl.hashState
	sess.localStat = dl.localStat
	sess.remoteSize = dl.size
	sess.remoteModTime = remoteStat.ModTimeUnix
	return nil
}

// syncBack stages the edited file and publishes it only if the remote version
// still matches the version this session downloaded or last uploaded.
func (m *Manager) syncBack(ctx context.Context, sess *activeSession, expectedHash string) error {
	ep, err := m.resolve(sess.info.EndpointID)
	if err != nil {
		return err
	}
	dstFS := ep.FS
	remotePath := sess.info.RemotePath

	// Stream the local file: edited files can be arbitrarily large, so neither the
	// hash pass nor the upload may hold the whole content in memory.
	localFile, err := os.Open(sess.info.LocalPath)
	if err != nil {
		return err
	}
	defer func() { _ = localFile.Close() }()
	localStat, err := localFile.Stat()
	if err != nil {
		return err
	}
	localSize := localStat.Size()
	hasher := sha256.New()
	if _, err := io.Copy(hasher, localFile); err != nil {
		return err
	}
	// Re-verify bytes match expectedHash (prevents mid-write race).
	if hex.EncodeToString(hasher.Sum(nil)) != expectedHash {
		return errors.New("local file changed while reading; will retry next tick")
	}
	remoteHash, err := dstFS.FullHash(ctx, remotePath)
	if err != nil {
		return fmt.Errorf("check remote version (local changes kept at %s): %w", sess.info.LocalPath, err)
	}
	if remoteHash == expectedHash {
		// An earlier publish may have succeeded even if its response was lost.
		sess.remoteSize = localSize
		if st, err := dstFS.Stat(ctx, remotePath); err == nil {
			sess.remoteModTime = st.ModTimeUnix
		}
		return nil
	}
	if remoteHash != sess.lastHash {
		return fmt.Errorf("remote file changed since the last sync; local changes kept at %s", sess.info.LocalPath)
	}

	var mode os.FileMode = 0o644
	if st, err := dstFS.Stat(ctx, remotePath); err == nil {
		if p := os.FileMode(st.Mode).Perm(); p != 0 {
			mode = p
		}
	}

	editTag := uuid.NewString()
	stagePath := remotePath + ".tuu-edit." + editTag

	journalDir := filepath.Dir(sess.info.LocalPath)
	journal := editJournal{
		EndpointID: sess.info.EndpointID,
		RemotePath: remotePath,
		LocalPath:  sess.info.LocalPath,
		StagePath:  stagePath,
	}
	if err := writeEditJournal(journalDir, journal); err != nil {
		return fmt.Errorf("record edit recovery journal: %w", err)
	}

	w, err := dstFS.OpenWriteAt(ctx, stagePath, mode)
	if err != nil {
		return err
	}
	// Cleanup must survive cancellation, otherwise a canceled upload leaves its
	// stage file behind on the remote host.
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = dstFS.Remove(cleanupCtx, stagePath, false)
	}()
	if _, err := localFile.Seek(0, io.SeekStart); err != nil {
		_ = w.Close()
		return err
	}
	buf := make([]byte, editUploadBufSize)
	var off int64
	for {
		n, rerr := localFile.Read(buf)
		if n > 0 {
			if _, werr := w.WriteAt(buf[:n], off); werr != nil {
				_ = w.Close()
				return werr
			}
			off += int64(n)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			_ = w.Close()
			return rerr
		}
	}
	if err := w.Sync(); err != nil {
		_ = w.Close()
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}

	// Verify uploaded stage integrity before replacing official remote file.
	stEntry, err := dstFS.Stat(ctx, stagePath)
	if err != nil || stEntry.Size != localSize {
		return errors.New("uploaded stage size verification failed")
	}
	stageHash, err := dstFS.FullHash(ctx, stagePath)
	if err != nil {
		return fmt.Errorf("hash uploaded edit: %w", err)
	}
	if stageHash != expectedHash {
		return errors.New("uploaded stage SHA-256 verification failed")
	}

	// Hold the exact remote version we would replace. Publish and rollback without
	// overwriting a file another writer may have created at the original path.
	backupPath := remotePath + ".tuu-bak." + editTag
	journal.BackupPath = backupPath
	if err := writeEditJournal(journalDir, journal); err != nil {
		return fmt.Errorf("record edit recovery journal: %w", err)
	}
	if err := dstFS.RenameNoReplace(ctx, remotePath, backupPath); err != nil {
		return fmt.Errorf("reserve remote version (check backup at %s): %w", backupPath, err)
	}
	rollback := func(cause error) error {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := dstFS.RenameNoReplace(cleanupCtx, backupPath, remotePath); err != nil {
			return fmt.Errorf("%w; remote backup kept at %s (restore failed: %v)", cause, backupPath, err)
		}
		_ = os.Remove(filepath.Join(journalDir, editJournalName))
		return cause
	}
	backupHash, err := dstFS.FullHash(ctx, backupPath)
	if err != nil {
		return rollback(fmt.Errorf("check reserved remote version: %w", err))
	}
	if backupHash != sess.lastHash {
		return rollback(fmt.Errorf("remote file changed during upload; local changes kept at %s", sess.info.LocalPath))
	}
	if err := dstFS.RenameNoReplace(ctx, stagePath, remotePath); err != nil {
		return rollback(fmt.Errorf("publish edit: %w", err))
	}
	_ = dstFS.Remove(ctx, backupPath, false)
	_ = os.Remove(filepath.Join(journalDir, editJournalName))
	sess.remoteSize = localSize
	if st, err := dstFS.Stat(ctx, remotePath); err == nil {
		sess.remoteModTime = st.ModTimeUnix
	}
	return nil
}

type downloadResult struct {
	hash      string
	hashState []byte
	size      int64
	localStat localFileSig
}

func marshalHashState(h hash.Hash) []byte {
	if m, ok := h.(encoding.BinaryMarshaler); ok {
		if b, err := m.MarshalBinary(); err == nil {
			return b
		}
	}
	return nil
}

func (m *Manager) downloadProgressEmitter(sessionID, endpointID, remotePath, localPath string, baseOffset, total int64) func(int64) {
	if m.onEvent == nil {
		return nil
	}
	var lastEmit time.Time
	return func(copied int64) {
		now := time.Now()
		if !lastEmit.IsZero() && now.Sub(lastEmit) < editProgressStep && (total <= 0 || baseOffset+copied < total) {
			return
		}
		lastEmit = now
		m.emit(EditEvent{
			SessionID:       sessionID,
			EndpointID:      endpointID,
			RemotePath:      remotePath,
			LocalPath:       localPath,
			Status:          "downloading",
			DownloadedBytes: baseOffset + copied,
			TotalBytes:      total,
		})
	}
}

func editCopyBufLen(expectedBytes int64) int {
	size := editDownloadBufSize
	if expectedBytes > 0 && expectedBytes < size {
		size = expectedBytes
		if size < editMinCopyBufSize {
			size = editMinCopyBufSize
		}
	}
	return int(size)
}

func copyWithBufferAndProgress(ctx context.Context, dst io.Writer, src io.Reader, expectedBytes int64, onProgress func(int64)) (int64, error) {
	buf := make([]byte, editCopyBufLen(expectedBytes))
	var written int64
	for {
		if err := ctx.Err(); err != nil {
			return written, err
		}
		nr, rerr := src.Read(buf)
		if nr > 0 {
			nw, werr := dst.Write(buf[:nr])
			if nw > 0 {
				written += int64(nw)
			}
			if werr != nil {
				return written, werr
			}
			if nr != nw {
				return written, io.ErrShortWrite
			}
			if onProgress != nil {
				onProgress(written)
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				return written, nil
			}
			return written, rerr
		}
	}
}

func downloadToLocal(ctx context.Context, fs vfs.FileSystem, remotePath, localPath string, expectedBytes int64, onProgress func(int64)) (downloadResult, error) {
	rc, err := fs.OpenRead(ctx, remotePath, 0)
	if err != nil {
		return downloadResult{}, err
	}
	defer rc.Close()

	f, err := os.OpenFile(localPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return downloadResult{}, err
	}
	h := sha256.New()
	n, err := copyWithBufferAndProgress(ctx, io.MultiWriter(f, h), rc, expectedBytes, onProgress)
	if err != nil {
		_ = f.Close()
		return downloadResult{}, err
	}
	if err := f.Close(); err != nil {
		return downloadResult{}, err
	}
	sig, err := captureLocalSig(localPath)
	if err != nil {
		return downloadResult{}, err
	}
	return downloadResult{
		hash:      hex.EncodeToString(h.Sum(nil)),
		hashState: marshalHashState(h),
		size:      n,
		localStat: sig,
	}, nil
}

func verifyRemotePrefixAnchors(ctx context.Context, fs vfs.FileSystem, remotePath, localPath string, oldSize int64) (bool, error) {
	if oldSize < editAnchorWindow {
		return false, nil
	}
	localFile, err := os.Open(localPath)
	if err != nil {
		return false, err
	}
	defer localFile.Close()

	offsets := []int64{0}
	tailOff := oldSize - editAnchorWindow
	if tailOff > 0 {
		offsets = append(offsets, tailOff)
	}
	localBuf := make([]byte, editAnchorWindow)
	remoteBuf := make([]byte, editAnchorWindow)

	for _, off := range offsets {
		if _, err := localFile.ReadAt(localBuf, off); err != nil {
			return false, err
		}
		rc, err := fs.OpenRead(ctx, remotePath, off)
		if err != nil {
			return false, err
		}
		_, rerr := io.ReadFull(rc, remoteBuf)
		_ = rc.Close()
		if rerr != nil {
			return false, rerr
		}
		if !bytes.Equal(localBuf, remoteBuf) {
			return false, nil
		}
	}
	return true, nil
}

func appendRemoteDelta(ctx context.Context, fs vfs.FileSystem, remotePath, localPath string, oldSize int64, prevHashState []byte, expectedDelta int64, onProgress func(int64)) (downloadResult, error) {
	h := sha256.New()
	u, ok := h.(encoding.BinaryUnmarshaler)
	if !ok {
		return downloadResult{}, errors.New("sha256 state restore unsupported")
	}
	if err := u.UnmarshalBinary(prevHashState); err != nil {
		return downloadResult{}, err
	}

	rc, err := fs.OpenRead(ctx, remotePath, oldSize)
	if err != nil {
		return downloadResult{}, err
	}
	defer rc.Close()

	f, err := os.OpenFile(localPath, os.O_WRONLY, 0o600)
	if err != nil {
		return downloadResult{}, err
	}
	if _, err := f.Seek(oldSize, io.SeekStart); err != nil {
		_ = f.Close()
		return downloadResult{}, err
	}
	n, err := copyWithBufferAndProgress(ctx, io.MultiWriter(f, h), rc, expectedDelta, onProgress)
	if err != nil {
		_ = f.Truncate(oldSize)
		_ = f.Close()
		return downloadResult{}, err
	}
	if err := f.Close(); err != nil {
		return downloadResult{}, err
	}
	sig, err := captureLocalSig(localPath)
	if err != nil {
		return downloadResult{}, err
	}
	return downloadResult{
		hash:      hex.EncodeToString(h.Sum(nil)),
		hashState: marshalHashState(h),
		size:      oldSize + n,
		localStat: sig,
	}, nil
}

func fileSHA256WithState(path string) (string, []byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", nil, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", nil, err
	}
	return hex.EncodeToString(h.Sum(nil)), marshalHashState(h), nil
}

type EditorCandidate struct {
	Name     string `json:"name"`
	Command  string `json:"command"`
	Category string `json:"category"` // "editor" or "app"
}

// DetectLocalEditors probes PATH for common GUI/terminal editors and viewers so
// Settings and the Open With dialog can offer one-click choices.
func DetectLocalEditors() []EditorCandidate {
	candidates := []EditorCandidate{
		{Name: "VS Code", Command: "code", Category: "editor"},
		{Name: "Cursor", Command: "cursor", Category: "editor"},
		{Name: "Zed", Command: "zed", Category: "editor"},
		{Name: "Zed (zeditor)", Command: "zeditor", Category: "editor"},
		{Name: "VSCodium", Command: "codium", Category: "editor"},
		{Name: "Neovide", Command: "neovide", Category: "editor"},
		{Name: "Kate", Command: "kate", Category: "editor"},
		{Name: "Sublime Text", Command: "subl", Category: "editor"},
		{Name: "GNOME Text Editor", Command: "gnome-text-editor", Category: "editor"},
		{Name: "Gedit", Command: "gedit", Category: "editor"},
		{Name: "Mousepad", Command: "mousepad", Category: "editor"},
		{Name: "Geany", Command: "geany", Category: "editor"},
		{Name: "Leafpad", Command: "leafpad", Category: "editor"},
		{Name: "Neovim", Command: "nvim", Category: "editor"},
		{Name: "Vim", Command: "vim", Category: "editor"},
		{Name: "Helix", Command: "hx", Category: "editor"},
		{Name: "Nano", Command: "nano", Category: "editor"},
		{Name: "Emacs", Command: "emacs", Category: "editor"},
		// Secondary viewers / general apps shown in "Open With"
		{Name: "Firefox", Command: "firefox", Category: "app"},
		{Name: "Chromium", Command: "chromium", Category: "app"},
		{Name: "Google Chrome", Command: "google-chrome-stable", Category: "app"},
		{Name: "LibreOffice", Command: "libreoffice", Category: "app"},
		{Name: "VLC", Command: "vlc", Category: "app"},
		{Name: "MPV", Command: "mpv", Category: "app"},
		{Name: "Okular", Command: "okular", Category: "app"},
		{Name: "Evince", Command: "evince", Category: "app"},
		{Name: "Zathura", Command: "zathura", Category: "app"},
		{Name: "Image Viewer (loupe)", Command: "loupe", Category: "app"},
		{Name: "Image Viewer (eog)", Command: "eog", Category: "app"},
		{Name: "imv", Command: "imv", Category: "app"},
	}
	found := make([]EditorCandidate, 0, 10)
	seenCmd := make(map[string]bool)
	for _, c := range candidates {
		if seenCmd[c.Command] {
			continue
		}
		if _, err := exec.LookPath(c.Command); err == nil {
			seenCmd[c.Command] = true
			found = append(found, c)
		}
	}
	return found
}

// preferredTextExtensions lists extensions that should always open in a text
// editor under "System Default" instead of falling back to a browser via xdg-open.
var preferredTextExtensions = map[string]bool{
	"txt": true, "log": true, "out": true, "err": true, "md": true, "mdx": true,
	"rst": true, "org": true, "tex": true, "bib": true,
	"toml": true, "yaml": true, "yml": true, "json": true, "jsonc": true, "jsonl": true,
	"ini": true, "cfg": true, "conf": true, "config": true, "properties": true, "env": true,
	"kdl": true, "nix": true, "service": true, "timer": true, "desktop": true,
	"sh": true, "bash": true, "zsh": true, "fish": true, "ps1": true, "bat": true,
	"slurm": true, "sbatch": true, "pbs": true,
	"py": true, "pyi": true, "js": true, "jsx": true, "ts": true, "tsx": true,
	"mjs": true, "cjs": true, "go": true, "rs": true, "c": true, "h": true,
	"cc": true, "cpp": true, "cxx": true, "hpp": true, "cu": true, "cuh": true,
	"java": true, "kt": true, "rb": true, "php": true, "lua": true, "zig": true,
	"r": true, "jl": true, "f90": true, "f95": true, "sql": true, "csv": true, "tsv": true,
	"css": true, "scss": true, "less": true, "xml": true, "vue": true, "svelte": true,
}

func shouldPreferTextEditor(localPath string) bool {
	if info, err := os.Stat(localPath); err == nil && info.Size() == 0 {
		// Linux xdg-open classifies 0-byte files as application/x-zerosize and often
		// delegates them to the web browser. Always prefer a text editor instead.
		return true
	}
	base := strings.ToLower(filepath.Base(localPath))
	switch base {
	case "makefile", "gnumakefile", "dockerfile", "cmakelists.txt", "justfile",
		"license", "readme", ".gitignore", ".dockerignore", ".editorconfig", ".env":
		return true
	}
	if strings.HasPrefix(base, ".env.") {
		return true
	}
	ext := strings.TrimPrefix(filepath.Ext(base), ".")
	return preferredTextExtensions[ext]
}

// desktopTextEditorFromXDG resolves the user's configured Linux text/plain handler
// (e.g. "mousepad.desktop" -> "mousepad") without falling back to a browser.
func desktopTextEditorFromXDG(lookPath func(string) (string, error)) string {
	xdgMime, err := lookPath("xdg-mime")
	if err != nil {
		return ""
	}
	out, err := exec.Command(xdgMime, "query", "default", "text/plain").Output()
	if err != nil {
		return ""
	}
	desktopID := strings.ToLower(strings.TrimSpace(string(out)))
	if desktopID == "" {
		return ""
	}
	knownDesktopToCmd := []struct {
		substr string
		cmd    string
	}{
		{"mousepad", "mousepad"},
		{"kate", "kate"},
		{"gedit", "gedit"},
		{"texteditor", "gnome-text-editor"},
		{"code-oss", "code"},
		{"code.desktop", "code"},
		{"codium", "codium"},
		{"cursor", "cursor"},
		{"zed", "zed"},
		{"zeditor", "zeditor"},
		{"sublime", "subl"},
		{"geany", "geany"},
		{"leafpad", "leafpad"},
		{"neovide", "neovide"},
		{"emacs", "emacs"},
		{"nvim", "nvim"},
		{"vim", "vim"},
	}
	for _, entry := range knownDesktopToCmd {
		if strings.Contains(desktopID, entry.substr) {
			if _, err := lookPath(entry.cmd); err == nil {
				return entry.cmd
			}
		}
	}
	return ""
}

func resolveFallbackTextEditor(lookPath func(string) (string, error)) string {
	// 1. Respect system text/plain desktop handler (e.g. Mousepad/Kate/Gedit) first.
	if cmd := desktopTextEditorFromXDG(lookPath); cmd != "" {
		return cmd
	}
	// 2. Respect explicit VISUAL / EDITOR environment variables.
	for _, envKey := range []string{"VISUAL", "EDITOR"} {
		if ed := strings.TrimSpace(os.Getenv(envKey)); ed != "" {
			return ed
		}
	}
	// 3. Fall back to the first installed GUI text editor, then terminal editors.
	preferred := []string{
		"mousepad", "gnome-text-editor", "kate", "gedit", "geany", "leafpad",
		"code", "cursor", "zed", "zeditor", "codium", "subl", "neovide",
		"nvim", "vim", "hx", "nano", "emacs",
	}
	for _, bin := range preferred {
		if _, err := lookPath(bin); err == nil {
			return bin
		}
	}
	return ""
}

// splitCommandArgs splits a command string into argv tokens while honoring
// single quotes, double quotes, and backslash escapes.
func splitCommandArgs(raw string) []string {
	var args []string
	var cur strings.Builder
	inSingle := false
	inDouble := false
	escaped := false
	hasToken := false

	for _, r := range raw {
		if escaped {
			cur.WriteRune(r)
			escaped = false
			hasToken = true
			continue
		}
		if r == '\\' && !inSingle {
			escaped = true
			continue
		}
		if r == '\'' && !inDouble {
			inSingle = !inSingle
			hasToken = true
			continue
		}
		if r == '"' && !inSingle {
			inDouble = !inDouble
			hasToken = true
			continue
		}
		if !inSingle && !inDouble && (r == ' ' || r == '\t' || r == '\n') {
			if hasToken {
				args = append(args, cur.String())
				cur.Reset()
				hasToken = false
			}
			continue
		}
		cur.WriteRune(r)
		hasToken = true
	}
	if hasToken {
		args = append(args, cur.String())
	}
	return args
}

var terminalEditors = map[string]bool{
	"nvim":  true,
	"vim":   true,
	"vi":    true,
	"nano":  true,
	"hx":    true,
	"helix": true,
	"micro": true,
	"joe":   true,
	"kak":   true,
	"less":  true,
	"emacs": false, // emacs launches GUI by default unless -nw is passed
}

func isTerminalOnlyCommand(argv []string) bool {
	if len(argv) == 0 {
		return false
	}
	base := strings.ToLower(filepath.Base(argv[0]))
	if base == "emacs" {
		for _, a := range argv[1:] {
			if a == "-nw" || a == "--no-window-system" {
				return true
			}
		}
		return false
	}
	return terminalEditors[base]
}

func wrapInTerminal(argv []string, lookPath func(string) (string, error)) ([]string, bool) {
	type termSpec struct {
		bin  string
		flag []string
	}
	specs := []termSpec{}
	if envTerm := strings.TrimSpace(os.Getenv("TERMINAL")); envTerm != "" {
		specs = append(specs, termSpec{bin: envTerm, flag: []string{"-e"}})
	}
	specs = append(specs,
		termSpec{bin: "ghostty", flag: []string{"-e"}},
		termSpec{bin: "kitty", flag: []string{"-e"}},
		termSpec{bin: "alacritty", flag: []string{"-e"}},
		termSpec{bin: "foot", flag: []string{"-e"}},
		termSpec{bin: "wezterm", flag: []string{"start", "--"}},
		termSpec{bin: "konsole", flag: []string{"-e"}},
		termSpec{bin: "gnome-terminal", flag: []string{"--"}},
		termSpec{bin: "xfce4-terminal", flag: []string{"-x"}},
		termSpec{bin: "xterm", flag: []string{"-e"}},
	)
	for _, s := range specs {
		if _, err := lookPath(s.bin); err == nil {
			out := make([]string, 0, 1+len(s.flag)+len(argv))
			out = append(out, s.bin)
			out = append(out, s.flag...)
			out = append(out, argv...)
			return out, true
		}
	}
	return nil, false
}

func buildEditorCommand(localPath, editorCmd string, lookPath func(string) (string, error)) ([]string, error) {
	editorCmd = strings.TrimSpace(editorCmd)
	if editorCmd != "" {
		fields := splitCommandArgs(editorCmd)
		if len(fields) == 0 {
			return nil, errors.New("editor command is empty")
		}
		replaced := false
		argv := make([]string, len(fields))
		for i, f := range fields {
			if strings.Contains(f, "{file}") || strings.Contains(f, "%f") {
				f = strings.ReplaceAll(f, "{file}", localPath)
				f = strings.ReplaceAll(f, "%f", localPath)
				replaced = true
			}
			argv[i] = f
		}
		if !replaced {
			argv = append(argv, localPath)
		}
		if isTerminalOnlyCommand(argv) {
			if wrapped, ok := wrapInTerminal(argv, lookPath); ok {
				return wrapped, nil
			}
		}
		return argv, nil
	}
	// System Default mode (blank): avoid xdg-open sending 0-byte or text/log/config
	// files to a web browser by preferring an installed local text editor first.
	if shouldPreferTextEditor(localPath) {
		if fallback := resolveFallbackTextEditor(lookPath); fallback != "" {
			return buildEditorCommand(localPath, fallback, lookPath)
		}
	}
	// Non-text non-empty files (images, PDFs, videos, archives): delegate to xdg-open.
	if p, err := lookPath("xdg-open"); err == nil {
		return []string{p, localPath}, nil
	}
	if fallback := resolveFallbackTextEditor(lookPath); fallback != "" {
		return buildEditorCommand(localPath, fallback, lookPath)
	}
	return nil, errors.New("no local editor found (configure a custom editor in Settings or install xdg-open)")
}

func defaultLaunchEditor(ctx context.Context, localPath, editorCmd string) error {
	argv, err := buildEditorCommand(localPath, editorCmd, exec.LookPath)
	if err != nil {
		return err
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	return cmd.Start()
}

// uploadRetryDelay backs off failed auto-uploads so an unreachable or conflicted
// remote is not hammered on every poll tick.
func uploadRetryDelay(interval time.Duration, failures int) time.Duration {
	const maxDelay = 30 * time.Second
	delay := interval
	for i := 1; i < failures && delay < maxDelay; i++ {
		delay *= 2
	}
	if delay > maxDelay {
		return maxDelay
	}
	return delay
}

const editJournalName = "edit-journal.json"

// editJournal records the remote paths an in-flight upload owns so an interrupted
// session can be reconciled after a crash.
type editJournal struct {
	EndpointID string `json:"endpointId"`
	RemotePath string `json:"remotePath"`
	LocalPath  string `json:"localPath"`
	StagePath  string `json:"stagePath"`
	BackupPath string `json:"backupPath"`
}

func writeEditJournal(dir string, j editJournal) error {
	data, err := json.Marshal(j)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, editJournalName), data, 0o600)
}

// RecoverCrashedEdits reconciles journals left by interrupted uploads for one
// endpoint (all endpoints when endpointID is empty). A remote file reserved as a
// backup but never replaced is restored, and stale stage files are dropped.
// Local working copies are always kept.
func (m *Manager) RecoverCrashedEdits(ctx context.Context, endpointID string) []string {
	dirs, err := os.ReadDir(m.cacheRoot)
	if err != nil {
		return nil
	}
	var reports []string
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		dir := filepath.Join(m.cacheRoot, d.Name())
		data, err := os.ReadFile(filepath.Join(dir, editJournalName))
		if err != nil {
			continue
		}
		var j editJournal
		if json.Unmarshal(data, &j) != nil {
			continue
		}
		if endpointID != "" && j.EndpointID != endpointID {
			continue
		}
		m.mu.Lock()
		_, active := m.sessions[d.Name()]
		m.mu.Unlock()
		if active {
			continue
		}
		report := func(status, msg string) {
			reports = append(reports, msg)
			m.emit(EditEvent{
				SessionID:  d.Name(),
				EndpointID: j.EndpointID,
				RemotePath: j.RemotePath,
				LocalPath:  j.LocalPath,
				Status:     status,
				Message:    msg,
			})
		}
		ep, err := m.resolve(j.EndpointID)
		if err != nil {
			report("error", fmt.Sprintf("Edit recovery pending for %s: %v", j.RemotePath, err))
			continue
		}
		resolved := true
		if j.BackupPath != "" {
			if _, err := ep.FS.Stat(ctx, j.BackupPath); err == nil {
				if _, err := ep.FS.Stat(ctx, j.RemotePath); errors.Is(err, vfs.ErrNotFound) {
					if err := ep.FS.RenameNoReplace(ctx, j.BackupPath, j.RemotePath); err != nil {
						resolved = false
						report("error", fmt.Sprintf("Could not restore interrupted edit of %s: %v (backup kept at %s)", j.RemotePath, err, j.BackupPath))
					} else {
						report("closed", fmt.Sprintf("Restored %s after an interrupted edit upload", j.RemotePath))
					}
				} else {
					resolved = false
					report("error", fmt.Sprintf("Interrupted edit of %s left a backup at %s; review it manually", j.RemotePath, j.BackupPath))
				}
			}
		}
		if resolved {
			if j.StagePath != "" {
				_ = ep.FS.Remove(ctx, j.StagePath, false)
			}
			_ = os.Remove(filepath.Join(dir, editJournalName))
		}
	}
	return reports
}

// editCleanMarker records the exact local file state when a watch session stops
// cleanly with no unsynced changes, allowing safe reclamation on future prunes
// while protecting any edits saved after auto-upload was stopped.
type editCleanMarker struct {
	File        string `json:"file"`
	Size        int64  `json:"size"`
	ModTimeNano int64  `json:"modTimeNano"`
	Hash        string `json:"hash"`
}

func (m *Manager) markSessionCleanIfUnmodified(sess *activeSession) {
	sess.mu.Lock()
	defer sess.mu.Unlock()

	localPath := sess.info.LocalPath
	if localPath == "" {
		return
	}
	dir := filepath.Dir(localPath)
	if _, err := os.Stat(filepath.Join(dir, editJournalName)); err == nil {
		// Interrupted upload journal is still present; never mark clean.
		return
	}

	st, err := os.Stat(localPath)
	if errors.Is(err, os.ErrNotExist) {
		_ = writeCleanMarker(dir, editCleanMarker{})
		return
	}
	if err != nil || st.IsDir() {
		return
	}
	if st.Size() != sess.localStat.size {
		return
	}
	if !sameSettledLocalSig(st, sess.localStat) {
		curHash, _, err := fileSHA256WithState(localPath)
		if err != nil || curHash != sess.lastHash {
			return
		}
	}
	_ = writeCleanMarker(dir, editCleanMarker{
		File:        filepath.Base(localPath),
		Size:        st.Size(),
		ModTimeNano: st.ModTime().UnixNano(),
		Hash:        sess.lastHash,
	})
}

func writeCleanMarker(dir string, marker editCleanMarker) error {
	data, err := json.Marshal(marker)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, editCleanMarkerName), data, 0o600)
}

func isCleanMarkerStillValid(dir string, entries []os.DirEntry) bool {
	data, err := os.ReadFile(filepath.Join(dir, editCleanMarkerName))
	if err != nil {
		return false
	}
	var marker editCleanMarker
	if json.Unmarshal(data, &marker) != nil {
		return false
	}
	foundTracked := false
	for _, e := range entries {
		name := e.Name()
		if name == editCleanMarkerName {
			continue
		}
		if marker.File != "" && name == marker.File && !e.IsDir() {
			foundTracked = true
			continue
		}
		// Any extra file (e.g. editor swap/backup file) means the dir is not clean.
		return false
	}
	if !foundTracked {
		return true
	}
	filePath := filepath.Join(dir, marker.File)
	st, err := os.Stat(filePath)
	if errors.Is(err, os.ErrNotExist) {
		return true
	}
	if err != nil || st.IsDir() {
		return false
	}
	if st.Size() != marker.Size || st.ModTime().UnixNano() != marker.ModTimeNano {
		return false
	}
	// Guard against coarse filesystem mtime ticks when a same-size edit occurs
	// immediately after the clean marker was written.
	if time.Since(st.ModTime()) < time.Second && st.Size() <= 4*1024*1024 && marker.Hash != "" {
		curHash, _, err := fileSHA256WithState(filePath)
		if err != nil || curHash != marker.Hash {
			return false
		}
	}
	return true
}

func dirSizeAndLatestModTime(dir string) (int64, time.Time) {
	var total int64
	var latest time.Time
	hasFile := false
	_ = filepath.WalkDir(dir, func(path string, d iofs.DirEntry, err error) error {
		if err != nil || path == dir {
			return nil
		}
		if d.Name() == editCleanMarkerName && filepath.Dir(path) == dir {
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil {
			return nil
		}
		if !d.IsDir() {
			total += info.Size()
			hasFile = true
			if info.ModTime().After(latest) {
				latest = info.ModTime()
			}
		}
		return nil
	})
	if !hasFile {
		if st, err := os.Stat(dir); err == nil {
			latest = st.ModTime()
		}
	}
	return total, latest
}

// PruneStaleCache removes inactive edit cache directories that are safe to reclaim:
//  1. Directories marked clean when their session stopped, if the local file was not
//     subsequently modified and no extra files (e.g. editor swap files) exist.
//  2. Inactive directories older than maxAge (when maxAge > 0).
//  3. Oldest inactive directories outside a short recent-activity grace window when
//     total remaining cache size exceeds maxTotalBytes (when maxTotalBytes > 0).
//
// Active sessions and directories containing edit-journal.json are never deleted.
func (m *Manager) PruneStaleCache(maxAge time.Duration, maxTotalBytes int64) int {
	return m.pruneCache(maxAge, maxTotalBytes, 0)
}

func (m *Manager) maybePruneRuntime() {
	now := time.Now()
	m.mu.Lock()
	if !m.lastPrune.IsZero() && now.Sub(m.lastPrune) < runtimePruneInterval {
		m.mu.Unlock()
		return
	}
	m.lastPrune = now
	m.mu.Unlock()

	m.pruneWG.Add(1)
	go func() {
		defer m.pruneWG.Done()
		m.pruneCache(DefaultCacheMaxAge, DefaultCacheMaxBytes, runtimeCleanGrace)
	}()
}

func (m *Manager) pruneCache(maxAge time.Duration, maxTotalBytes int64, cleanGrace time.Duration) int {
	m.pruneMu.Lock()
	defer m.pruneMu.Unlock()

	now := time.Now()
	m.mu.Lock()
	m.lastPrune = now
	activeIDs := make(map[string]bool, len(m.sessions)+len(m.pendingDirs))
	for id := range m.sessions {
		activeIDs[id] = true
	}
	for id := range m.pendingDirs {
		activeIDs[id] = true
	}
	m.mu.Unlock()

	dirs, err := os.ReadDir(m.cacheRoot)
	if err != nil {
		return 0
	}

	type cacheCandidate struct {
		path    string
		size    int64
		modTime time.Time
	}
	var remaining []cacheCandidate
	var totalBytes int64
	removed := 0

	for _, d := range dirs {
		if !d.IsDir() || activeIDs[d.Name()] {
			continue
		}
		dir := filepath.Join(m.cacheRoot, d.Name())
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		hasJournal := false
		var markerModTime time.Time
		hasMarker := false
		for _, e := range entries {
			switch e.Name() {
			case editJournalName:
				hasJournal = true
			case editCleanMarkerName:
				if info, ierr := e.Info(); ierr == nil && !e.IsDir() {
					hasMarker = true
					markerModTime = info.ModTime()
				}
			}
		}
		if hasJournal {
			// Preserve crash-recovery journals for RecoverCrashedEdits.
			continue
		}
		if hasMarker && (cleanGrace <= 0 || now.Sub(markerModTime) >= cleanGrace) && isCleanMarkerStillValid(dir, entries) {
			if os.RemoveAll(dir) == nil {
				removed++
				continue
			}
		}
		size, latestMod := dirSizeAndLatestModTime(dir)
		if maxAge > 0 && !latestMod.IsZero() && now.Sub(latestMod) > maxAge {
			if os.RemoveAll(dir) == nil {
				removed++
				continue
			}
		}
		remaining = append(remaining, cacheCandidate{
			path:    dir,
			size:    size,
			modTime: latestMod,
		})
		totalBytes += size
	}

	if maxTotalBytes > 0 && totalBytes > maxTotalBytes {
		sort.Slice(remaining, func(i, j int) bool {
			if !remaining[i].modTime.Equal(remaining[j].modTime) {
				return remaining[i].modTime.Before(remaining[j].modTime)
			}
			return remaining[i].path < remaining[j].path
		})
		for _, cand := range remaining {
			if totalBytes <= maxTotalBytes {
				break
			}
			if !cand.modTime.IsZero() && now.Sub(cand.modTime) < cacheRecentGrace {
				continue
			}
			if os.RemoveAll(cand.path) == nil {
				removed++
				totalBytes -= cand.size
			}
		}
	}

	return removed
}
