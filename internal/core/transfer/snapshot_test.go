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
	onRead func() error
}

func (s *snapshotTestFS) OpenSnapshot(ctx context.Context, path string) (vfs.SnapshotReader, int64, error) {
	reader, length, err := s.SftpFS.OpenSnapshot(ctx, path)
	if err != nil || s.onRead == nil {
		return reader, length, err
	}
	return &mutatingSnapshotReader{SnapshotReader: reader, mutate: s.onRead}, length, nil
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
			clientConn, serverConn := net.Pipe()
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
			remote := &snapshotTestFS{SftpFS: vfs.NewSftpFS("snapshot-test", client, nil), onRead: func() error {
				return tc.mutate(remotePath, tc.updated)
			}}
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
