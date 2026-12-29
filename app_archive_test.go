package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"os"
	"path/filepath"
	sshpool "suox/internal/core/ssh"
	"testing"
)

func writeMaliciousZip(t *testing.T, p string) {
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for _, name := range []string{"../escape.txt", "/abs.txt"} {
		w, e := zw.Create(name)
		if e != nil {
			t.Fatal(e)
		}
		_, _ = w.Write([]byte("bad"))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
}

func writeMaliciousTar(t *testing.T, p string, gz bool) {
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	var out = f
	var gw *gzip.Writer
	if gz {
		gw = gzip.NewWriter(f)
		out = nil
	}
	var w *tar.Writer
	if gz {
		w = tar.NewWriter(gw)
	} else {
		w = tar.NewWriter(f)
	}
	entries := []struct {
		name string
		typ  byte
		link string
	}{{"../escape.txt", tar.TypeReg, ""}, {"/abs.txt", tar.TypeReg, ""}, {"link", tar.TypeSymlink, "../escape.txt"}, {"hard", tar.TypeLink, "escape.txt"}}
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Mode: 0o644, Typeflag: e.typ, Linkname: e.link, Size: 3}
		if err := w.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if e.typ == tar.TypeReg {
			_, _ = w.Write([]byte("bad"))
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if gw != nil {
		if err := gw.Close(); err != nil {
			t.Fatal(err)
		}
	}
	_ = out
	_ = f.Close()
}

func TestLocalArchiveExtractionRejectsUnsafeMembers(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(filepath.Dir(dir), "escape.txt")
	_ = os.WriteFile(outside, []byte("safe"), 0o600)
	t.Cleanup(func() { _ = os.Remove(outside) })
	cases := []struct {
		name, format string
		make         func(string)
	}{{"bad.zip", "zip", func(p string) { writeMaliciousZip(t, p) }}, {"bad.tar", "tar", func(p string) { writeMaliciousTar(t, p, false) }}, {"bad.tar.gz", "tar.gz", func(p string) { writeMaliciousTar(t, p, true) }}}
	for _, tc := range cases {
		t.Run(tc.format, func(t *testing.T) {
			p := filepath.Join(dir, tc.name)
			tc.make(p)
			if err := localExtractArchive(context.Background(), dir, tc.format, tc.name, "", ""); err == nil {
				t.Fatal("unsafe archive accepted")
			}
			got, _ := os.ReadFile(outside)
			if string(got) != "safe" {
				t.Fatalf("outside file changed: %q", got)
			}
		})
	}
}

func TestSafeExternalExtractModePolicy(t *testing.T) {
	if bytes.Contains([]byte(sshpool.ExtractShellCommand()), []byte("/home/")) {
		t.Fatal("hardcoded home path")
	}
	if _, err := os.Stat(t.TempDir()); err != nil {
		t.Fatal(err)
	}
}
