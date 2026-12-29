//go:build linux

package agent

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
	"suox/internal/core/vfs"
)

// openDirNoFollow walks every component of absDir from "/" using openat + O_NOFOLLOW
// so no symlink swap along any parent component can redirect the write.
func openDirNoFollow(absDir string) (int, error) {
	cleaned := filepath.Clean(absDir)
	if !filepath.IsAbs(cleaned) {
		return -1, errors.New("directory must be absolute")
	}
	dirFD, err := unix.Open("/", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, err
	}
	if cleaned == "/" {
		return dirFD, nil
	}
	parts := strings.Split(strings.TrimPrefix(cleaned, "/"), "/")
	for _, seg := range parts {
		if seg == "" || seg == "." {
			continue
		}
		if seg == ".." {
			_ = unix.Close(dirFD)
			return -1, errors.New("path traversal not allowed")
		}
		nextFD, err := unix.Openat(dirFD, seg, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		_ = unix.Close(dirFD)
		if err != nil {
			if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENOTDIR) {
				return -1, NewError(CodeSymlinkDenied, fmt.Sprintf("symlink component %q denied during local write", seg), false, nil)
			}
			return -1, err
		}
		dirFD = nextFD
	}
	return dirFD, nil
}

func mkdirNoFollow(path string) error {
	clean := filepath.Clean(path)
	if !filepath.IsAbs(clean) {
		return errors.New("directory must be absolute")
	}
	fd, err := unix.Open("/", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer func() {
		if fd >= 0 {
			_ = unix.Close(fd)
		}
	}()
	for _, seg := range strings.Split(strings.TrimPrefix(clean, "/"), "/") {
		if seg == "" || seg == "." {
			continue
		}
		if err := unix.Mkdirat(fd, seg, 0o755); err != nil && !errors.Is(err, unix.EEXIST) {
			return err
		}
		next, err := unix.Openat(fd, seg, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != nil {
			return err
		}
		_ = unix.Close(fd)
		fd = next
	}
	return nil
}

func renameNoReplaceNoFollow(oldPath, newPath string) error {
	oldDir, oldBase := filepath.Dir(filepath.Clean(oldPath)), filepath.Base(filepath.Clean(oldPath))
	newDir, newBase := filepath.Dir(filepath.Clean(newPath)), filepath.Base(filepath.Clean(newPath))
	ofd, err := openDirNoFollow(oldDir)
	if err != nil {
		return err
	}
	defer unix.Close(ofd)
	nfd, err := openDirNoFollow(newDir)
	if err != nil {
		return err
	}
	defer unix.Close(nfd)
	err = unix.Renameat2(ofd, oldBase, nfd, newBase, unix.RENAME_NOREPLACE)
	if errors.Is(err, unix.EEXIST) {
		return vfs.ErrAlreadyExists
	}
	return err
}

func removeNoFollow(path string, recursive bool) error {
	clean := filepath.Clean(path)
	parent, base := filepath.Dir(clean), filepath.Base(clean)
	fd, err := openDirNoFollow(parent)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if err := unix.Fstatat(fd, base, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		if errors.Is(err, unix.ENOENT) {
			return vfs.ErrNotFound
		}
		return err
	}
	if st.Mode&unix.S_IFMT == unix.S_IFLNK || st.Mode&unix.S_IFMT != unix.S_IFDIR {
		return unix.Unlinkat(fd, base, 0)
	}
	if !recursive {
		return unix.Unlinkat(fd, base, unix.AT_REMOVEDIR)
	}
	// Recursive removal remains constrained to this descriptor-verified tree.
	return removeTreeNoFollow(fd, base)
}

func removeTreeNoFollow(parentFD int, name string) error {
	child, err := unix.Openat(parentFD, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(child)
	entries, err := os.ReadDir(fmt.Sprintf("/proc/self/fd/%d", child))
	if err != nil {
		return err
	}
	for _, ent := range entries {
		if ent.Name() == "." || ent.Name() == ".." {
			continue
		}
		st, err := ent.Info()
		if err != nil {
			return err
		}
		if st.IsDir() {
			if err := removeTreeNoFollow(child, ent.Name()); err != nil {
				return err
			}
		} else if err := unix.Unlinkat(child, ent.Name(), 0); err != nil {
			return err
		}
	}
	return unix.Unlinkat(parentFD, name, unix.AT_REMOVEDIR)
}

// writeLocalAtomicNoFollow performs a TOCTOU-hardened local atomic write inside
// targetPath's parent directory using openat + O_NOFOLLOW + O_EXCL + fsync + rename.
func writeLocalAtomicNoFollow(targetPath string, data []byte, createOnly bool) error {
	parentDir := filepath.Dir(targetPath)
	baseName := filepath.Base(targetPath)
	if baseName == "" || baseName == "." || baseName == ".." || strings.ContainsRune(baseName, '/') {
		return NewError(CodeInvalidRequest, "invalid target filename", false, nil)
	}

	dirFD, err := openDirNoFollow(parentDir)
	if err != nil {
		return err
	}
	defer unix.Close(dirFD)

	// Verify target itself is not a symlink (and check existence for createOnly).
	var st unix.Stat_t
	statErr := unix.Fstatat(dirFD, baseName, &st, unix.AT_SYMLINK_NOFOLLOW)
	if statErr == nil {
		if (st.Mode & unix.S_IFMT) == unix.S_IFLNK {
			return NewError(CodeSymlinkDenied, fmt.Sprintf("refusing to overwrite local symlink %q", targetPath), false, nil)
		}
		if (st.Mode & unix.S_IFMT) == unix.S_IFDIR {
			return NewError(CodeInvalidRequest, "target path is a directory", false, nil)
		}
		if createOnly {
			return NewError(CodeConflict, "target file already exists", false, map[string]any{"path": targetPath})
		}
	} else if !errors.Is(statErr, unix.ENOENT) {
		return statErr
	}

	var rnd [8]byte
	_, _ = rand.Read(rnd[:])
	tmpName := ".suox-agent-tmp." + hex.EncodeToString(rnd[:])

	tmpFD, err := unix.Openat(dirFD, tmpName, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o644)
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	tmpFile := os.NewFile(uintptr(tmpFD), filepath.Join(parentDir, tmpName))
	cleanup := true
	defer func() {
		if cleanup {
			_ = unix.Unlinkat(dirFD, tmpName, 0)
		}
	}()

	if _, err := tmpFile.Write(data); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if err := tmpFile.Close(); err != nil {
		return err
	}

	if createOnly {
		if err := unix.Linkat(dirFD, tmpName, dirFD, baseName, 0); err != nil {
			if errors.Is(err, unix.EEXIST) {
				return NewError(CodeConflict, "target file already exists", false, map[string]any{"path": targetPath})
			}
			return err
		}
		_ = unix.Unlinkat(dirFD, tmpName, 0)
		cleanup = false
	} else {
		if err := unix.Renameat(dirFD, tmpName, dirFD, baseName); err != nil {
			return err
		}
		cleanup = false
	}

	_ = unix.Fsync(dirFD)
	return nil
}
