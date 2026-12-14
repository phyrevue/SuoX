package edit

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"suox/internal/core/transfer"
	"suox/internal/core/vfs"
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

type countingReadFS struct {
	vfs.FileSystem
	bytesRead atomic.Int64
}

type countingReader struct {
	io.ReadCloser
	counter *atomic.Int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.ReadCloser.Read(p)
	c.counter.Add(int64(n))
	return n, err
}

func (c *countingReadFS) OpenRead(ctx context.Context, p string, offset int64) (io.ReadCloser, error) {
	rc, err := c.FileSystem.OpenRead(ctx, p, offset)
	if err != nil {
		return nil, err
	}
	return &countingReader{ReadCloser: rc, counter: &c.bytesRead}, nil
}

func TestReopenRefreshesGrowingRemoteFileIncrementallyAndPreservesLocalEdits(t *testing.T) {
	tmp := t.TempDir()
	remotePath := filepath.Join(tmp, "vasp.out")
	initial := bytes.Repeat([]byte("DAV: 1 -0.12822979E+03\n"), 4000) // ~92 KiB (> 64 KiB skip threshold)
	if err := os.WriteFile(remotePath, initial, 0o644); err != nil {
		t.Fatal(err)
	}

	cfs := &countingReadFS{FileSystem: &remoteLikeFS{LocalFS: vfs.NewLocalFS()}}
	syncedCh := make(chan EditEvent, 4)
	mgr := NewManager(filepath.Join(tmp, "cache"), func(string) (transfer.EndpointInfo, error) {
		return transfer.EndpointInfo{FS: cfs}, nil
	}, func(ev EditEvent) {
		if ev.Status == "synced" || ev.Status == "syncing" {
			syncedCh <- ev
		}
	})
	mgr.PollInterval = 25 * time.Millisecond
	mgr.LaunchFunc = nil
	defer mgr.CloseAll()

	sess, err := mgr.OpenRemoteFile(context.Background(), "sftp:r1", remotePath, "")
	if err != nil {
		t.Fatalf("initial open: %v", err)
	}
	if got := cfs.bytesRead.Load(); got != int64(len(initial)) {
		t.Fatalf("initial bytesRead = %d, want %d", got, len(initial))
	}

	// Wait past the local stat settle window so fast-path stat checks engage.
	time.Sleep(40 * time.Millisecond)

	// 1. Re-opening an unchanged large file must transfer 0 bytes.
	cfs.bytesRead.Store(0)
	if _, err := mgr.OpenRemoteFile(context.Background(), "sftp:r1", remotePath, ""); err != nil {
		t.Fatalf("unchanged reopen: %v", err)
	}
	if got := cfs.bytesRead.Load(); got != 0 {
		t.Fatalf("unchanged large reopen read %d bytes, want 0", got)
	}

	// 2. Appending 2 KiB to the remote file must refresh incrementally (anchors + delta only).
	delta := bytes.Repeat([]byte("DAV: 21 -0.13222914E+03\n"), 80) // ~1.9 KiB
	f, err := os.OpenFile(remotePath, os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(delta); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	_ = f.Close()

	cfs.bytesRead.Store(0)
	if _, err := mgr.OpenRemoteFile(context.Background(), "sftp:r1", remotePath, ""); err != nil {
		t.Fatalf("incremental reopen: %v", err)
	}
	readOnAppend := cfs.bytesRead.Load()
	maxExpected := 2*editAnchorWindow + int64(len(delta))
	if readOnAppend > maxExpected {
		t.Fatalf("incremental reopen read %d bytes (full download?), want <= %d", readOnAppend, maxExpected)
	}
	gotLocal, err := os.ReadFile(sess.LocalPath)
	if err != nil {
		t.Fatal(err)
	}
	wantAppended := append(append([]byte{}, initial...), delta...)
	if !bytes.Equal(gotLocal, wantAppended) {
		t.Fatalf("local copy after incremental refresh does not match remote (got %d bytes, want %d)", len(gotLocal), len(wantAppended))
	}
	// Incremental refresh must NOT trigger a spurious upload back to remote.
	select {
	case ev := <-syncedCh:
		t.Fatalf("unexpected sync event after remote refresh: %+v", ev)
	case <-time.After(80 * time.Millisecond):
	}

	// 3. Rewriting the prefix (e.g. restarted job) must detect anchor mismatch and re-download cleanly.
	restarted := bytes.Repeat([]byte("NEW RUN DAV: 1 -0.10000000E+03\n"), 4500)
	if err := os.WriteFile(remotePath, restarted, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.OpenRemoteFile(context.Background(), "sftp:r1", remotePath, ""); err != nil {
		t.Fatalf("restarted reopen: %v", err)
	}
	gotLocal, err = os.ReadFile(sess.LocalPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotLocal, restarted) {
		t.Fatalf("local copy after prefix rewrite did not match restarted remote file")
	}

	// 4. Subsequent user edit after incremental/full refresh must still sync back cleanly
	// (verifies running SHA-256 baseline stayed exact).
	userEdit := append(append([]byte{}, restarted...), []byte("# user note\n")...)
	if err := os.WriteFile(sess.LocalPath, userEdit, 0o600); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(2 * time.Second)
	for {
		select {
		case ev := <-syncedCh:
			if ev.Status == "synced" {
				goto syncedOK
			}
		case <-deadline:
			t.Fatal("timed out waiting for user edit to sync after refresh")
		}
	}
syncedOK:
	gotRemote, err := os.ReadFile(remotePath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotRemote, userEdit) {
		t.Fatalf("remote file missing user edit after sync")
	}

	// 5. Unsynced local changes must NOT be overwritten on reopen.
	mgr.PollInterval = time.Hour // prevent background sync during check
	// Stop and start a fresh session with long poll interval to simulate an unsynced local edit.
	mgr.StopSession(sess.ID)
	mgrSlow := NewManager(filepath.Join(tmp, "cache2"), func(string) (transfer.EndpointInfo, error) {
		return transfer.EndpointInfo{FS: cfs}, nil
	}, nil)
	mgrSlow.PollInterval = time.Hour
	mgrSlow.LaunchFunc = nil
	defer mgrSlow.CloseAll()

	sess2, err := mgrSlow.OpenRemoteFile(context.Background(), "sftp:r1", remotePath, "")
	if err != nil {
		t.Fatal(err)
	}
	localUnsynced := []byte("unsynced local edit")
	if err := os.WriteFile(sess2.LocalPath, localUnsynced, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(remotePath, []byte("remote changed too"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := mgrSlow.OpenRemoteFile(context.Background(), "sftp:r1", remotePath, ""); err != nil {
		t.Fatal(err)
	}
	gotLocal2, err := os.ReadFile(sess2.LocalPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotLocal2, localUnsynced) {
		t.Fatalf("unsynced local edit was overwritten: got %q, want %q", gotLocal2, localUnsynced)
	}
}

type maxBufReader struct {
	io.ReadCloser
	maxBuf *atomic.Int64
}

func (r *maxBufReader) Read(p []byte) (int, error) {
	if int64(len(p)) > r.maxBuf.Load() {
		r.maxBuf.Store(int64(len(p)))
	}
	return r.ReadCloser.Read(p)
}

type maxBufReadFS struct {
	vfs.FileSystem
	maxBuf atomic.Int64
}

func (f *maxBufReadFS) OpenRead(ctx context.Context, p string, offset int64) (io.ReadCloser, error) {
	rc, err := f.FileSystem.OpenRead(ctx, p, offset)
	if err != nil {
		return nil, err
	}
	return &maxBufReader{ReadCloser: rc, maxBuf: &f.maxBuf}, nil
}

func TestOpenRemoteFileUsesLargeReadBufferAndEmitsProgress(t *testing.T) {
	tmp := t.TempDir()
	remotePath := filepath.Join(tmp, "md.out")
	payload := bytes.Repeat([]byte("STEP 1000 E=-123.456\n"), 120000) // ~2.5 MiB
	if err := os.WriteFile(remotePath, payload, 0o644); err != nil {
		t.Fatal(err)
	}

	bfs := &maxBufReadFS{FileSystem: vfs.NewLocalFS()}
	var progressEvents []EditEvent
	var evMu sync.Mutex
	mgr := NewManager(filepath.Join(tmp, "cache"), func(string) (transfer.EndpointInfo, error) {
		return transfer.EndpointInfo{FS: bfs}, nil
	}, func(ev EditEvent) {
		if ev.Status == "downloading" {
			evMu.Lock()
			progressEvents = append(progressEvents, ev)
			evMu.Unlock()
		}
	})
	mgr.PollInterval = time.Hour
	mgr.LaunchFunc = nil
	defer mgr.CloseAll()

	sess, err := mgr.OpenRemoteFile(context.Background(), "sftp:r1", remotePath, "")
	if err != nil {
		t.Fatalf("OpenRemoteFile: %v", err)
	}

	if gotBuf := bfs.maxBuf.Load(); gotBuf < editDownloadBufSize {
		t.Fatalf("expected read buffer >= %d bytes for SFTP pipelining, got %d", editDownloadBufSize, gotBuf)
	}
	evMu.Lock()
	defer evMu.Unlock()
	if len(progressEvents) == 0 {
		t.Fatalf("expected downloading progress events, got 0")
	}
	last := progressEvents[len(progressEvents)-1]
	if last.DownloadedBytes != int64(len(payload)) || last.TotalBytes != int64(len(payload)) {
		t.Fatalf("unexpected final progress event: %+v", last)
	}
	got, err := os.ReadFile(sess.LocalPath)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("downloaded local file mismatch: err=%v len=%d want=%d", err, len(got), len(payload))
	}
}

func TestCleanSessionMarkerAndStartupPrune(t *testing.T) {
	tmp := t.TempDir()
	cacheRoot := filepath.Join(tmp, "cache")
	cleanRemote := filepath.Join(tmp, "clean.txt")
	postEditRemote := filepath.Join(tmp, "post-edit.txt")
	dirtyRemote := filepath.Join(tmp, "dirty.txt")
	for p, body := range map[string]string{
		cleanRemote:    "read only content\n",
		postEditRemote: "before stop content\n",
		dirtyRemote:    "initial content\n",
	} {
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	localFS := vfs.NewLocalFS()
	mgr := NewManager(cacheRoot, func(string) (transfer.EndpointInfo, error) {
		return transfer.EndpointInfo{FS: localFS}, nil
	}, nil)
	mgr.PollInterval = time.Hour
	mgr.LaunchFunc = nil

	cleanSess, err := mgr.OpenRemoteFile(context.Background(), "sftp:r1", cleanRemote, "")
	if err != nil {
		t.Fatal(err)
	}
	postEditSess, err := mgr.OpenRemoteFile(context.Background(), "sftp:r1", postEditRemote, "")
	if err != nil {
		t.Fatal(err)
	}
	dirtySess, err := mgr.OpenRemoteFile(context.Background(), "sftp:r1", dirtyRemote, "")
	if err != nil {
		t.Fatal(err)
	}

	// Modify dirtySess BEFORE stopping so it has unsynced edits when closed.
	if err := os.WriteFile(dirtySess.LocalPath, []byte("unsynced edit before close\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	mgr.CloseAll()

	// All working files must still exist right after CloseAll (external editors may still be open).
	for _, p := range []string{cleanSess.LocalPath, postEditSess.LocalPath, dirtySess.LocalPath} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("expected working file %s to remain after CloseAll: %v", p, err)
		}
	}

	// cleanSess and postEditSess were unmodified on stop -> clean marker written;
	// dirtySess had unsynced edits -> no clean marker.
	if _, err := os.Stat(filepath.Join(filepath.Dir(cleanSess.LocalPath), editCleanMarkerName)); err != nil {
		t.Fatalf("expected clean marker for unmodified session: %v", err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(dirtySess.LocalPath), editCleanMarkerName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("dirty session should not receive clean marker, got err=%v", err)
	}

	// Simulate user saving a same-size edit AFTER SuoX stopped watching.
	if err := os.WriteFile(postEditSess.LocalPath, []byte("AFTER  stop content\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Simulate next app startup with a fresh Manager pointing to the same cacheRoot.
	mgr2 := NewManager(cacheRoot, func(string) (transfer.EndpointInfo, error) {
		return transfer.EndpointInfo{FS: localFS}, nil
	}, nil)
	removed := mgr2.PruneStaleCache(DefaultCacheMaxAge, DefaultCacheMaxBytes)
	if removed != 1 {
		t.Fatalf("expected exactly 1 clean dir pruned, got %d", removed)
	}
	if _, err := os.Stat(filepath.Dir(cleanSess.LocalPath)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected clean session dir to be pruned, got err=%v", err)
	}
	if _, err := os.Stat(postEditSess.LocalPath); err != nil {
		t.Fatalf("post-stop edit should be preserved, got err=%v", err)
	}
	if _, err := os.Stat(dirtySess.LocalPath); err != nil {
		t.Fatalf("unsynced dirty session should be preserved, got err=%v", err)
	}
}

func TestPruneStaleCacheRespectsJournalsMaxAgeAndByteCap(t *testing.T) {
	tmp := t.TempDir()
	cacheRoot := filepath.Join(tmp, "cache")
	if err := os.MkdirAll(cacheRoot, 0o700); err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	makeDir := func(name, fileName string, data []byte, age time.Duration) string {
		dir := filepath.Join(cacheRoot, name)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, fileName)
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
		ts := now.Add(-age)
		if err := os.Chtimes(p, ts, ts); err != nil {
			t.Fatal(err)
		}
		return dir
	}

	// 1. Expired (> 24h) legacy dir without clean marker -> pruned by maxAge.
	expiredDir := makeDir("expired01", "old.log", bytes.Repeat([]byte("a"), 100), 30*time.Hour)

	// 2. Expired dir WITH edit-journal.json -> MUST NEVER be pruned.
	journalDir := makeDir("journal01", "crashed.txt", bytes.Repeat([]byte("j"), 200), 48*time.Hour)
	if err := writeEditJournal(journalDir, editJournal{
		EndpointID: "sftp:r1",
		RemotePath: "/remote/crashed.txt",
		LocalPath:  filepath.Join(journalDir, "crashed.txt"),
	}); err != nil {
		t.Fatal(err)
	}

	// 3. Three non-expired dirs totaling 380 bytes with cap 150 bytes:
	//    - lruOld (40m ago, 100B) -> evicted by LRU
	//    - lruMid (25m ago, 100B) -> evicted by LRU
	//    - recent (2m ago, 180B)  -> still over cap, but within cacheRecentGrace, kept
	lruOldDir := makeDir("lruold001", "a.out", bytes.Repeat([]byte("b"), 100), 40*time.Minute)
	lruMidDir := makeDir("lrumid002", "b.out", bytes.Repeat([]byte("c"), 100), 25*time.Minute)
	recentDir := makeDir("recent003", "c.out", bytes.Repeat([]byte("d"), 180), 2*time.Minute)

	// 4. Clean dir with an editor swap file alongside it -> NOT pruned immediately.
	swapDir := makeDir("swap00004", "note.txt", []byte("hello"), 5*time.Minute)
	if st, err := os.Stat(filepath.Join(swapDir, "note.txt")); err == nil {
		_ = writeCleanMarker(swapDir, editCleanMarker{
			File:        "note.txt",
			Size:        st.Size(),
			ModTimeNano: st.ModTime().UnixNano(),
		})
	}
	if err := os.WriteFile(filepath.Join(swapDir, ".note.txt.swp"), []byte("swap"), 0o600); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(cacheRoot, nil, nil)
	removed := mgr.PruneStaleCache(24*time.Hour, 150)
	if removed != 3 {
		t.Fatalf("expected 3 pruned dirs (expired + 2 LRU), got %d", removed)
	}

	for _, gone := range []string{expiredDir, lruOldDir, lruMidDir} {
		if _, err := os.Stat(gone); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected %s to be pruned, got err=%v", gone, err)
		}
	}
	for _, kept := range []string{journalDir, recentDir, swapDir} {
		if _, err := os.Stat(kept); err != nil {
			t.Fatalf("expected %s to be kept, got err=%v", kept, err)
		}
	}
}

func TestResolveAndMigrateEditCacheMovesLegacyCache(t *testing.T) {
	baseCache := t.TempDir()
	legacyEdit := filepath.Join(baseCache, "tuu-sftp", "edit", "sess01")
	if err := os.MkdirAll(legacyEdit, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacyEdit, "note.txt"), []byte("cached"), 0o600); err != nil {
		t.Fatal(err)
	}

	gotRoot := resolveAndMigrateEditCache(baseCache)
	wantRoot := filepath.Join(baseCache, "suox", "edit")
	if gotRoot != wantRoot {
		t.Fatalf("cache root = %q, want %q", gotRoot, wantRoot)
	}
	if data, err := os.ReadFile(filepath.Join(wantRoot, "sess01", "note.txt")); err != nil || string(data) != "cached" {
		t.Fatalf("migrated edit cache missing: data=%q err=%v", string(data), err)
	}
}
