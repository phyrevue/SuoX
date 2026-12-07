package main

import (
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