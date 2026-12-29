package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestReadFileDocumentChangeDetectionAndEqualLengthEdit(t *testing.T) {
	dir := t.TempDir()
	docPath := filepath.Join(dir, "report.md")
	initial := "# Report\n\nLoss: 0.1482\n"
	if err := os.WriteFile(docPath, []byte(initial), 0o644); err != nil {
		t.Fatalf("write initial doc: %v", err)
	}
	fixedTime := time.Unix(1760000000, 0)
	if err := os.Chtimes(docPath, fixedTime, fixedTime); err != nil {
		t.Fatalf("chtimes: %v", err)
	}

	app := NewApp()
	app.ctx = context.Background()

	// 1. Initial load returns full content + revision.
	snap1, err := app.ReadFileDocument("local", docPath, "", 0, "stat")
	if err != nil {
		t.Fatalf("initial ReadFileDocument: %v", err)
	}
	if snap1.Unchanged || snap1.Binary || snap1.Truncated {
		t.Fatalf("unexpected flags on initial read: %+v", snap1)
	}
	if snap1.Content != initial {
		t.Fatalf("content mismatch: got %q want %q", snap1.Content, initial)
	}
	if snap1.Revision == "" {
		t.Fatal("expected non-empty revision")
	}

	// 2. Stat-only poll with identical size & mtime returns Unchanged=true with empty content.
	snap2, err := app.ReadFileDocument("local", docPath, snap1.Revision, 0, "stat")
	if err != nil {
		t.Fatalf("stat poll: %v", err)
	}
	if !snap2.Unchanged || snap2.Content != "" || snap2.VerifyMode != "stat" {
		t.Fatalf("expected unchanged stat fast-path, got %+v", snap2)
	}

	// 3. Equal-length middle edit preserving the exact 1-second mtime (simulating SFTP 1s granularity).
	edited := "# Report\n\nLoss: 0.1319\n"
	if len(edited) != len(initial) {
		t.Fatalf("test setup error: lengths differ")
	}
	if err := os.WriteFile(docPath, []byte(edited), 0o644); err != nil {
		t.Fatalf("write edited doc: %v", err)
	}
	if err := os.Chtimes(docPath, fixedTime, fixedTime); err != nil {
		t.Fatalf("restore same mtime: %v", err)
	}

	// Periodic verification catches equal-length same-mtime change via hash!
	snap3, err := app.ReadFileDocument("local", docPath, snap1.Revision, 0, "periodic")
	if err != nil {
		t.Fatalf("periodic poll after equal-length edit: %v", err)
	}
	if snap3.Unchanged {
		t.Fatalf("expected periodic verification to detect equal-length same-mtime edit")
	}
	if snap3.Content != edited {
		t.Fatalf("edited content mismatch: got %q want %q", snap3.Content, edited)
	}
	if snap3.Revision == snap1.Revision {
		t.Fatalf("expected revision to change after edit")
	}

	// 4. Touching mtime without modifying content keeps Unchanged=true after hash check.
	later := fixedTime.Add(5 * time.Second)
	if err := os.Chtimes(docPath, later, later); err != nil {
		t.Fatalf("touch mtime: %v", err)
	}
	snap4, err := app.ReadFileDocument("local", docPath, snap3.Revision, 0, "stat")
	if err != nil {
		t.Fatalf("poll after mtime-only touch: %v", err)
	}
	if !snap4.Unchanged {
		t.Fatalf("expected mtime-only touch with identical bytes to return Unchanged=true")
	}
}

func TestReadFileDocumentBinaryAndTruncation(t *testing.T) {
	dir := t.TempDir()
	binPath := filepath.Join(dir, "blob.bin")
	if err := os.WriteFile(binPath, []byte{0x89, 0x50, 0x4e, 0x47, 0x00, 0x01}, 0o644); err != nil {
		t.Fatalf("write bin: %v", err)
	}
	app := NewApp()
	app.ctx = context.Background()

	binSnap, err := app.ReadFileDocument("local", binPath, "", 0, "stat")
	if err != nil {
		t.Fatalf("read bin: %v", err)
	}
	if !binSnap.Binary || binSnap.Content != "" {
		t.Fatalf("expected binary detection, got %+v", binSnap)
	}

	longPath := filepath.Join(dir, "long.md")
	if err := os.WriteFile(longPath, []byte("hello world 1234567890"), 0o644); err != nil {
		t.Fatalf("write long: %v", err)
	}
	truncSnap, err := app.ReadFileDocument("local", longPath, "", 10, "stat")
	if err != nil {
		t.Fatalf("read truncated: %v", err)
	}
	if !truncSnap.Truncated || len(truncSnap.Content) != 10 {
		t.Fatalf("expected truncated 10-byte read, got %+v", truncSnap)
	}
}

func TestReadFileAssetValidation(t *testing.T) {
	dir := t.TempDir()
	docPath := filepath.Join(dir, "notes.md")
	imgDir := filepath.Join(dir, "plots")
	if err := os.MkdirAll(imgDir, 0o755); err != nil {
		t.Fatalf("mkdir plots: %v", err)
	}
	// Minimal valid 1x1 PNG header + bytes.
	pngBytes := []byte{
		0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a,
		0x00, 0x00, 0x00, 0x0d, 0x49, 0x48, 0x44, 0x52,
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		0x08, 0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4,
		0x89,
	}
	if err := os.WriteFile(filepath.Join(imgDir, "loss.png"), pngBytes, 0o644); err != nil {
		t.Fatalf("write png: %v", err)
	}
	// Disguised text file with .png extension must be rejected by MIME sniffing.
	if err := os.WriteFile(filepath.Join(imgDir, "fake.png"), []byte("SECRET_PRIVATE_KEY"), 0o644); err != nil {
		t.Fatalf("write fake png: %v", err)
	}

	app := NewApp()
	app.ctx = context.Background()

	res, err := app.ReadFileAsset("local", docPath, "./plots/loss.png?v=1")
	if err != nil {
		t.Fatalf("expected valid png asset: %v", err)
	}
	if res.MimeType != "image/png" || res.Size != int64(len(pngBytes)) || res.DataBase64 == "" {
		t.Fatalf("unexpected asset result: %+v", res)
	}

	if _, err := app.ReadFileAsset("local", docPath, "./plots/fake.png"); err == nil {
		t.Fatal("expected disguised non-image file to be rejected")
	}
	if _, err := app.ReadFileAsset("local", docPath, "/etc/passwd"); err == nil {
		t.Fatal("expected absolute path to be rejected")
	}
	if _, err := app.ReadFileAsset("local", docPath, "https://example.com/a.png"); err == nil {
		t.Fatal("expected external URL to be rejected")
	}
	if _, err := app.ReadFileAsset("local", docPath, "./script.svg"); err == nil {
		t.Fatal("expected svg asset to be rejected")
	}

	// P1 #13: Relative traversal and symlink escapes outside document directory must be rejected.
	outsidePNG := filepath.Join(filepath.Dir(dir), "outside_secret.png")
	if err := os.WriteFile(outsidePNG, pngBytes, 0o600); err != nil {
		t.Fatalf("write outside png: %v", err)
	}
	t.Cleanup(func() { _ = os.Remove(outsidePNG) })
	if res, err := app.ReadFileAsset("local", docPath, "../outside_secret.png"); err == nil || res.DataBase64 != "" {
		t.Fatalf("expected parent traversal asset to be rejected with zero bytes, got %+v err=%v", res, err)
	}
	if res, err := app.ReadFileAsset("local", docPath, "plots/../../outside_secret.png"); err == nil || res.DataBase64 != "" {
		t.Fatalf("expected nested traversal asset to be rejected with zero bytes, got %+v err=%v", res, err)
	}
	symlinkPNG := filepath.Join(imgDir, "escape.png")
	if err := os.Symlink(outsidePNG, symlinkPNG); err != nil {
		t.Fatalf("create symlink png: %v", err)
	}
	if res, err := app.ReadFileAsset("local", docPath, "./plots/escape.png"); err == nil || res.DataBase64 != "" {
		t.Fatalf("expected symlink escape asset to be rejected with zero bytes, got %+v err=%v", res, err)
	}
}
