package sshpool

import (
	"archive/tar"
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBundleDownloadCommandUnderShBashAndFish(t *testing.T) {
	if _, err := exec.LookPath("tar"); err != nil {
		t.Skip("tar not available")
	}
	if _, err := exec.LookPath("sha256sum"); err != nil {
		t.Skip("sha256sum not available")
	}

	dir := t.TempDir()
	files := map[string][]byte{
		filepath.Join(dir, "Q000000001.dat"):       bytes.Repeat([]byte("A"), 34*1024),
		filepath.Join(dir, "file with spaces.dat"): []byte("space payload"),
		filepath.Join(dir, "quote'dollar$.txt"):    []byte("quote payload"),
		filepath.Join(dir, "中文文件名.log"):            []byte("unicode payload"),
		filepath.Join(dir, "empty.dat"):            {},
	}
	var pathList strings.Builder
	wantHash := make(map[string]string, len(files))
	for p, data := range files {
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(data)
		wantHash[p] = hex.EncodeToString(sum[:])
		pathList.WriteString(p)
		pathList.WriteByte('\n')
	}

	script, err := BundleDownloadCommand("sha256sum")
	if err != nil {
		t.Fatal(err)
	}

	for _, shName := range []string{"sh", "bash", "fish"} {
		shBin, err := exec.LookPath(shName)
		if err != nil {
			continue
		}
		t.Run(shName, func(t *testing.T) {
			cmd := exec.Command(shBin, "-c", script)
			cmd.Stdin = strings.NewReader(pathList.String())
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("%s bundle download failed: %v", shName, err)
			}

			br := bufio.NewReader(bytes.NewReader(out))
			tr := tar.NewReader(br)
			gotData := make(map[string][]byte)
			for {
				hdr, err := tr.Next()
				if err == io.EOF {
					break
				}
				if err != nil {
					t.Fatalf("tar next: %v", err)
				}
				body, err := io.ReadAll(tr)
				if err != nil {
					t.Fatalf("tar read: %v", err)
				}
				clean := "/" + strings.TrimPrefix(path.Clean(hdr.Name), "/")
				gotData[clean] = body
			}
			if len(gotData) != len(files) {
				t.Fatalf("got %d files in tar, want %d", len(gotData), len(files))
			}
			for p, want := range files {
				if !bytes.Equal(gotData[p], want) {
					t.Fatalf("tar data mismatch for %s", p)
				}
			}

			gotHashes := make(map[string]string)
			inHashes := false
			sawEnd := false
			for {
				line, err := br.ReadString('\n')
				cleaned := strings.Trim(line, "\x00\r\n")
				if !inHashes {
					if cleaned == BundleDownloadHashBegin || strings.HasSuffix(cleaned, BundleDownloadHashBegin) {
						inHashes = true
					}
				} else if cleaned == BundleDownloadHashEnd {
					sawEnd = true
					break
				} else if d, fp, ok := parseBatchHashLine(cleaned); ok {
					gotHashes[path.Clean(fp)] = d
				}
				if err != nil {
					break
				}
			}
			if !sawEnd {
				t.Fatalf("missing %s marker", BundleDownloadHashEnd)
			}
			for p, want := range wantHash {
				if gotHashes[p] != want {
					t.Fatalf("hash mismatch for %s: got=%q want=%q", p, gotHashes[p], want)
				}
			}
		})
	}
}

func TestBundleUploadCommandVerifiesHashesPoliciesAndCleansStage(t *testing.T) {
	if _, err := exec.LookPath("tar"); err != nil {
		t.Skip("tar not available")
	}
	if _, err := exec.LookPath("sha256sum"); err != nil {
		t.Skip("sha256sum not available")
	}

	script, err := BundleUploadCommand("sha256sum")
	if err != nil {
		t.Fatal(err)
	}

	for _, shName := range []string{"sh", "bash", "fish"} {
		shBin, err := exec.LookPath(shName)
		if err != nil {
			continue
		}
		t.Run(shName, func(t *testing.T) {
			dstDir := t.TempDir()
			// Pre-create an existing file for skip test and a directory collision test.
			if err := os.WriteFile(filepath.Join(dstDir, "existing.dat"), []byte("keep-me"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(filepath.Join(dstDir, "collide-dir"), 0o755); err != nil {
				t.Fatal(err)
			}

			type entry struct {
				name     string
				data     []byte
				badHash  bool
				wantCode string
			}
			cases := []entry{
				{name: "ok 1.dat", data: []byte("hello upload"), wantCode: "OK"},
				{name: "quote'$中文.dat", data: bytes.Repeat([]byte("z"), 8192), wantCode: "OK"},
				{name: "zero.dat", data: []byte{}, wantCode: "OK"},
				{name: "existing.dat", data: []byte("new-data"), wantCode: "SKIP"},
				{name: "tampered.dat", data: []byte("real-bytes"), badHash: true, wantCode: "FAIL"},
				{name: "collide-dir", data: []byte("file-vs-dir"), wantCode: "FAIL"},
			}

			var stdinBuf bytes.Buffer
			stdinBuf.WriteString(dstDir + "\n")
			stdinBuf.WriteString("testbid01\n")
			stdinBuf.WriteString("skip\n")

			tw := tar.NewWriter(&stdinBuf)
			var manifest bytes.Buffer
			for i, c := range cases {
				sum := sha256.Sum256(c.data)
				digest := hex.EncodeToString(sum[:])
				if c.badHash {
					digest = strings.Repeat("0", 64)
				}
				if err := tw.WriteHeader(&tar.Header{
					Name: fmt.Sprintf("%d", i),
					Mode: 0o644,
					Size: int64(len(c.data)),
				}); err != nil {
					t.Fatal(err)
				}
				if len(c.data) > 0 {
					if _, err := tw.Write(c.data); err != nil {
						t.Fatal(err)
					}
				}
				fmt.Fprintf(&manifest, "%d %s\n%s\n", i, digest, c.name)
			}
			if err := tw.WriteHeader(&tar.Header{
				Name: "manifest",
				Mode: 0o600,
				Size: int64(manifest.Len()),
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := tw.Write(manifest.Bytes()); err != nil {
				t.Fatal(err)
			}
			if err := tw.Close(); err != nil {
				t.Fatal(err)
			}

			cmd := exec.Command(shBin, "-c", script)
			cmd.Stdin = &stdinBuf
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("%s bundle upload failed: %v, out=%q", shName, err, string(out))
			}

			results := make(map[int]string)
			for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
				fields := strings.Fields(line)
				if len(fields) == 2 {
					var idx int
					if _, err := fmt.Sscanf(fields[1], "%d", &idx); err == nil {
						results[idx] = fields[0]
					}
				}
			}
			for i, c := range cases {
				if results[i] != c.wantCode {
					t.Fatalf("entry %d (%s): got %q, want %q (full out=%q)", i, c.name, results[i], c.wantCode, string(out))
				}
			}

			// Verify contents, server-clock mtime (even when tar header ModTime is zero),
			// and untouched skipped/failed targets.
			for _, c := range cases {
				if c.wantCode == "OK" {
					dstPath := filepath.Join(dstDir, c.name)
					got, err := os.ReadFile(dstPath)
					if err != nil || !bytes.Equal(got, c.data) {
						t.Fatalf("uploaded %s mismatch: err=%v", c.name, err)
					}
					if st, err := os.Stat(dstPath); err != nil {
						t.Fatal(err)
					} else if age := time.Since(st.ModTime()); age > time.Hour || age < -time.Hour {
						t.Fatalf("uploaded %s has unexpected mtime %v despite tar -xmf", c.name, st.ModTime())
					}
				}
			}
			if got, _ := os.ReadFile(filepath.Join(dstDir, "existing.dat")); string(got) != "keep-me" {
				t.Fatalf("existing.dat was overwritten under skip policy: %q", string(got))
			}
			if _, err := os.Stat(filepath.Join(dstDir, "tampered.dat")); !os.IsNotExist(err) {
				t.Fatalf("tampered.dat should not be published, err=%v", err)
			}
			// Verify staging directory was completely cleaned up.
			entries, err := os.ReadDir(dstDir)
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range entries {
				if strings.HasPrefix(e.Name(), ".tuu-bundle.") {
					t.Fatalf("leftover bundle staging dir: %s", e.Name())
				}
			}
		})
	}
}
