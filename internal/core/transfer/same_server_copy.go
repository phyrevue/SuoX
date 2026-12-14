package transfer

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/google/uuid"

	"suox/internal/core/store"
	"suox/internal/core/vfs"
)

type serverCopier interface {
	SupportsRemoteCopy() bool
	CopyRemote(context.Context, string, string) error
}

func sameServerCopier(src, dst vfs.FileSystem) serverCopier {
	if src.Kind() == vfs.EndpointSFTP && src.ID() == dst.ID() {
		if copier, ok := src.(serverCopier); ok && copier.SupportsRemoteCopy() {
			return copier
		}
	}
	return nil
}

const serverCopyStagePrefix = ".tuu-copy."

func serverCopyStageDir(fs vfs.FileSystem, item store.TransferItem) string {
	dir := fs.Dir(item.StagePath)
	if fs.Base(item.StagePath) == "payload" && strings.HasPrefix(fs.Base(dir), serverCopyStagePrefix+item.ID+".") {
		return dir
	}
	return ""
}

func (e *Engine) transferSameServerCopy(ctx context.Context, task store.TransferTask, src, dst vfs.FileSystem, item store.TransferItem, relayStage string, mode os.FileMode) (store.TransferItem, string, error) {
	if dir := serverCopyStageDir(dst, item); dir != "" {
		if item.CommittedOffset > 0 {
			// The copy completed before the worker stopped. Continue with verification.
			item.RouteMode = store.RouteSameHostCopy
			return item, "", nil
		}
		if err := dst.Remove(ctx, dir, true); err != nil && !errors.Is(err, vfs.ErrNotFound) {
			return item, "", fmt.Errorf("remove previous server copy stage: %w", err)
		}
		item.StagePath = relayStage
	}
	if copier := sameServerCopier(src, dst); copier != nil && item.RouteMode == store.RouteSameHostCopy && item.CommittedOffset == 0 && mode.IsRegular() {
		// Only remove an existing relay staging file when resuming a prior attempt.
		if item.StagePath != "" && item.StagePath != relayStage {
			if err := dst.Remove(ctx, item.StagePath, false); err != nil && !errors.Is(err, vfs.ErrNotFound) {
				return item, "", fmt.Errorf("remove old staging file: %w", err)
			}
		}
		// Each SSH copy attempt gets its own directory. A canceled remote worker
		// cannot write into a later attempt or the SFTP fallback's stage.
		dir := dst.Join(dst.Dir(item.DstPath), serverCopyStagePrefix+item.ID+"."+uuid.NewString())
		item.StagePath = dst.Join(dir, "payload")
		if err := e.db.UpsertItem(item); err != nil {
			return item, "", err
		}
		copyErr := dst.MkdirAll(ctx, dir)
		if copyErr == nil {
			copyErr = copier.CopyRemote(ctx, item.SrcPath, item.StagePath)
		}
		if ctx.Err() != nil {
			return item, "", ctx.Err()
		}
		if copyErr == nil {
			item.CommittedOffset = item.SourceSize
			return item, "", nil
		}
		if err := dst.Remove(ctx, dir, true); err != nil && !errors.Is(err, vfs.ErrNotFound) {
			return item, "", fmt.Errorf("clean failed server copy stage: %w", err)
		}
	}
	item.RouteMode = store.RouteSFTP
	item.StagePath = relayStage
	if item.SourceSampleHash == serverCopySourceSnapshot {
		item.SourceSampleHash = ""
		if srcEntry, err := src.Stat(ctx, item.SrcPath); err == nil {
			if snapErr := e.captureSourceSnapshot(ctx, src, &item, srcEntry, false, false, false, false); snapErr != nil {
				return item, "", snapErr
			}
		}
	}
	if err := e.db.UpsertItem(item); err != nil {
		return item, "", err
	}
	return e.transferChunks(ctx, task, src, dst, item, mode.Perm(), false, false)
}
