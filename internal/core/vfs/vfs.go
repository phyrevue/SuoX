package vfs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
)

type EndpointKind string

const (
	EndpointLocal EndpointKind = "local"
	EndpointSFTP  EndpointKind = "sftp"
)

const SampleChunkSize int64 = 64 * 1024

var (
	ErrUnsupported       = errors.New("vfs: operation not supported")
	ErrNotFound          = errors.New("vfs: path not found")
	ErrPermission        = errors.New("vfs: permission denied")
	ErrAlreadyExists     = errors.New("vfs: target already exists")
	ErrGenericFailure    = errors.New("vfs: generic failure")
	ErrConnectionTimeout = errors.New("vfs: connection timed out")
)

type Entry struct {
	Name        string `json:"name"`
	Path        string `json:"path"`
	IsDir       bool   `json:"isDir"`
	IsSymlink   bool   `json:"isSymlink"`
	LinkTarget  string `json:"linkTarget,omitempty"`
	Size        int64  `json:"size"`
	Mode        uint32 `json:"mode"`
	ModTimeUnix int64  `json:"modTimeUnix"`
}

// WriteAtCloser allows explicit-offset writes (supporting concurrent chunked writes
// with deterministic contiguous-watermark tracking).
type WriteAtCloser interface {
	io.WriterAt
	io.Closer
	Sync() error
}

type SnapshotReader interface {
	io.ReaderAt
	io.Closer
}

type FileSystem interface {
	ID() string
	Kind() EndpointKind
	CleanPath(p string) string
	Join(elem ...string) string
	Dir(p string) string
	Base(p string) string

	List(ctx context.Context, dir string) ([]Entry, error)
	Stat(ctx context.Context, path string) (Entry, error)
	// RealPath resolves symlinks to a canonical absolute path (resolving the deepest existing ancestor if path does not exist yet).
	RealPath(ctx context.Context, path string) (string, error)
	// SameFile reports whether pathA and pathB refer to the same underlying file/directory
	// (via OS/server inode identity when both exist, or canonical RealPath equality).
	SameFile(ctx context.Context, pathA, pathB string) (bool, error)
	MkdirAll(ctx context.Context, path string) error
	Remove(ctx context.Context, path string, recursive bool) error

	// Rename performs a pure rename (never copies across filesystems).
	// On SFTP v3, Rename fails if newPath already exists.
	Rename(ctx context.Context, oldPath, newPath string) error
	// RenameNoReplace performs a pure rename and fails with ErrAlreadyExists if newPath exists.
	RenameNoReplace(ctx context.Context, oldPath, newPath string) error
	// AtomicReplace atomically replaces newPath with oldPath (POSIX rename / posix-rename@openssh.com).
	// Returns ErrUnsupported if the remote server lacks atomic replace support.
	AtomicReplace(ctx context.Context, oldPath, newPath string) error

	OpenRead(ctx context.Context, path string, offset int64) (io.ReadCloser, error)
	OpenWriteAt(ctx context.Context, path string, perm os.FileMode) (WriteAtCloser, error)
	Truncate(ctx context.Context, path string, size int64) error

	// SampleHash computes SHA-256 over size + head/middle/tail 64KB slices.
	SampleHash(ctx context.Context, path string, size int64) (string, error)
	// FullHash computes full-file SHA-256. On remote SFTP-only hosts it falls back to sequential readback.
	FullHash(ctx context.Context, path string) (string, error)
	// RemoteFullHash computes the digest on the server without a file-read fallback.
	RemoteFullHash(ctx context.Context, path string) (string, error)
	// SupportsRemoteFullHash reports whether FullHash executes locally or on the remote host without local bandwidth.
	SupportsRemoteFullHash() bool
}

// SharesNamespace reports whether same-file and ancestor checks can be applied
// across two connections, even if they came from different saved site entries.
func SharesNamespace(a, b FileSystem) bool {
	if a.ID() == b.ID() {
		return true
	}
	left, leftOK := a.(*SftpFS)
	right, rightOK := b.(*SftpFS)
	return leftOK && rightOK && left.namespace != "" && left.namespace == right.namespace
}

// ComputeSampleHashFromReaderAt calculates a deterministic SHA-256 digest over
// file size plus head, middle, and tail 64KB segments.
func ComputeSampleHashFromReaderAt(r io.ReaderAt, size int64) (string, error) {
	h := sha256.New()
	fmt.Fprintf(h, "size:%d;", size)
	if size == 0 {
		return hex.EncodeToString(h.Sum(nil)), nil
	}

	readSegment := func(offset int64, length int64) error {
		if length <= 0 {
			return nil
		}
		buf := make([]byte, length)
		n, err := r.ReadAt(buf, offset)
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		h.Write(buf[:n])
		return nil
	}

	if size <= SampleChunkSize*3 {
		if err := readSegment(0, size); err != nil {
			return "", err
		}
		return hex.EncodeToString(h.Sum(nil)), nil
	}

	midOffset := (size - SampleChunkSize) / 2
	tailOffset := size - SampleChunkSize
	if err := readSegment(0, SampleChunkSize); err != nil {
		return "", err
	}
	if err := readSegment(midOffset, SampleChunkSize); err != nil {
		return "", err
	}
	if err := readSegment(tailOffset, SampleChunkSize); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// ComputeFullHashFromReader streams all bytes into SHA-256.
func ComputeFullHashFromReader(ctx context.Context, r io.Reader) (string, error) {
	h := sha256.New()
	buf := make([]byte, 256*1024)
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		n, err := r.Read(buf)
		if n > 0 {
			h.Write(buf[:n])
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// ShellQuote escapes a string using POSIX single-quote semantics.
func ShellQuote(s string) string {
	out := make([]byte, 0, len(s)+2)
	out = append(out, '\'')
	for i := 0; i < len(s); i++ {
		if s[i] == '\'' {
			out = append(out, '\'', '\\', '\'', '\'')
		} else {
			out = append(out, s[i])
		}
	}
	out = append(out, '\'')
	return string(out)
}
