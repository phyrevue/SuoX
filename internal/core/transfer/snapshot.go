package transfer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"suox/internal/core/store"
	"suox/internal/core/vfs"
)

// 2 MiB matches 64 * 32 KiB (MaxConcurrentRequestsPerFile * MaxPacket) so pkg/sftp
// saturates its concurrent pipelined reader.
const snapshotChunkSize int64 = 2 * 1024 * 1024

var ErrSnapshotChanged = errors.New("snapshot: captured bytes changed while reading; retry to take a new snapshot")

type snapshotSource interface {
	OpenSnapshot(context.Context, string) (vfs.SnapshotReader, os.FileInfo, error)
}

func (e *Engine) downloadSnapshot(ctx context.Context, task store.TransferTask, src, dst EndpointInfo, item store.TransferItem) (store.TransferItem, error) {
	fs, ok := src.FS.(snapshotSource)
	if !ok || task.Kind != store.TaskCopy || dst.FS.Kind() != vfs.EndpointLocal {
		return e.failItem(item, errors.New("snapshot downloads require an SFTP source and a local destination"))
	}
	if item.ConflictPolicy == store.ConflictSkip && item.State == store.StatePending {
		if _, err := dst.FS.Stat(ctx, item.DstPath); err == nil {
			return e.finishSkipped(ctx, task, dst.FS, item)
		}
	}
	reader, info, err := fs.OpenSnapshot(ctx, item.SrcPath)
	if err != nil {
		if ctx.Err() != nil {
			return item, ctx.Err()
		}
		return e.failItem(item, fmt.Errorf("open snapshot source: %w", err))
	}
	readerClosed := false
	defer func() {
		if !readerClosed {
			_ = reader.Close()
		}
	}()
	length := info.Size()
	beforeMtime := info.ModTime().Unix()
	agg := progressAggregatorFromContext(ctx)
	if agg != nil && length != item.SourceSize {
		agg.AdjustTotal(length - item.SourceSize)
	}
	total := task.TotalBytes + length - item.SourceSize
	if !task.IsDir {
		total = length
	}

	parent := dst.FS.Dir(item.DstPath)
	if !isCreatedDir(ctx, dst.FS.CleanPath(parent)) {
		if err := dst.FS.MkdirAll(ctx, parent); err != nil {
			return e.failItem(item, err)
		}
	}
	if item.StagePath == "" {
		item.StagePath = dst.FS.Join(parent, dst.FS.Base(item.DstPath)+".tuu-part."+item.ID)
	} else if err := dst.FS.Remove(ctx, item.StagePath, false); err != nil && !errors.Is(err, vfs.ErrNotFound) {
		return e.failItem(item, fmt.Errorf("discard the previous snapshot attempt: %w", err))
	}
	fastSmallSnapshot := task.IsDir && e.Faults == nil && item.State == store.StatePending && length <= e.effectiveChunkSize()
	// A retry captures the current file from byte zero. A verified commit is resumed by the normal commit path.
	item.SourceSize = length
	item.CommittedOffset = 0
	item.ErrorMsg = ""
	item.State = store.StateTransferring
	if !fastSmallSnapshot {
		if err := e.db.UpsertItem(item); err != nil {
			return item, err
		}
	}
	perm := info.Mode().Perm()
	if perm == 0 {
		perm = 0o644
	}
	stage, err := os.OpenFile(item.StagePath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return e.failItem(item, fmt.Errorf("create snapshot staging file: %w", err))
	}
	verified := false
	defer func() {
		_ = stage.Close()
		if !verified {
			_ = os.Remove(item.StagePath)
		}
	}()

	progress := ProgressEvent{
		TaskID: task.ID, ItemID: item.ID, RouteMode: item.RouteMode,
		State: store.StateTransferring, TotalBytes: total, TransferredBytes: task.TransferredBytes,
	}
	if agg != nil {
		agg.UpdateItem(item.ID, 0, item.RouteMode, store.StateTransferring)
	} else {
		e.emit(progress)
	}
	lastReport := time.Now()
	digest, err := hashSnapshotPrefix(ctx, reader, length, stage, func(transferred int64) {
		if agg != nil {
			agg.UpdateItem(item.ID, transferred, item.RouteMode, store.StateTransferring)
			return
		}
		if time.Since(lastReport) >= 250*time.Millisecond {
			progress.TransferredBytes = task.TransferredBytes + transferred
			e.emit(progress)
			lastReport = time.Now()
		}
	})
	if err == nil {
		if agg != nil {
			agg.UpdateItem(item.ID, length, item.RouteMode, store.StateTransferring)
		} else {
			progress.State = store.StateVerifying
			progress.TransferredBytes = task.TransferredBytes + length
			e.emit(progress)
		}
		// Fast path: if the remote file did not change size or mtime while downloading
		// and the server supports remote SHA-256, verify on the server with 0 extra
		// network payload instead of downloading the entire file a second time.
		remoteVerified := false
		if length > 0 && src.FS.SupportsRemoteFullHash() {
			if afterStat, serr := src.FS.Stat(ctx, item.SrcPath); serr == nil &&
				afterStat.Size == length && afterStat.ModTimeUnix == beforeMtime {
				if remoteDigest, herr := src.FS.RemoteFullHash(ctx, item.SrcPath); herr == nil && remoteDigest == digest {
					remoteVerified = true
				}
			}
		}
		if !remoteVerified {
			var actual string
			actual, err = hashSnapshotPrefix(ctx, reader, length, io.Discard, nil)
			if err == nil && actual != digest {
				err = ErrSnapshotChanged
			}
		}
	}
	if err != nil {
		if ctx.Err() != nil {
			return item, ctx.Err()
		}
		return e.failItem(item, err)
	}
	readerClosed = true
	asyncCloseOrSync(ctx, reader)
	if !fastSmallSnapshot {
		if err := stage.Sync(); err != nil {
			return e.failItem(item, err)
		}
	}
	if err := stage.Close(); err != nil {
		return e.failItem(item, err)
	}
	if err := ctx.Err(); err != nil {
		return item, err
	}
	item.CommittedOffset = length
	verified = true
	return e.commitVerifiedWithOpts(ctx, task, src, dst, item, store.VerifyFullSHA256, digest, "", fastSmallSnapshot)
}

func hashSnapshotPrefix(ctx context.Context, source io.ReaderAt, length int64, dest io.Writer, onProgress func(int64)) (string, error) {
	reader := io.NewSectionReader(source, 0, length)
	hash := sha256.New()
	writer := io.MultiWriter(dest, hash)
	buf := make([]byte, min(snapshotChunkSize, length))
	for offset := int64(0); offset < length; {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		chunk := buf[:min(int64(len(buf)), length-offset)]
		if _, err := io.ReadFull(reader, chunk); err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return "", ErrSnapshotChanged
			}
			return "", fmt.Errorf("read snapshot: %w", err)
		}
		if _, err := writer.Write(chunk); err != nil {
			return "", fmt.Errorf("write snapshot: %w", err)
		}
		offset += int64(len(chunk))
		if onProgress != nil {
			onProgress(offset)
		}
	}
	return hex.EncodeToString(hash.Sum(nil)), ctx.Err()
}
