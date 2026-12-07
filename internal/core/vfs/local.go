package vfs

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"syscall"
)

type LocalFS struct {
	id string
}

func NewLocalFS() *LocalFS {
	return &LocalFS{id: "local"}
}

func (l *LocalFS) ID() string                   { return l.id }
func (l *LocalFS) Kind() EndpointKind           { return EndpointLocal }
func (l *LocalFS) CleanPath(p string) string    { return filepath.Clean(p) }
func (l *LocalFS) Join(elem ...string) string   { return filepath.Join(elem...) }
func (l *LocalFS) Dir(p string) string          { return filepath.Dir(p) }
func (l *LocalFS) Base(p string) string         { return filepath.Base(p) }
func (l *LocalFS) SupportsRemoteFullHash() bool { return true }

func mapLocalErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return ErrNotFound
	}
	if errors.Is(err, os.ErrPermission) {
		return ErrPermission
	}
	if errors.Is(err, os.ErrExist) {
		return ErrAlreadyExists
	}
	if errors.Is(err, syscall.EXDEV) {
		return ErrGenericFailure
	}
	return err
}

func (l *LocalFS) List(ctx context.Context, dir string) ([]Entry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dir = filepath.Clean(dir)
	dirEntries, err := os.ReadDir(dir)
	if err != nil {
		return nil, mapLocalErr(err)
	}
	entries := make([]Entry, 0, len(dirEntries))
	for _, de := range dirEntries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		fullPath := filepath.Join(dir, de.Name())
		linfo, err := os.Lstat(fullPath)
		if err != nil {
			continue
		}
		isSymlink := linfo.Mode()&os.ModeSymlink != 0
		entry := Entry{
			Name:        de.Name(),
			Path:        fullPath,
			IsDir:       linfo.IsDir(),
			IsSymlink:   isSymlink,
			Size:        linfo.Size(),
			Mode:        uint32(linfo.Mode()),
			ModTimeUnix: linfo.ModTime().Unix(),
		}
		if isSymlink {
			if target, err := os.Readlink(fullPath); err == nil {
				entry.LinkTarget = target
			}
			if info, err := os.Stat(fullPath); err == nil {
				entry.IsDir = info.IsDir()
				entry.Size = info.Size()
			}
		}
		entries = append(entries, entry)
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].IsDir != entries[j].IsDir {
			return entries[i].IsDir
		}
		return entries[i].Name < entries[j].Name
	})
	return entries, nil
}

func (l *LocalFS) Stat(ctx context.Context, p string) (Entry, error) {
	if err := ctx.Err(); err != nil {
		return Entry{}, err
	}
	p = filepath.Clean(p)
	linfo, err := os.Lstat(p)
	if err != nil {
		return Entry{}, mapLocalErr(err)
	}
	isSymlink := linfo.Mode()&os.ModeSymlink != 0
	entry := Entry{
		Name:        filepath.Base(p),
		Path:        p,
		IsDir:       linfo.IsDir(),
		IsSymlink:   isSymlink,
		Size:        linfo.Size(),
		Mode:        uint32(linfo.Mode()),
		ModTimeUnix: linfo.ModTime().Unix(),
	}
	if isSymlink {
		if target, err := os.Readlink(p); err == nil {
			entry.LinkTarget = target
		}
		if info, err := os.Stat(p); err == nil {
			entry.IsDir = info.IsDir()
			entry.Size = info.Size()
		}
	}
	return entry, nil
}

func (l *LocalFS) RealPath(ctx context.Context, p string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	abs, err := filepath.Abs(filepath.Clean(p))
	if err != nil {
		return filepath.Clean(p), err
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved, nil
	}
	// Walk upward until we reach the deepest existing ancestor, resolve symlinks there, and re-append suffix.
	var suffix []string
	cur := abs
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		suffix = append([]string{filepath.Base(cur)}, suffix...)
		cur = parent
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			parts := append([]string{resolved}, suffix...)
			return filepath.Join(parts...), nil
		}
	}
	return abs, nil
}

func (l *LocalFS) SameFile(ctx context.Context, pathA, pathB string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	cleanA := filepath.Clean(pathA)
	cleanB := filepath.Clean(pathB)
	if cleanA == cleanB {
		return true, nil
	}
	// Compare real kernel (dev, ino) first — catches both symlinks and hard links.
	fiA, errA := os.Stat(cleanA)
	fiB, errB := os.Stat(cleanB)
	if errA == nil && errB == nil && os.SameFile(fiA, fiB) {
		return true, nil
	}
	// Fall back to canonical RealPath equality (catches symlinked parent dirs even when one target path does not exist yet).
	realA, errA := l.RealPath(ctx, cleanA)
	realB, errB := l.RealPath(ctx, cleanB)
	if errA == nil && errB == nil && realA == realB {
		return true, nil
	}
	return false, nil
}

func (l *LocalFS) MkdirAll(ctx context.Context, p string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return mapLocalErr(os.MkdirAll(filepath.Clean(p), 0o755))
}

func (l *LocalFS) Remove(ctx context.Context, p string, recursive bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	p = filepath.Clean(p)
	if recursive {
		return mapLocalErr(os.RemoveAll(p))
	}
	return mapLocalErr(os.Remove(p))
}

func (l *LocalFS) Rename(ctx context.Context, oldPath, newPath string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return mapLocalErr(os.Rename(filepath.Clean(oldPath), filepath.Clean(newPath)))
}

func (l *LocalFS) RenameNoReplace(ctx context.Context, oldPath, newPath string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	oldPath = filepath.Clean(oldPath)
	newPath = filepath.Clean(newPath)
	if handled, err := renameNoReplaceNative(oldPath, newPath); handled {
		return err
	}
	// Use hard-link + unlink on POSIX filesystems to prevent silently overwriting newPath.
	if err := os.Link(oldPath, newPath); err != nil {
		if errors.Is(err, os.ErrExist) {
			return ErrAlreadyExists
		}
		if errors.Is(err, syscall.EXDEV) {
			return ErrGenericFailure
		}
		// Fallback for directories or filesystems without hard links. Without
		// renameat2 this check-then-rename is not atomic: a target created in
		// between is still overwritten.
		if _, statErr := os.Lstat(newPath); statErr == nil {
			return ErrAlreadyExists
		}
		return mapLocalErr(os.Rename(oldPath, newPath))
	}
	if err := os.Remove(oldPath); err != nil {
		_ = os.Remove(newPath)
		return mapLocalErr(err)
	}
	return nil
}

func (l *LocalFS) AtomicReplace(ctx context.Context, oldPath, newPath string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return mapLocalErr(os.Rename(filepath.Clean(oldPath), filepath.Clean(newPath)))
}

func (l *LocalFS) OpenRead(ctx context.Context, p string, offset int64) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f, err := os.Open(filepath.Clean(p))
	if err != nil {
		return nil, mapLocalErr(err)
	}
	if offset > 0 {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			_ = f.Close()
			return nil, mapLocalErr(err)
		}
	}
	return f, nil
}

func (l *LocalFS) OpenWriteAt(ctx context.Context, p string, perm os.FileMode) (WriteAtCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if perm == 0 {
		perm = 0o644
	}
	f, err := os.OpenFile(filepath.Clean(p), os.O_CREATE|os.O_RDWR, perm)
	if err != nil {
		return nil, mapLocalErr(err)
	}
	return f, nil
}

func (l *LocalFS) Truncate(ctx context.Context, p string, size int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return mapLocalErr(os.Truncate(filepath.Clean(p), size))
}

func (l *LocalFS) SampleHash(ctx context.Context, p string, size int64) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	f, err := os.Open(filepath.Clean(p))
	if err != nil {
		return "", mapLocalErr(err)
	}
	defer f.Close()
	if size < 0 {
		info, err := f.Stat()
		if err != nil {
			return "", mapLocalErr(err)
		}
		size = info.Size()
	}
	return ComputeSampleHashFromReaderAt(f, size)
}

func (l *LocalFS) FullHash(ctx context.Context, p string) (string, error) {
	f, err := os.Open(filepath.Clean(p))
	if err != nil {
		return "", mapLocalErr(err)
	}
	defer f.Close()
	return ComputeFullHashFromReader(ctx, f)
}

func (l *LocalFS) RemoteFullHash(ctx context.Context, p string) (string, error) {
	return l.FullHash(ctx, p)
}
