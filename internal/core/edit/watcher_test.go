package edit

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tuu-sftp/internal/core/transfer"
	"tuu-sftp/internal/core/vfs"
)

type remoteLikeFS struct {
	*vfs.LocalFS
}

func (r *remoteLikeFS) ID() string             { return "sftp:r1" }
func (r *remoteLikeFS) Kind() vfs.EndpointKind { return vfs.EndpointSFTP }

func TestRemoteEditWatchAndAtomicSaveSyncBack(t *testing.T) {
	tmp := t.TempDir()
	remoteDir := filepath.Join(tmp, "remote")
	cacheDir := filepath.Join(tmp, "cache")
	if err := os.MkdirAll(remoteDir, 0o755); err != nil {
		t.Fatal(err)
	}
	remoteFile := filepath.Join(remoteDir, "nginx.conf")
	if err := os.WriteFile(remoteFile, []byte("worker_processes 1;\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	rfs := &remoteLikeFS{LocalFS: vfs.NewLocalFS()}
	syncedCh := make(chan EditEvent, 4)

	mgr := NewManager(cacheDir, func(id string) (transfer.EndpointInfo, error) {
		return transfer.EndpointInfo{FS: rfs}, nil
	}, func(ev EditEvent) {
		if ev.Status == "synced" {
			syncedCh <- ev
		}
	})
	mgr.PollInterval = 40 * time.Millisecond
	mgr.LaunchFunc = func(ctx context.Context, localPath, editorCmd string) error {
		return nil // no GUI process during unit test
	}
	defer mgr.CloseAll()

	sess, err := mgr.OpenRemoteFile(context.Background(), "sftp:r1", remoteFile, "")
	if err != nil {
		t.Fatalf("open remote edit: %v", err)
	}

	// Simulate atomic rename-on-save (like Neovim / VSCode replacing the file's inode).
	newContent := []byte("worker_processes auto;\n")
	atomicTmp := sess.LocalPath + ".nvim.tmp"
	if err := os.WriteFile(atomicTmp, newContent, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(atomicTmp, sess.LocalPath); err != nil {
		t.Fatal(err)
	}

	select {
	case <-syncedCh:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for automatic remote sync-back")
	}

	gotRemote, err := os.ReadFile(remoteFile)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotRemote) != string(newContent) {
		t.Fatalf("remote file not updated: got %q want %q", string(gotRemote), string(newContent))
	}

	// The external editor can remain open after automatic uploads are stopped.
	mgr.StopSession(sess.ID)
	if data, err := os.ReadFile(sess.LocalPath); err != nil || string(data) != string(newContent) {
		t.Fatalf("working file lost after StopSession: %q, %v", data, err)
	}
}

func TestRemoteEditPreservesBothVersionsOnConflictOrDisconnect(t *testing.T) {
	for _, test := range []struct {
		name         string
		disconnected bool
		duringUpload bool
	}{
		{name: "remote changed before upload"},
		{name: "remote changed during upload", duringUpload: true},
		{name: "connection lost before upload", disconnected: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			tmp := t.TempDir()
			remotePath := filepath.Join(tmp, "remote.txt")
			write := func(name, data string) {
				t.Helper()
				if err := os.WriteFile(name, []byte(data), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			write(remotePath, "initial")
			var offline atomic.Bool
			var fs vfs.FileSystem = &remoteLikeFS{LocalFS: vfs.NewLocalFS()}
			if test.duringUpload {
				fs = &changeBeforeReserveFS{FileSystem: fs, remotePath: remotePath}
			}
			events := make(chan EditEvent, 8)
			mgr := NewManager(filepath.Join(tmp, "edit"), func(string) (transfer.EndpointInfo, error) {
				if offline.Load() {
					return transfer.EndpointInfo{}, vfs.ErrGenericFailure
				}
				return transfer.EndpointInfo{FS: fs}, nil
			}, func(ev EditEvent) {
				select {
				case events <- ev:
				default:
				}
			})
			mgr.LaunchFunc = nil
			mgr.PollInterval = 15 * time.Millisecond
			defer mgr.CloseAll()
			session, err := mgr.OpenRemoteFile(context.Background(), "sftp:test", remotePath, "")
			if err != nil {
				t.Fatal(err)
			}
			wantRemote := "new server version"
			if test.disconnected {
				offline.Store(true)
				wantRemote = "initial"
			} else if !test.duringUpload {
				write(remotePath, wantRemote)
			}
			write(session.LocalPath, "unique local changes")
			timer := time.NewTimer(2 * time.Second)
			defer timer.Stop()
			waiting := true
			for waiting {
				select {
				case ev := <-events:
					if ev.Status == "synced" {
						t.Fatal("conflicted or offline edit reported uploaded")
					}
					waiting = ev.Status != "error"
				case <-timer.C:
					t.Fatal("did not receive upload error")
				}
			}
			mgr.StopSession(session.ID)
			if got, err := os.ReadFile(remotePath); err != nil || string(got) != wantRemote {
				t.Fatalf("remote version: got %q, want %q, err=%v", got, wantRemote, err)
			}
			if got, err := os.ReadFile(session.LocalPath); err != nil || string(got) != "unique local changes" {
				t.Fatalf("unsynced edits lost after stopping: %q, %v", got, err)
			}
		})
	}
}

type changeBeforeReserveFS struct {
	vfs.FileSystem
	remotePath string
}

func (fs *changeBeforeReserveFS) RenameNoReplace(ctx context.Context, oldPath, newPath string) error {
	if oldPath == fs.remotePath && strings.Contains(newPath, ".tuu-bak.") {
		if err := os.WriteFile(oldPath, []byte("new server version"), 0o600); err != nil {
			return err
		}
	}
	return fs.FileSystem.RenameNoReplace(ctx, oldPath, newPath)
}

func TestBuildEditorCommand(t *testing.T) {
	t.Setenv("TERMINAL", "")
	fakeLookPath := func(available ...string) func(string) (string, error) {
		set := map[string]bool{}
		for _, a := range available {
			set[a] = true
		}
		return func(bin string) (string, error) {
			if set[bin] {
				return "/usr/bin/" + bin, nil
			}
			return "", errors.New("not found")
		}
	}

	got, err := buildEditorCommand("/tmp/my file.toml", `code --reuse-window`, fakeLookPath())
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"code", "--reuse-window", "/tmp/my file.toml"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}

	got, err = buildEditorCommand("/tmp/a.txt", `"/opt/My Editor/bin" --file {file} --wait`, fakeLookPath())
	if err != nil {
		t.Fatal(err)
	}
	want = []string{"/opt/My Editor/bin", "--file", "/tmp/a.txt", "--wait"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}

	got, err = buildEditorCommand("/tmp/a.txt", `nvim`, fakeLookPath("kitty"))
	if err != nil {
		t.Fatal(err)
	}
	want = []string{"kitty", "-e", "nvim", "/tmp/a.txt"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}

	got, err = buildEditorCommand("/tmp/a.txt", `alacritty -e nvim %f`, fakeLookPath("kitty"))
	if err != nil {
		t.Fatal(err)
	}
	want = []string{"alacritty", "-e", "nvim", "/tmp/a.txt"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}

	// 0-byte .err file under System Default must prefer text editor over xdg-open.
	t.Setenv("VISUAL", "")
	t.Setenv("EDITOR", "")
	tmp := t.TempDir()
	emptyErr := filepath.Join(tmp, "job.err")
	if err := os.WriteFile(emptyErr, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err = buildEditorCommand(emptyErr, "", fakeLookPath("xdg-open", "mousepad"))
	if err != nil {
		t.Fatal(err)
	}
	want = []string{"mousepad", emptyErr}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("empty .err got %v, want %v", got, want)
	}

	// Non-empty binary/image file under System Default still uses xdg-open.
	imgFile := filepath.Join(tmp, "plot.png")
	if err := os.WriteFile(imgFile, []byte{0x89, 'P', 'N', 'G'}, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err = buildEditorCommand(imgFile, "", fakeLookPath("xdg-open", "mousepad"))
	if err != nil {
		t.Fatal(err)
	}
	want = []string{"/usr/bin/xdg-open", imgFile}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("non-empty .png got %v, want %v", got, want)
	}
}
