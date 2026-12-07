//go:build linux

package vfs

import (
	"errors"

	"golang.org/x/sys/unix"
)

// renameNoReplaceNative makes the existence check and the rename a single atomic
// kernel operation. handled=false means the kernel or filesystem cannot do it, so
// the caller must fall back to a non-atomic sequence.
func renameNoReplaceNative(oldPath, newPath string) (handled bool, err error) {
	err = unix.Renameat2(unix.AT_FDCWD, oldPath, unix.AT_FDCWD, newPath, unix.RENAME_NOREPLACE)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, unix.EEXIST):
		return true, ErrAlreadyExists
	case errors.Is(err, unix.ENOENT):
		return true, ErrNotFound
	case errors.Is(err, unix.EACCES), errors.Is(err, unix.EPERM):
		return true, ErrPermission
	case errors.Is(err, unix.EXDEV), errors.Is(err, unix.ENOSYS), errors.Is(err, unix.EINVAL), errors.Is(err, unix.EOPNOTSUPP):
		return false, nil
	default:
		return true, mapLocalErr(err)
	}
}
