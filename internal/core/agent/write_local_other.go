//go:build !linux

package agent

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"suox/internal/core/vfs"
)

func mkdirNoFollow(path string) error { return os.MkdirAll(path, 0o755) }
func renameNoReplaceNoFollow(oldPath, newPath string) error {
	if _, err := os.Lstat(newPath); err == nil {
		return vfs.ErrAlreadyExists
	}
	return os.Rename(oldPath, newPath)
}
func removeNoFollow(path string, recursive bool) error {
	if recursive {
		return os.RemoveAll(path)
	}
	return os.Remove(path)
}

func writeLocalAtomicNoFollow(targetPath string, data []byte, createOnly bool) error {
	if info, err := os.Lstat(targetPath); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return NewError(CodeSymlinkDenied, "refusing to overwrite symlink", false, nil)
		}
		if createOnly {
			return NewError(CodeConflict, "target file already exists", false, nil)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	var rnd [8]byte
	_, _ = rand.Read(rnd[:])
	tmpPath := filepath.Join(filepath.Dir(targetPath), ".suox-agent-tmp."+hex.EncodeToString(rnd[:]))
	f, err := os.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	defer os.Remove(tmpPath)
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmpPath, targetPath)
}
