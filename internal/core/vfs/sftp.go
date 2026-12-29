package vfs

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/pkg/sftp"
)

// RemoteHashFunc runs a remote SHA-256 command over SSH Exec if available.
type RemoteHashFunc func(ctx context.Context, remotePath string) (string, error)

// RemoteFileIDFunc returns a canonical "dev:ino" identifier for an existing remote path via SSH Exec if available.
type RemoteFileIDFunc func(ctx context.Context, remotePath string) (string, error)

// RemoteCopyFunc copies a file to a staging path on the same server over SSH Exec.
type RemoteCopyFunc func(ctx context.Context, source, stage string) error

// RemoteRemoveFunc recursively deletes a directory on the remote server over SSH Exec.
type RemoteRemoveFunc func(ctx context.Context, remotePath string) error

// RemoteBundleDownloadFunc streams a tar archive of remotePaths followed by a
// SHA-256 hash section over a single SSH Exec channel.
type RemoteBundleDownloadFunc func(ctx context.Context, remotePaths []string) (io.ReadCloser, error)

// RemoteBundleUploadFunc opens a single SSH Exec channel that extracts a tar
// stream into a temporary staging directory under remoteDir, verifies SHA-256
// digests against the embedded manifest, atomically publishes verified files,
// and reports per-index status lines on stdout.
type RemoteBundleUploadFunc func(ctx context.Context, remoteDir, conflictPolicy string) (stdin io.WriteCloser, stdout io.ReadCloser, wait func() error, err error)

type SftpFS struct {
	id                   string
	namespace            string
	client               *sftp.Client
	remoteHash           RemoteHashFunc
	remoteFileID         RemoteFileIDFunc
	remoteCopy           RemoteCopyFunc
	remoteRemove         RemoteRemoveFunc
	remoteBundleDownload RemoteBundleDownloadFunc
	remoteBundleUpload   RemoteBundleUploadFunc
}

func NewSftpFS(siteID string, client *sftp.Client, remoteHash RemoteHashFunc) *SftpFS {
	return &SftpFS{
		id:         "sftp:" + siteID,
		client:     client,
		remoteHash: remoteHash,
	}
}

func (s *SftpFS) SetRemoteFileIDFunc(fn RemoteFileIDFunc) {
	s.remoteFileID = fn
}

func (s *SftpFS) SetRemoteCopyFunc(fn RemoteCopyFunc) { s.remoteCopy = fn }

func (s *SftpFS) SetRemoteRemoveFunc(fn RemoteRemoveFunc) { s.remoteRemove = fn }

func (s *SftpFS) SetRemoteBundleDownloadFunc(fn RemoteBundleDownloadFunc) {
	s.remoteBundleDownload = fn
}

func (s *SftpFS) SetRemoteBundleUploadFunc(fn RemoteBundleUploadFunc) {
	s.remoteBundleUpload = fn
}

func (s *SftpFS) SupportsRemoteCopy() bool           { return s.remoteCopy != nil }
func (s *SftpFS) SupportsRemoteBundleDownload() bool { return s.remoteBundleDownload != nil }
func (s *SftpFS) SupportsRemoteBundleUpload() bool   { return s.remoteBundleUpload != nil }

func (s *SftpFS) OpenRemoteBundleDownload(ctx context.Context, remotePaths []string) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s.remoteBundleDownload == nil {
		return nil, ErrUnsupported
	}
	cleaned := make([]string, len(remotePaths))
	for i, p := range remotePaths {
		cleaned[i] = s.CleanPath(p)
	}
	return s.remoteBundleDownload(ctx, cleaned)
}

func (s *SftpFS) OpenRemoteBundleUpload(ctx context.Context, remoteDir, conflictPolicy string) (io.WriteCloser, io.ReadCloser, func() error, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, nil, err
	}
	if s.remoteBundleUpload == nil {
		return nil, nil, nil, ErrUnsupported
	}
	return s.remoteBundleUpload(ctx, s.CleanPath(remoteDir), conflictPolicy)
}

func (s *SftpFS) CopyRemote(ctx context.Context, source, stage string) error {
	if s.remoteCopy == nil {
		return ErrUnsupported
	}
	return s.remoteCopy(ctx, s.CleanPath(source), s.CleanPath(stage))
}

// FileID returns the remote filesystem identity for a file when Exec supports it.
func (s *SftpFS) FileID(ctx context.Context, p string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if s.remoteFileID == nil {
		return "", ErrUnsupported
	}
	return s.remoteFileID(ctx, s.CleanPath(p))
}

// SetNamespace identifies the remote account independently of its saved site ID.
// It must be set before the filesystem is shared with callers.
func (s *SftpFS) SetNamespace(namespace string) {
	s.namespace = namespace
}

func (s *SftpFS) ID() string         { return s.id }
func (s *SftpFS) Kind() EndpointKind { return EndpointSFTP }
func (s *SftpFS) CleanPath(p string) string {
	if p == "" {
		return "/"
	}
	return path.Clean(p)
}
func (s *SftpFS) Join(elem ...string) string   { return path.Join(elem...) }
func (s *SftpFS) Dir(p string) string          { return path.Dir(p) }
func (s *SftpFS) Base(p string) string         { return path.Base(p) }
func (s *SftpFS) SupportsRemoteFullHash() bool { return s.remoteHash != nil }

func mapSftpErr(err error) error {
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
	var statusErr *sftp.StatusError
	if errors.As(err, &statusErr) {
		switch statusErr.FxCode() {
		case sftp.ErrSSHFxNoSuchFile:
			return ErrNotFound
		case sftp.ErrSSHFxPermissionDenied:
			return ErrPermission
		case sftp.ErrSSHFxOpUnsupported:
			return ErrUnsupported
		case sftp.ErrSSHFxFailure:
			return ErrGenericFailure
		}
	}
	return err
}

// awaitSFTP runs a blocking pkg/sftp call while honoring ctx cancellation/deadline.
// Because pkg/sftp has no per-request timeout, if ctx expires the wedged SFTP
// client is closed immediately so the blocked goroutine unblocks instead of hanging
// until the OS TCP retransmit timeout (~15 min).
func awaitSFTP[T any](ctx context.Context, client *sftp.Client, op func() (T, error)) (T, error) {
	var zero T
	if err := ctx.Err(); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return zero, fmt.Errorf("sftp request timed out: %w", ErrConnectionTimeout)
		}
		return zero, err
	}
	type opResult struct {
		val T
		err error
	}
	ch := make(chan opResult, 1)
	go func() {
		v, err := op()
		ch <- opResult{val: v, err: err}
	}()
	select {
	case r := <-ch:
		return r.val, r.err
	case <-ctx.Done():
		go func() { _ = client.Close() }()
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return zero, fmt.Errorf("sftp request timed out: %w", ErrConnectionTimeout)
		}
		return zero, ctx.Err()
	}
}

// Getwd returns the SFTP session's initial working directory within ctx's deadline.
func (s *SftpFS) Getwd(ctx context.Context) (string, error) {
	pwd, err := awaitSFTP(ctx, s.client, func() (string, error) {
		return s.client.Getwd()
	})
	if err != nil {
		return "", mapSftpErr(err)
	}
	return pwd, nil
}

// CheckAlive probes both the SSH transport and SFTP subsystem within ctx's deadline.
func (s *SftpFS) CheckAlive(ctx context.Context) error {
	_, err := s.Getwd(ctx)
	return err
}

const sftpSymlinkStatWorkers = 8

func (s *SftpFS) List(ctx context.Context, dir string) ([]Entry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dir = s.CleanPath(dir)
	infos, err := awaitSFTP(ctx, s.client, func() ([]os.FileInfo, error) {
		return s.client.ReadDir(dir)
	})
	if err != nil {
		return nil, mapSftpErr(err)
	}
	entries := make([]Entry, len(infos))
	var symlinkIndices []int
	for i, info := range infos {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		fullPath := path.Join(dir, info.Name())
		isSymlink := info.Mode()&os.ModeSymlink != 0
		entries[i] = Entry{
			Name:        info.Name(),
			Path:        fullPath,
			IsDir:       info.IsDir(),
			IsSymlink:   isSymlink,
			Size:        info.Size(),
			Mode:        uint32(info.Mode()),
			ModTimeUnix: info.ModTime().Unix(),
		}
		if isSymlink {
			symlinkIndices = append(symlinkIndices, i)
		}
	}
	if len(symlinkIndices) > 0 {
		workers := min(sftpSymlinkStatWorkers, len(symlinkIndices))
		jobs := make(chan int, len(symlinkIndices))
		for _, idx := range symlinkIndices {
			jobs <- idx
		}
		close(jobs)
		var wg sync.WaitGroup
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for idx := range jobs {
					if ctx.Err() != nil {
						return
					}
					fullPath := entries[idx].Path
					if target, rerr := awaitSFTP(ctx, s.client, func() (string, error) {
						return s.client.ReadLink(fullPath)
					}); rerr == nil {
						entries[idx].LinkTarget = target
					}
					if ctx.Err() != nil {
						return
					}
					if st, serr := awaitSFTP(ctx, s.client, func() (os.FileInfo, error) {
						return s.client.Stat(fullPath)
					}); serr == nil {
						entries[idx].IsDir = st.IsDir()
						entries[idx].Size = st.Size()
					}
				}
			}()
		}
		wg.Wait()
		if err := ctx.Err(); err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				return nil, fmt.Errorf("sftp list timed out: %w", ErrConnectionTimeout)
			}
			return nil, err
		}
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].IsDir != entries[j].IsDir {
			return entries[i].IsDir
		}
		return entries[i].Name < entries[j].Name
	})
	return entries, nil
}

func (s *SftpFS) Stat(ctx context.Context, p string) (Entry, error) {
	if err := ctx.Err(); err != nil {
		return Entry{}, err
	}
	p = s.CleanPath(p)
	linfo, err := awaitSFTP(ctx, s.client, func() (os.FileInfo, error) {
		return s.client.Lstat(p)
	})
	if err != nil {
		return Entry{}, mapSftpErr(err)
	}
	isSymlink := linfo.Mode()&os.ModeSymlink != 0
	entry := Entry{
		Name:        path.Base(p),
		Path:        p,
		IsDir:       linfo.IsDir(),
		IsSymlink:   isSymlink,
		Size:        linfo.Size(),
		Mode:        uint32(linfo.Mode()),
		ModTimeUnix: linfo.ModTime().Unix(),
	}
	if isSymlink {
		if target, err := awaitSFTP(ctx, s.client, func() (string, error) {
			return s.client.ReadLink(p)
		}); err == nil {
			entry.LinkTarget = target
		}
		if st, err := awaitSFTP(ctx, s.client, func() (os.FileInfo, error) {
			return s.client.Stat(p)
		}); err == nil {
			entry.IsDir = st.IsDir()
			entry.Size = st.Size()
		}
	}
	return entry, nil
}

func (s *SftpFS) RealPath(ctx context.Context, p string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	clean := s.CleanPath(p)
	if resolved, err := s.client.RealPath(clean); err == nil && resolved != "" {
		return path.Clean(resolved), nil
	}
	// Walk upward to resolve the deepest existing ancestor via SFTP SSH_FXP_REALPATH.
	var suffix []string
	cur := clean
	for {
		parent := path.Dir(cur)
		if parent == cur {
			break
		}
		suffix = append([]string{path.Base(cur)}, suffix...)
		cur = parent
		if resolved, err := s.client.RealPath(cur); err == nil && resolved != "" {
			parts := append([]string{path.Clean(resolved)}, suffix...)
			return path.Join(parts...), nil
		}
	}
	return clean, nil
}

func (s *SftpFS) SameFile(ctx context.Context, pathA, pathB string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	cleanA := s.CleanPath(pathA)
	cleanB := s.CleanPath(pathB)
	if cleanA == cleanB {
		return true, nil
	}
	realA, errA := s.RealPath(ctx, cleanA)
	realB, errB := s.RealPath(ctx, cleanB)
	if errA == nil && errB == nil && realA == realB {
		return true, nil
	}
	// When SSH Exec is available, also check real remote (dev:ino) to catch hard-linked aliases.
	// Skip spawning remote stat commands if either path does not exist yet (e.g. brand-new copy target).
	if s.remoteFileID != nil {
		if _, err := s.client.Lstat(cleanA); err != nil {
			return false, nil
		}
		if _, err := s.client.Lstat(cleanB); err != nil {
			return false, nil
		}
		idA, eA := s.remoteFileID(ctx, cleanA)
		idB, eB := s.remoteFileID(ctx, cleanB)
		if eA == nil && eB == nil && idA != "" && idA == idB {
			return true, nil
		}
	}
	return false, nil
}

func (s *SftpFS) MkdirAll(ctx context.Context, p string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return mapSftpErr(s.client.MkdirAll(s.CleanPath(p)))
}

func (s *SftpFS) Remove(ctx context.Context, p string, recursive bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	p = s.CleanPath(p)
	if !recursive {
		err := s.client.Remove(p)
		if err != nil {
			// Try RemoveDirectory if it's an empty directory.
			if dirErr := s.client.RemoveDirectory(p); dirErr == nil {
				return nil
			}
		}
		return mapSftpErr(err)
	}
	info, err := s.client.Lstat(p)
	if err != nil {
		return mapSftpErr(err)
	}
	// Do not follow symlinks when deleting recursively; remove files and symlinks in 1 SFTP call.
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return mapSftpErr(s.client.Remove(p))
	}
	// Fast path: delete directories directly on the server via SSH Exec (`rm -rf -- <path>`)
	// to avoid thousands of sequential SFTP round-trips on large directory trees.
	if s.remoteRemove != nil {
		_ = s.remoteRemove(ctx, p)
		if err := ctx.Err(); err != nil {
			return err
		}
		// Verify via SFTP Lstat that the target is actually gone (handles chroot mismatches
		// and ensures real permission errors fall through to mapped SFTP errors).
		if _, lerr := s.client.Lstat(p); errors.Is(lerr, os.ErrNotExist) {
			return nil
		}
	}
	return mapSftpErr(s.removeRecursiveDir(ctx, p))
}

const sftpRemoveWorkers = 8

func (s *SftpFS) removeRecursiveDir(ctx context.Context, p string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	entries, err := s.client.ReadDir(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	var files []string
	var dirs []string
	for _, e := range entries {
		child := path.Join(p, e.Name())
		// ReadDir already provides entry mode; avoid an extra Lstat RTT per child.
		// Never follow symlinks when deleting recursively.
		if e.Mode()&os.ModeSymlink == 0 && e.IsDir() {
			dirs = append(dirs, child)
		} else {
			files = append(files, child)
		}
	}
	if len(files) > 0 {
		if err := s.removeFilesConcurrent(ctx, files); err != nil {
			return err
		}
	}
	for _, d := range dirs {
		if err := s.removeRecursiveDir(ctx, d); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.client.RemoveDirectory(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (s *SftpFS) removeFilesConcurrent(ctx context.Context, files []string) error {
	workers := sftpRemoveWorkers
	if len(files) < workers {
		workers = len(files)
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	jobs := make(chan string, len(files))
	for _, f := range files {
		jobs <- f
	}
	close(jobs)

	var errMu sync.Mutex
	var firstErr error
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for f := range jobs {
				if runCtx.Err() != nil {
					return
				}
				if err := s.client.Remove(f); err != nil && !errors.Is(err, os.ErrNotExist) {
					errMu.Lock()
					if firstErr == nil {
						firstErr = err
						cancel()
					}
					errMu.Unlock()
					return
				}
			}
		}()
	}
	wg.Wait()
	if firstErr != nil {
		return firstErr
	}
	return ctx.Err()
}

func (s *SftpFS) Rename(ctx context.Context, oldPath, newPath string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return mapSftpErr(s.client.Rename(s.CleanPath(oldPath), s.CleanPath(newPath)))
}

func (s *SftpFS) RenameNoReplace(ctx context.Context, oldPath, newPath string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	newPath = s.CleanPath(newPath)
	if _, err := s.client.Lstat(newPath); err == nil {
		return ErrAlreadyExists
	}
	if err := s.client.Rename(s.CleanPath(oldPath), newPath); err != nil {
		if _, lerr := s.client.Lstat(newPath); lerr == nil {
			return ErrAlreadyExists
		}
		return mapSftpErr(err)
	}
	return nil
}

func (s *SftpFS) AtomicReplace(ctx context.Context, oldPath, newPath string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	err := s.client.PosixRename(s.CleanPath(oldPath), s.CleanPath(newPath))
	if err != nil {
		var statusErr *sftp.StatusError
		if errors.As(err, &statusErr) && statusErr.FxCode() == sftp.ErrSSHFxOpUnsupported {
			return ErrUnsupported
		}
		if strings.Contains(strings.ToLower(err.Error()), "unsupported") || strings.Contains(strings.ToLower(err.Error()), "extension") {
			return ErrUnsupported
		}
		return mapSftpErr(err)
	}
	return nil
}

// ctxFile makes blocking pkg/sftp I/O respond to context cancellation: the
// operation runs in a goroutine; cancellation first closes the file handle and,
// if the connection is black-holed, escalates to closing the whole SFTP client
// so the pending request unblocks instead of hanging until TCP timeout.
type ctxFile struct {
	f     *sftp.File
	ctx   context.Context
	abort func()
}

type ioResult struct {
	n   int
	err error
}

var ctxFileGraceTimeout = 2 * time.Second

func (c *ctxFile) await(op func() (int, error)) (int, error) {
	ch := make(chan ioResult, 1)
	go func() {
		n, err := op()
		ch <- ioResult{n, err}
	}()
	select {
	case r := <-ch:
		return r.n, r.err
	case <-c.ctx.Done():
		if c.f != nil {
			go func() { _ = c.f.Close() }()
		}
		select {
		case <-ch:
		case <-time.After(ctxFileGraceTimeout):
			if c.abort != nil {
				c.abort()
			}
			select {
			case <-ch:
			case <-time.After(ctxFileGraceTimeout):
			}
		}
		return 0, c.ctx.Err()
	}
}

func (c *ctxFile) Read(p []byte) (int, error) {
	return c.await(func() (int, error) { return c.f.Read(p) })
}

func (c *ctxFile) ReadAt(p []byte, off int64) (int, error) {
	return c.await(func() (int, error) { return c.f.ReadAt(p, off) })
}

func (c *ctxFile) WriteAt(p []byte, off int64) (int, error) {
	return c.await(func() (int, error) { return c.f.WriteAt(p, off) })
}

func (c *ctxFile) Close() error { return c.f.Close() }

// SFTP v3 has no fsync opcode; durability relies on the server flushing at Close.
func (c *ctxFile) Sync() error { return nil }

func (s *SftpFS) OpenRead(ctx context.Context, p string, offset int64) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f, err := s.client.Open(s.CleanPath(p))
	if err != nil {
		return nil, mapSftpErr(err)
	}
	if offset > 0 {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			_ = f.Close()
			return nil, mapSftpErr(err)
		}
	}
	return &ctxFile{f: f, ctx: ctx, abort: func() { _ = s.client.Close() }}, nil
}

// OpenSnapshot measures the opened handle, which stays valid if the path is atomically replaced.
func (s *SftpFS) OpenSnapshot(ctx context.Context, p string) (SnapshotReader, os.FileInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	f, err := s.client.Open(s.CleanPath(p))
	if err != nil {
		return nil, nil, mapSftpErr(err)
	}
	reader := &ctxFile{f: f, ctx: ctx, abort: func() { _ = s.client.Close() }}
	var info os.FileInfo
	_, err = reader.await(func() (int, error) {
		var statErr error
		info, statErr = f.Stat()
		return 0, statErr
	})
	if err != nil {
		_ = reader.Close()
		return nil, nil, mapSftpErr(err)
	}
	if !info.Mode().IsRegular() || info.Size() < 0 {
		_ = reader.Close()
		return nil, nil, errors.New("snapshot downloads require a regular file")
	}
	return reader, info, nil
}

func (s *SftpFS) OpenWriteAt(ctx context.Context, p string, perm os.FileMode) (WriteAtCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	p = s.CleanPath(p)
	f, err := s.client.OpenFile(p, os.O_CREATE|os.O_RDWR)
	if err != nil {
		return nil, mapSftpErr(err)
	}
	if perm != 0 {
		_ = s.client.Chmod(p, perm.Perm())
	}
	return &ctxFile{f: f, ctx: ctx, abort: func() { _ = s.client.Close() }}, nil
}

func (s *SftpFS) Truncate(ctx context.Context, p string, size int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return mapSftpErr(s.client.Truncate(s.CleanPath(p), size))
}

func (s *SftpFS) SampleHash(ctx context.Context, p string, size int64) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	f, err := s.client.Open(s.CleanPath(p))
	if err != nil {
		return "", mapSftpErr(err)
	}
	defer f.Close()
	if size < 0 {
		info, err := f.Stat()
		if err != nil {
			return "", mapSftpErr(err)
		}
		size = info.Size()
	}
	return ComputeSampleHashFromReaderAt(&ctxFile{f: f, ctx: ctx, abort: func() { _ = s.client.Close() }}, size)
}

func (s *SftpFS) FullHash(ctx context.Context, p string) (string, error) {
	p = s.CleanPath(p)
	if digest, err := s.RemoteFullHash(ctx, p); err == nil {
		return digest, nil
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	// SFTP-only sequential readback full SHA-256 verification.
	f, err := s.client.Open(p)
	if err != nil {
		return "", mapSftpErr(err)
	}
	defer f.Close()
	return ComputeFullHashFromReader(ctx, &ctxFile{f: f, ctx: ctx, abort: func() { _ = s.client.Close() }})
}

// ForceClose tears down the SFTP subsystem so workers blocked on a dead
// connection unblock immediately; the pool keepalive then reconnects.
func (s *SftpFS) ForceClose() {
	_ = s.client.Close()
}

func (s *SftpFS) RemoteFullHash(ctx context.Context, p string) (string, error) {
	if s.remoteHash == nil {
		return "", ErrUnsupported
	}
	digest, err := s.remoteHash(ctx, s.CleanPath(p))
	if err != nil {
		return "", err
	}
	if decoded, err := hex.DecodeString(digest); err != nil || len(decoded) != 32 {
		return "", errors.New("invalid remote SHA-256 digest")
	}
	return strings.ToLower(digest), nil
}
