package transfer

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pkg/sftp"

	"tuu-sftp/internal/core/store"
	"tuu-sftp/internal/core/vfs"
)

type snapshotTestFS struct {
	*vfs.SftpFS
	onOpen func(path string) error
	onRead func() error
}

func newSnapshotSFTP(t *testing.T) *snapshotTestFS {
	t.Helper()
	clientConn, serverConn := net.Pipe()
	t.Cleanup(func() { _ = clientConn.Close(); _ = serverConn.Close() })
	server, err := sftp.NewServer(serverConn)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = server.Serve() }()
	t.Cleanup(func() { _ = server.Close() })
	client, err := sftp.NewClientPipe(clientConn, clientConn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return &snapshotTestFS{SftpFS: vfs.NewSftpFS("snapshot-test", client, nil)}
}

func (s *snapshotTestFS) OpenSnapshot(ctx context.Context, path string) (vfs.SnapshotReader, os.FileInfo, error) {
	if s.onOpen != nil {
		if err := s.onOpen(path); err != nil {
			return nil, nil, err
		}
	}
	reader, info, err := s.SftpFS.OpenSnapshot(ctx, path)
	if err != nil || s.onRead == nil {
		return reader, info, err
	}
	return &mutatingSnapshotReader{SnapshotReader: reader, mutate: s.onRead}, info, nil
}

type mutatingSnapshotReader struct {
	vfs.SnapshotReader
	mutate func() error
}

func (r *mutatingSnapshotReader) ReadAt(p []byte, offset int64) (int, error) {
	n, err := r.SnapshotReader.ReadAt(p, offset)
	if n > 0 && r.mutate != nil {
		mutate := r.mutate
		r.mutate = nil
		if mutationErr := mutate(); mutationErr != nil {
			return 0, mutationErr
		}
	}
	return n, err
}

func TestSnapshotDownloadFromChangingSFTPFile(t *testing.T) {
	for _, tc := range []struct {
		name      string
		filename  string
		initial   string
		updated   string
		mutate    func(string, string) error
		wantRetry bool
	}{
		{"append CSV", "gpu.csv", "value\n12\n", "value\n12\n99\n", func(path, value string) error {
			f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				return err
			}
			_, err = f.WriteString(value[len("value\n12\n"):])
			return errors.Join(err, f.Close())
		}, false},
		{"replace JSON", "summary.json", "{\"samples\":1}\n", "{\"samples\":2}\n", func(path, value string) error {
			if err := os.WriteFile(path+".tmp", []byte(value), 0o600); err != nil {
				return err
			}
			return os.Rename(path+".tmp", path)
		}, false},
		{"rewrite prefix", "system.csv", "value\n12\n", "value\n99\n", func(path, value string) error {
			return os.WriteFile(path, []byte(value), 0o600)
		}, true},
		{"truncate source", "system.csv", "value\n12\n", "", func(path, _ string) error {
			return os.Truncate(path, 0)
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, srcDir, dstDir := newTestEnv(t)
			remotePath := filepath.Join(srcDir, tc.filename)
			dstPath := filepath.Join(dstDir, tc.filename)
			if err := os.WriteFile(remotePath, []byte(tc.initial), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(dstPath, []byte("existing local file"), 0o600); err != nil {
				t.Fatal(err)
			}
			remote := newSnapshotSFTP(t)
			remote.onRead = func() error {
				return tc.mutate(remotePath, tc.updated)
			}
			local := vfs.NewLocalFS()
			q := NewQueue(db, func(id string) (EndpointInfo, error) {
				if id == remote.ID() {
					return EndpointInfo{FS: remote}, nil
				}
				return EndpointInfo{FS: local}, nil
			}, nil)
			task, err := q.Enqueue(context.Background(), EnqueueRequest{
				Kind: store.TaskCopy, SnapshotDownload: true, SrcEndpoint: remote.ID(), DstEndpoint: local.ID(),
				SrcPath: remotePath, DstDir: dstDir, ConflictPolicy: store.ConflictOverwrite,
			})
			if err != nil {
				t.Fatal(err)
			}
			q.WaitTask(task.ID)
			want := tc.initial
			if tc.wantRetry {
				item := reloadItem(t, db, task.ID)
				if item.State != store.StateFailed || !strings.Contains(item.ErrorMsg, ErrSnapshotChanged.Error()) {
					t.Fatalf("changed snapshot = %+v", item)
				}
				if _, err := os.Stat(item.StagePath); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("failed snapshot staging file was left behind: %v", err)
				}
				remote.onRead = nil
				if err := q.ResumeTask(task.ID); err != nil {
					t.Fatal(err)
				}
				q.WaitTask(task.ID)
				want = tc.updated
			}
			result, err := db.GetTask(task.ID)
			if err != nil || !result.SnapshotDownload || result.State != store.StateDone || result.Kind != store.TaskCopy ||
				result.TransferredBytes != int64(len(want)) || result.TotalBytes != int64(len(want)) || result.DstPath == dstPath {
				t.Fatalf("snapshot result = %+v, %v", result, err)
			}
			for path, value := range map[string]string{result.DstPath: want, dstPath: "existing local file", remotePath: tc.updated} {
				if body, err := os.ReadFile(path); err != nil || string(body) != value {
					t.Fatalf("%s = %q, %v; want %q", path, body, err, value)
				}
			}
			if item := reloadItem(t, db, task.ID); item.VerifyMode != store.VerifyFullSHA256 || item.ExpectedDigest != ComputeBytesSHA256([]byte(want)) {
				t.Fatalf("incorrect verified snapshot evidence: %+v", item)
			}
		})
	}
}

func TestPreferredSnapshotDirectoryPreservesConflictPolicyAndTotals(t *testing.T) {
	db, src, dst := newTestEnv(t)
	remote := newSnapshotSFTP(t)
	local := vfs.NewLocalFS()
	q := NewQueue(db, func(id string) (EndpointInfo, error) {
		if id == remote.ID() {
			return EndpointInfo{FS: remote}, nil
		}
		return EndpointInfo{FS: local}, nil
	}, nil)
	const oldCSV = "bytes\n1\n"
	const newCSV = oldCSV + "2\n"
	sourceFile := filepath.Join(src, "b.csv")
	dstRoot := filepath.Join(dst, filepath.Base(src))
	if err := os.Mkdir(dstRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	for path, contents := range map[string]string{
		filepath.Join(src, "a.json"): "{}", sourceFile: oldCSV,
		filepath.Join(dstRoot, "a.json"): "old target",
	} {
		if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Grow b.csv after Enqueue's directory scan and right before b.csv is opened,
	// deterministic under concurrent directory workers.
	remote.onOpen = func(p string) error {
		if p == sourceFile {
			return os.WriteFile(sourceFile, []byte(newCSV), 0o600)
		}
		return nil
	}
	task, err := q.Enqueue(context.Background(), EnqueueRequest{
		Kind: store.TaskCopy, SrcEndpoint: remote.ID(), DstEndpoint: local.ID(), SrcPath: src, DstDir: dst,
		PreferSnapshotDownload: true, ConflictPolicy: store.ConflictOverwrite,
	})
	if err != nil {
		t.Fatal(err)
	}
	q.WaitTask(task.ID)
	finished, err := db.GetTask(task.ID)
	total := int64(len("{}") + len(newCSV))
	if err != nil || finished.State != store.StateDone || !finished.SnapshotDownload || !finished.IsDir ||
		finished.ConflictPolicy != store.ConflictOverwrite || finished.DstPath != dstRoot ||
		finished.TotalBytes != total || finished.TransferredBytes != total {
		t.Fatalf("snapshot directory result = %+v, %v", finished, err)
	}
	for name, value := range map[string]string{"a.json": "{}", "b.csv": newCSV} {
		if body, err := os.ReadFile(filepath.Join(dstRoot, name)); err != nil || string(body) != value {
			t.Fatalf("snapshot %s = %q, %v; want %q", name, body, err, value)
		}
	}
	remote.onOpen = nil
	remote.onRead = func() error { return errors.New("non-snapshot tasks must not open a snapshot") }
	for _, request := range []EnqueueRequest{
		{Kind: store.TaskCopy, SrcEndpoint: remote.ID(), DstEndpoint: local.ID(), SrcPath: sourceFile, DstDir: dst},
		{Kind: store.TaskMove, SrcEndpoint: remote.ID(), DstEndpoint: local.ID(), SrcPath: sourceFile, DstDir: dst, PreferSnapshotDownload: true},
	} {
		task, err := q.Enqueue(context.Background(), request)
		if err != nil {
			t.Fatal(err)
		}
		q.WaitTask(task.ID)
		finished, err := db.GetTask(task.ID)
		if err != nil || finished.SnapshotDownload || finished.State != store.StateDone {
			t.Fatalf("regular %s result = %+v, %v", request.Kind, finished, err)
		}
	}
}
