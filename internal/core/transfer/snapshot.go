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

	"tuu-sftp/internal/core/store"
	"tuu-sftp/internal/core/vfs"
)

var ErrSnapshotChanged = errors.New("snapshot: captured bytes changed while reading; retry to take a new snapshot")

type snapshotSource interface {
	OpenSnapshot(context.Context, string) (vfs.SnapshotReader, int64, error)
}

func (e *Engine) downloadSnapshot(ctx context.Context, task store.TransferTask, src, dst EndpointInfo, item store.TransferItem) (store.TransferItem, error) {
	fs, ok := src.FS.(snapshotSource)
	if !ok || task.Kind != store.TaskCopy || dst.FS.Kind() != vfs.EndpointLocal {
		return e.failItem(item, errors.New("snapshot downloads require an SFTP source and a local destination"))
	}
	reader, length, err := fs.OpenSnapshot(ctx, item.SrcPath)
	if err != nil {
		if ctx.Err() != nil {
			return item, ctx.Err()
		}
		return e.failItem(item, fmt.Errorf("open snapshot source: %w", err))
	}
	defer reader.Close()

	parent := dst.FS.Dir(item.DstPath)
	if err := dst.FS.MkdirAll(ctx, parent); err != nil {
		return e.failItem(item, err)
	}
	if item.StagePath == "" {
		item.StagePath = dst.FS.Join(parent, dst.FS.Base(item.DstPath)+".tuu-part."+item.ID)
	} else if err := dst.FS.Remove(ctx, item.StagePath, false); err != nil && !errors.Is(err, vfs.ErrNotFound) {
		return e.failItem(item, fmt.Errorf("discard the previous snapshot attempt: %w", err))
	}
	// A retry captures the current file from byte zero. A verified commit is resumed by the normal commit path.
	item.SourceSize = length
	item.CommittedOffset = 0
	item.ConflictPolicy = store.ConflictRename
	item.ErrorMsg = ""
	item.State = store.StateTransferring
	if err := e.db.UpsertItem(item); err != nil {
		return item, err
	}
	stage, err := os.OpenFile(item.StagePath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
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
		State: store.StateTransferring, TotalBytes: length,
	}
	e.emit(progress)
	lastReport := time.Now()
	digest, err := hashSnapshotPrefix(ctx, reader, length, stage, func(transferred int64) {
		if time.Since(lastReport) >= 250*time.Millisecond {
			progress.TransferredBytes = transferred
			e.emit(progress)
			lastReport = time.Now()
		}
	})
	if err == nil {
		progress.State = store.StateVerifying
		progress.TransferredBytes = length
		e.emit(progress)
		var actual string
		actual, err = hashSnapshotPrefix(ctx, reader, length, io.Discard, nil)
		if err == nil && actual != digest {
			err = ErrSnapshotChanged
		}
	}
	if err != nil {
		if ctx.Err() != nil {
			return item, ctx.Err()
		}
		return e.failItem(item, err)
	}
	if err := stage.Sync(); err != nil {
		return e.failItem(item, err)
	}
	if err := stage.Close(); err != nil {
		return e.failItem(item, err)
	}
	if err := ctx.Err(); err != nil {
		return item, err
	}
	item.CommittedOffset = length
	verified = true
	return e.commitVerified(ctx, task, src, dst, item, store.VerifyFullSHA256, digest, "")
}

func hashSnapshotPrefix(ctx context.Context, source io.ReaderAt, length int64, dest io.Writer, onProgress func(int64)) (string, error) {
	reader := io.NewSectionReader(source, 0, length)
	hash := sha256.New()
	writer := io.MultiWriter(dest, hash)
	buf := make([]byte, min(defaultChunkSize, length))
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
