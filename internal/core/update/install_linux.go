//go:build linux

package update

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"debug/elf"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"syscall"

	"golang.org/x/sys/unix"
)

func currentExecutable() (installTarget, error) {
	if os.Geteuid() == 0 || (runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64") {
		return installTarget{}, errors.New("in-app installation is unavailable on this system")
	}
	path, err := os.Executable()
	if err != nil {
		return installTarget{}, err
	}
	file, err := os.Lstat(path)
	if err != nil {
		return installTarget{}, err
	}
	running, err := os.Stat("/proc/self/exe")
	if err != nil || !os.SameFile(file, running) {
		return installTarget{}, errors.New("the running executable has already changed, restart SuoX")
	}
	stat, ok := file.Sys().(*syscall.Stat_t)
	if !ok || !file.Mode().IsRegular() || stat.Uid != uint32(os.Geteuid()) ||
		unix.Faccessat(unix.AT_FDCWD, filepath.Dir(path), unix.W_OK|unix.X_OK, unix.AT_EACCESS) != nil {
		return installTarget{}, errors.New("SuoX is installed in a system-managed or non-writable location")
	}
	return installTarget{path: path, file: file}, nil
}

func replaceExecutable(ctx context.Context, target installTarget, archive io.Reader, entry string) error {
	stage, err := os.CreateTemp(filepath.Dir(target.path), ".suox-update-*")
	if err != nil {
		return fmt.Errorf("create replacement executable: %w", err)
	}
	defer os.Remove(stage.Name())
	defer stage.Close()
	if err := extractExecutable(archive, entry, stage); err != nil {
		return fmt.Errorf("extract update executable: %w", err)
	}
	if err := stage.Chmod(target.file.Mode().Perm()); err != nil {
		return err
	}
	if err := stage.Sync(); err != nil {
		return err
	}
	if err := stage.Close(); err != nil {
		return err
	}

	// Lock the original inode and verify the directory entry again before swapping.
	original, err := os.Open(target.path)
	if err != nil {
		return err
	}
	defer original.Close()
	if err := unix.Flock(int(original.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return fmt.Errorf("lock executable for update: %w", err)
	}
	opened, err := original.Stat()
	if err != nil {
		return err
	}
	current, err := os.Lstat(target.path)
	if err != nil || !os.SameFile(target.file, opened) || !os.SameFile(target.file, current) {
		return errors.New("the executable changed during download, restart SuoX")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return os.Rename(stage.Name(), target.path)
}

func extractExecutable(archive io.Reader, entry string, stage *os.File) error {
	compressed, err := gzip.NewReader(archive)
	if err != nil {
		return err
	}
	defer compressed.Close()
	contents := &io.LimitedReader{R: compressed, N: 2 * maxArchiveSize}
	files := tar.NewReader(contents)
	found := false
	for {
		header, err := files.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if header.Name != entry {
			continue
		}
		if found || header.Typeflag != tar.TypeReg || header.Size <= 0 || header.Size > maxArchiveSize {
			return errors.New("invalid or duplicate executable in the release archive")
		}
		if _, err := io.Copy(stage, files); err != nil {
			return err
		}
		found = true
	}
	// Read through the gzip trailer so truncation and decompression limits are detected.
	if _, err := io.Copy(io.Discard, contents); err != nil {
		return err
	}
	if !found || contents.N == 0 {
		return errors.New("executable missing or release archive exceeds the unpacked size limit")
	}
	binary, err := elf.NewFile(stage)
	if err != nil {
		return err
	}
	machine := elf.EM_X86_64
	if runtime.GOARCH == "arm64" {
		machine = elf.EM_AARCH64
	}
	if binary.Machine != machine || binary.Class != elf.ELFCLASS64 || binary.Entry == 0 ||
		(binary.Type != elf.ET_EXEC && binary.Type != elf.ET_DYN) {
		return errors.New("the release executable does not match this Linux architecture")
	}
	return nil
}
