package agent

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"

	"suox/internal/core/vfs"
)

const MaxWriteFileBytes = 8 * 1024 * 1024

var atomicWriteLocks sync.Map

// WriteFileResult describes a completed atomic Agent file write.
type WriteFileResult struct {
	Path     string `json:"path"`
	Size     int64  `json:"size"`
	Revision string `json:"revision"`
	Created  bool   `json:"created"`
}

// ComputeFileRevision computes the canonical optimistic-concurrency revision
// string ("<size>:<mtime>:<sha256>") for an existing file, or returns ("none", false, nil)
// if the file does not exist.
func ComputeFileRevision(ctx context.Context, fs vfs.FileSystem, filePath string) (rev string, exists bool, err error) {
	st, err := fs.Stat(ctx, filePath)
	if err != nil {
		if errors.Is(err, vfs.ErrNotFound) {
			return "none", false, nil
		}
		return "", false, err
	}
	if st.IsDir {
		return "", true, NewError(CodeInvalidRequest, "target path is a directory", false, map[string]any{"path": filePath})
	}
	if st.IsSymlink {
		return "", true, NewError(CodeSymlinkDenied, "refusing to inspect/write through symlink", false, map[string]any{"path": filePath})
	}
	var digest string
	if fs.SupportsRemoteFullHash() {
		if rh, rerr := fs.RemoteFullHash(ctx, filePath); rerr == nil && rh != "" {
			digest = rh
		}
	}
	if digest == "" {
		rc, oerr := fs.OpenRead(ctx, filePath, 0)
		if oerr != nil {
			return "", true, oerr
		}
		h := sha256.New()
		_, cerr := io.Copy(h, io.LimitReader(rc, MaxWriteFileBytes+1))
		_ = rc.Close()
		if cerr != nil {
			return "", true, cerr
		}
		digest = hex.EncodeToString(h.Sum(nil))
	}
	return fmt.Sprintf("%d:%d:%s", st.Size, st.ModTimeUnix, digest), true, nil
}

// AtomicWriteFile writes data to targetPath with optimistic concurrency control
// (`expectedRevision` = "none" for create-only, or "<size>:<mtime>:<sha256>" for
// atomic overwrite). It never writes through symlinks and never silently falls
// back to a non-atomic overwrite on SFTP servers lacking posix-rename@openssh.com.
func AtomicWriteFile(
	ctx context.Context,
	fs vfs.FileSystem,
	targetPath string,
	data []byte,
	expectedRevision string,
) (WriteFileResult, error) {
	lockKey := fmt.Sprintf("%p:%s:%s", fs, fs.Kind(), targetPath)
	value, _ := atomicWriteLocks.LoadOrStore(lockKey, &sync.Mutex{})
	mu := value.(*sync.Mutex)
	mu.Lock()
	defer mu.Unlock()
	if len(data) > MaxWriteFileBytes {
		return WriteFileResult{}, NewError(
			CodePayloadTooLarge,
			fmt.Sprintf("write payload exceeds %d MiB limit", MaxWriteFileBytes/(1024*1024)),
			false,
			map[string]any{"maxBytes": MaxWriteFileBytes, "actualBytes": len(data)},
		)
	}
	exp := strings.TrimSpace(expectedRevision)
	if exp == "" {
		return WriteFileResult{}, NewError(
			CodeInvalidRequest,
			"expected_revision is required (pass \"none\" to create a new file, or the revision from read_file/stat to overwrite)",
			false,
			nil,
		)
	}

	curRev, exists, err := ComputeFileRevision(ctx, fs, targetPath)
	if err != nil {
		return WriteFileResult{}, err
	}

	createOnly := exp == "none"
	if createOnly {
		if exists {
			return WriteFileResult{}, NewError(
				CodeConflict,
				"target file already exists",
				false,
				map[string]any{"path": targetPath, "currentRevision": curRev},
			)
		}
	} else {
		if !exists {
			return WriteFileResult{}, NewError(
				CodeConflict,
				"target file does not exist (pass expected_revision=\"none\" to create)",
				false,
				map[string]any{"path": targetPath, "currentRevision": "none"},
			)
		}
		if !revisionMatches(curRev, exp) {
			return WriteFileResult{}, NewError(
				CodeConflict,
				"file changed since last read",
				true,
				map[string]any{"path": targetPath, "expectedRevision": exp, "currentRevision": curRev},
			)
		}
	}

	if fs.Kind() == vfs.EndpointLocal {
		if err := writeLocalAtomicNoFollow(targetPath, data, createOnly); err != nil {
			return WriteFileResult{}, err
		}
	} else {
		if err := writeRemoteAtomic(ctx, fs, targetPath, data, createOnly, exp); err != nil {
			return WriteFileResult{}, err
		}
	}

	// Compute the post-commit revision so the caller can chain edits cleanly.
	sum := sha256.Sum256(data)
	digest := hex.EncodeToString(sum[:])
	var modTime int64
	if st, serr := fs.Stat(ctx, targetPath); serr == nil {
		modTime = st.ModTimeUnix
	}
	return WriteFileResult{
		Path:     targetPath,
		Size:     int64(len(data)),
		Revision: fmt.Sprintf("%d:%d:%s", len(data), modTime, digest),
		Created:  createOnly,
	}, nil
}

// revisionMatches supports both 3-part ("size:mtime:sha256") and 4-part Document
// revisions ("size:mtime:sha256:sampleHash") seamlessly.
func revisionMatches(actual3Part, expected string) bool {
	if actual3Part == expected {
		return true
	}
	parts := strings.Split(expected, ":")
	if len(parts) >= 3 {
		trimmed := strings.Join(parts[:3], ":")
		return actual3Part == trimmed
	}
	return false
}

func writeRemoteAtomic(
	ctx context.Context,
	fs vfs.FileSystem,
	targetPath string,
	data []byte,
	createOnly bool,
	expectedRevision string,
) error {
	// Re-check symlink components right before temp file creation.
	if err := rejectRemoteSymlinkComponents(ctx, fs, targetPath); err != nil {
		return err
	}

	var rnd [8]byte
	_, _ = rand.Read(rnd[:])
	tmpPath := fs.Join(fs.Dir(targetPath), ".suox-agent-tmp."+hex.EncodeToString(rnd[:]))

	w, err := fs.OpenWriteAt(ctx, tmpPath, 0o644)
	if err != nil {
		return fmt.Errorf("open remote temp file: %w", err)
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = fs.Remove(ctx, tmpPath, false)
		}
	}()

	if len(data) > 0 {
		if _, err := w.WriteAt(data, 0); err != nil {
			_ = w.Close()
			return fmt.Errorf("write remote temp file: %w", err)
		}
	}
	if err := w.Sync(); err != nil {
		_ = w.Close()
		return fmt.Errorf("sync remote temp file: %w", err)
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("close remote temp file: %w", err)
	}

	// Re-verify target right before commit to narrow SFTP TOCTOU window.
	if err := rejectRemoteSymlinkComponents(ctx, fs, targetPath); err != nil {
		return err
	}
	if createOnly {
		if err := fs.RenameNoReplace(ctx, tmpPath, targetPath); err != nil {
			if errors.Is(err, vfs.ErrAlreadyExists) {
				return NewError(CodeConflict, "target file was created concurrently", false, map[string]any{"path": targetPath})
			}
			return err
		}
		cleanup = false
		return nil
	}

	recheckRev, exists, err := ComputeFileRevision(ctx, fs, targetPath)
	if err != nil {
		return err
	}
	if !exists || !revisionMatches(recheckRev, expectedRevision) {
		return NewError(
			CodeConflict,
			"remote file changed before atomic commit",
			true,
			map[string]any{"path": targetPath, "currentRevision": recheckRev},
		)
	}

	if err := fs.AtomicReplace(ctx, tmpPath, targetPath); err != nil {
		if errors.Is(err, vfs.ErrUnsupported) {
			return NewError(
				CodeAtomicReplaceUnsupported,
				"remote SFTP server does not support posix-rename@openssh.com atomic replace; original file left untouched",
				false,
				map[string]any{"path": targetPath},
			)
		}
		return err
	}
	cleanup = false
	return nil
}
