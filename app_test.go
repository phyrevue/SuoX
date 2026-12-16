package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newTestApp() *App {
	a := NewApp()
	a.ctx = context.Background()
	return a
}

func TestMakeDirAndRenameRejectNonComponentNames(t *testing.T) {
	a := newTestApp()
	dir := t.TempDir()
	for _, name := range []string{"", ".", "..", "../evil", "a/b", "..\\evil", "x\x00y"} {
		if err := a.MakeDir("local", dir, name); err == nil {
			t.Fatalf("MakeDir(%q) must be rejected", name)
		}
		if err := a.RenamePath("local", filepath.Join(dir, "victim"), name); err == nil {
			t.Fatalf("RenamePath(%q) must be rejected", name)
		}
	}
	entries, err := os.ReadDir(filepath.Dir(dir))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), "evil") {
			t.Fatalf("escaped entry created outside target dir: %s", e.Name())
		}
	}
}

func TestRenameStaysInSameDirectory(t *testing.T) {
	a := newTestApp()
	dir := t.TempDir()
	src := filepath.Join(dir, "old.txt")
	if err := os.WriteFile(src, []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := a.RenamePath("local", src, "new.txt"); err != nil {
		t.Fatalf("same-dir rename: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "new.txt")); err != nil {
		t.Fatalf("renamed file missing: %v", err)
	}
}

func TestCreateFileValidatesAndDoesNotOverwrite(t *testing.T) {
	a := newTestApp()
	dir := t.TempDir()
	for _, name := range []string{"", ".", "..", "../evil", "a/b", "..\\evil", "x\x00y"} {
		if err := a.CreateFile("local", dir, name); err == nil {
			t.Fatalf("CreateFile(%q) must be rejected", name)
		}
	}
	if err := a.CreateFile("local", dir, "hello.txt"); err != nil {
		t.Fatalf("CreateFile new file failed: %v", err)
	}
	info, err := os.Stat(filepath.Join(dir, "hello.txt"))
	if err != nil || info.IsDir() || info.Size() != 0 {
		t.Fatalf("expected empty regular file, got info=%v err=%v", info, err)
	}
	if err := a.CreateFile("local", dir, "hello.txt"); err == nil {
		t.Fatal("CreateFile must fail when target already exists")
	}
}

func TestTaskMethodsReturnErrorBeforeInitialization(t *testing.T) {
	a := newTestApp()
	if err := a.PauseTask("x"); err == nil {
		t.Fatal("PauseTask must error before startup")
	}
	if err := a.ResumeTask("x"); err == nil {
		t.Fatal("ResumeTask must error before startup")
	}
	if err := a.CancelTask("x"); err == nil {
		t.Fatal("CancelTask must error before startup")
	}
	if err := a.DeleteTask("x"); err == nil {
		t.Fatal("DeleteTask must error before startup")
	}
	if _, err := a.ListDir("sftp:site", "/"); err == nil {
		t.Fatal("ListDir must error before startup")
	}
}

func TestReadFileTailIncrementalAppendTruncateAndBinary(t *testing.T) {
	a := newTestApp()
	dir := t.TempDir()
	logPath := filepath.Join(dir, "vasp.out")

	initial := "line 1\nline 2\n"
	if err := os.WriteFile(logPath, []byte(initial), 0o644); err != nil {
		t.Fatal(err)
	}

	// Initial read
	chunk, err := a.ReadFileTail("local", logPath, -1, 1024)
	if err != nil {
		t.Fatalf("initial ReadFileTail: %v", err)
	}
	if chunk.Content != initial || !chunk.Reset || chunk.Truncated || chunk.Offset != int64(len(initial)) {
		t.Fatalf("unexpected initial chunk: %+v", chunk)
	}

	// Unchanged poll returns empty delta without reset
	same, err := a.ReadFileTail("local", logPath, chunk.Offset, 1024)
	if err != nil {
		t.Fatalf("unchanged ReadFileTail: %v", err)
	}
	if same.Content != "" || same.Reset || same.Offset != chunk.Offset {
		t.Fatalf("expected empty unchanged chunk, got %+v", same)
	}

	// Appended lines return only delta
	delta := "DAV: 18 -0.1322E+03\n"
	f, err := os.OpenFile(logPath, os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(delta); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	_ = f.Close()

	inc, err := a.ReadFileTail("local", logPath, chunk.Offset, 1024)
	if err != nil {
		t.Fatalf("incremental ReadFileTail: %v", err)
	}
	if inc.Content != delta || inc.Reset || inc.Offset != int64(len(initial)+len(delta)) {
		t.Fatalf("unexpected incremental chunk: %+v", inc)
	}

	// Restarted/shrunk file resets cleanly
	restarted := "new run\n"
	if err := os.WriteFile(logPath, []byte(restarted), 0o644); err != nil {
		t.Fatal(err)
	}
	rst, err := a.ReadFileTail("local", logPath, inc.Offset, 1024)
	if err != nil {
		t.Fatalf("reset ReadFileTail: %v", err)
	}
	if rst.Content != restarted || !rst.Reset || rst.Offset != int64(len(restarted)) {
		t.Fatalf("unexpected reset chunk: %+v", rst)
	}

	// Large file initial load returns trailing window and marks Truncated
	large := strings.Repeat("0123456789abcdef\n", 200) // 3400 bytes
	if err := os.WriteFile(logPath, []byte(large), 0o644); err != nil {
		t.Fatal(err)
	}
	tail, err := a.ReadFileTail("local", logPath, -1, 256)
	if err != nil {
		t.Fatalf("tail window ReadFileTail: %v", err)
	}
	if !tail.Truncated || !tail.Reset || tail.Size != int64(len(large)) || tail.Offset != int64(len(large)) || len(tail.Content) == 0 {
		t.Fatalf("unexpected tail window chunk: %+v", tail)
	}

	// Binary file sets Binary=true and returns empty content
	binPath := filepath.Join(dir, "WAVECAR")
	if err := os.WriteFile(binPath, []byte{0x00, 0x01, 0x02, 0x03}, 0o644); err != nil {
		t.Fatal(err)
	}
	binChunk, err := a.ReadFileTail("local", binPath, -1, 1024)
	if err != nil {
		t.Fatalf("binary ReadFileTail: %v", err)
	}
	if !binChunk.Binary || binChunk.Content != "" {
		t.Fatalf("expected binary flag, got %+v", binChunk)
	}
}

func TestReadFileTailCRAlignmentAndBoundarySplit(t *testing.T) {
	a := newTestApp()
	dir := t.TempDir()

	// Large CR-only (tqdm-style) file aligns truncated tail window cleanly after a CR.
	crPath := filepath.Join(dir, "tqdm.log")
	var b strings.Builder
	for i := 0; i < 40; i++ {
		b.WriteString("0%|          | 0/151 [00:00<?, ?it/s]\r")
	}
	if err := os.WriteFile(crPath, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	tail, err := a.ReadFileTail("local", crPath, -1, 256)
	if err != nil {
		t.Fatalf("CR tail ReadFileTail: %v", err)
	}
	if !tail.Truncated || !strings.HasPrefix(tail.Content, "0%|") {
		t.Fatalf("expected CR-aligned tail starting with full progress record, got truncated=%v content=%q", tail.Truncated, tail.Content)
	}

	// Capped incremental read that would end right on '\r' before '\n' steps back by 1 byte.
	crlfPath := filepath.Join(dir, "win.log")
	if err := os.WriteFile(crlfPath, []byte("abcd\r\nefgh\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	part1, err := a.ReadFileTail("local", crlfPath, 0, 5)
	if err != nil {
		t.Fatalf("CRLF part1 ReadFileTail: %v", err)
	}
	if part1.Content != "abcd" || part1.Offset != 4 {
		t.Fatalf("expected step-back before CRLF, got %+v", part1)
	}
	part2, err := a.ReadFileTail("local", crlfPath, part1.Offset, 64)
	if err != nil {
		t.Fatalf("CRLF part2 ReadFileTail: %v", err)
	}
	if part2.Content != "\r\nefgh\r\n" || part2.Offset != 12 {
		t.Fatalf("unexpected CRLF part2: %+v", part2)
	}
}

func TestResolveAndMigrateAppStorageFromLegacyDir(t *testing.T) {
	cfgDir := t.TempDir()
	legacyDir := filepath.Join(cfgDir, "tuu-sftp")
	if err := os.MkdirAll(legacyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"tuu-sftp.db":     "sqlite-main",
		"tuu-sftp.db-wal": "sqlite-wal",
		"tuu-sftp.db-shm": "sqlite-shm",
		"vault.enc":       "encrypted-vault",
	} {
		if err := os.WriteFile(filepath.Join(legacyDir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	appDir, dbPath := resolveAndMigrateAppStorage(cfgDir)
	wantDir := filepath.Join(cfgDir, "suox")
	wantDB := filepath.Join(wantDir, "suox.db")
	if appDir != wantDir || dbPath != wantDB {
		t.Fatalf("resolved = (%q, %q), want (%q, %q)", appDir, dbPath, wantDir, wantDB)
	}
	if _, err := os.Stat(legacyDir); !os.IsNotExist(err) {
		t.Fatalf("legacy dir should be migrated away, stat err=%v", err)
	}
	for name, want := range map[string]string{
		"suox.db":     "sqlite-main",
		"suox.db-wal": "sqlite-wal",
		"suox.db-shm": "sqlite-shm",
		"vault.enc":   "encrypted-vault",
	} {
		got, err := os.ReadFile(filepath.Join(wantDir, name))
		if err != nil || string(got) != want {
			t.Fatalf("migrated %s = %q (err %v), want %q", name, string(got), err, want)
		}
	}

	// Second call is idempotent.
	appDir2, dbPath2 := resolveAndMigrateAppStorage(cfgDir)
	if appDir2 != wantDir || dbPath2 != wantDB {
		t.Fatalf("second resolve = (%q, %q), want (%q, %q)", appDir2, dbPath2, wantDir, wantDB)
	}
}

func TestLocalCompressAndExtractArchive(t *testing.T) {
	a := newTestApp()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "proj", "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "proj", "main.txt"), []byte("hello archive"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "notes with space.md"), []byte("markdown body"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Reject traversal/invalid archive and item names.
	if _, err := a.CompressEntries("local", dir, []string{"../escape"}, "bad.zip", "zip"); err == nil {
		t.Fatal("expected path traversal item name to be rejected")
	}
	if _, err := a.CompressEntries("local", dir, []string{"proj"}, "../escape.zip", "zip"); err == nil {
		t.Fatal("expected path traversal archive name to be rejected")
	}

	for _, tc := range []struct {
		format      string
		archiveName string
	}{
		{format: "zip", archiveName: "bundle-zip"},
		{format: "tar.gz", archiveName: "bundle-targz.tar.gz"},
		{format: "tar", archiveName: "bundle-tar"},
	} {
		t.Run(tc.format, func(t *testing.T) {
			created, err := a.CompressEntries("local", dir, []string{"proj", "notes with space.md"}, tc.archiveName, tc.format)
			if err != nil {
				t.Fatalf("CompressEntries(%s) failed: %v", tc.format, err)
			}
			if _, err := os.Stat(created); err != nil {
				t.Fatalf("created archive missing: %v", err)
			}
			// Duplicate target refuses overwrite.
			if _, err := a.CompressEntries("local", dir, []string{"proj"}, filepath.Base(created), tc.format); err == nil {
				t.Fatalf("expected duplicate archive %s to be rejected", created)
			}

			// Extract into subdir.
			dstDir, err := a.ExtractArchive("local", created, true)
			if err != nil {
				t.Fatalf("ExtractArchive(%s, intoSubdir=true) failed: %v", tc.format, err)
			}
			gotMain, err := os.ReadFile(filepath.Join(dstDir, "proj", "main.txt"))
			if err != nil || string(gotMain) != "hello archive" {
				t.Fatalf("extracted proj/main.txt = %q (err=%v)", string(gotMain), err)
			}
			gotNote, err := os.ReadFile(filepath.Join(dstDir, "notes with space.md"))
			if err != nil || string(gotNote) != "markdown body" {
				t.Fatalf("extracted notes = %q (err=%v)", string(gotNote), err)
			}
		})
	}

	// Single-file .gz extract preserves source .gz file.
	var gzBuf bytes.Buffer
	gw := gzip.NewWriter(&gzBuf)
	_, _ = gw.Write([]byte("gzip-only-payload"))
	_ = gw.Close()
	gzPath := filepath.Join(dir, "trace.log.gz")
	if err := os.WriteFile(gzPath, gzBuf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := a.ExtractArchive("local", gzPath, false); err != nil {
		t.Fatalf("ExtractArchive(.gz) failed: %v", err)
	}
	gotGZ, err := os.ReadFile(filepath.Join(dir, "trace.log"))
	if err != nil || string(gotGZ) != "gzip-only-payload" {
		t.Fatalf("extracted trace.log = %q (err=%v)", string(gotGZ), err)
	}
	if _, err := os.Stat(gzPath); err != nil {
		t.Fatalf("original trace.log.gz must remain intact: %v", err)
	}
}
