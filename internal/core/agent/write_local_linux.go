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
