//go:build linux && (amd64 || arm64)

package update

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestInstallRelease(t *testing.T) {
	const version = "v0.2.0"
	name := archiveName(version)
	entry := strings.TrimSuffix(name, ".tar.gz") + "/suox"
	binaryPath, err := exec.LookPath("true")
	if err != nil {
		t.Skip("no Linux ELF fixture available")
	}
	binary, err := os.ReadFile(binaryPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		tag      string
		fileType byte
		corrupt  bool
		changed  bool
		wantErr  string
	}{
		{name: "verified replacement", tag: version, fileType: tar.TypeReg},
		{name: "digest mismatch", tag: version, fileType: tar.TypeReg, corrupt: true, wantErr: "SHA-256 verification failed"},
		{name: "symlink instead of executable", tag: version, fileType: tar.TypeSymlink, wantErr: "invalid or duplicate executable"},
		{name: "changed release", tag: "v0.1.1", fileType: tar.TypeReg, wantErr: "available release has changed"},
		{name: "changed executable", tag: version, fileType: tar.TypeReg, changed: true, wantErr: "executable changed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "suox")
			old := []byte("original executable")
			if err := os.WriteFile(path, old, 0o700); err != nil {
				t.Fatal(err)
			}
			original, err := os.Lstat(path)
			if err != nil {
				t.Fatal(err)
			}
			if tc.changed {
				if err := os.Rename(path, path+".old"); err != nil {
					t.Fatal(err)
				}
				old = []byte("executable installed by another instance")
				if err := os.WriteFile(path, old, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			var archive bytes.Buffer
			compressed := gzip.NewWriter(&archive)
			files := tar.NewWriter(compressed)
			header := &tar.Header{Name: entry, Typeflag: tc.fileType}
			if tc.fileType == tar.TypeReg {
				header.Size = int64(len(binary))
			} else {
				header.Linkname = "/usr/bin/true"
			}
			if err := files.WriteHeader(header); err != nil {
				t.Fatal(err)
			}
			if tc.fileType == tar.TypeReg {
				if _, err := files.Write(binary); err != nil {
					t.Fatal(err)
				}
			}
			if err := files.Close(); err != nil {
				t.Fatal(err)
			}
			if err := compressed.Close(); err != nil {
				t.Fatal(err)
			}
			archiveDigest := sha256.Sum256(archive.Bytes())
			checksums := fmt.Sprintf("%x  source.zip\n%x  %s\n", sha256.Sum256(nil), archiveDigest, name)
			baseURL := releaseDownload + version + "/"
			metadata, err := json.Marshal(release{Tag: version, Assets: []asset{
				{Name: name, URL: baseURL + name, Size: int64(archive.Len()), Digest: fmt.Sprintf("sha256:%x", archiveDigest), State: "uploaded"},
				{Name: checksumName, URL: baseURL + checksumName, Size: int64(len(checksums)), Digest: fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(checksums))), State: "uploaded"},
			}})
			if err != nil {
				t.Fatal(err)
			}
			if tc.corrupt {
				archive.Bytes()[0] ^= 0xff
			}
			service := New("0.1.0")
			service.target = func() (installTarget, error) { return installTarget{path: path, file: original}, nil }
			service.client.Transport = releaseTransport(func(req *http.Request) (*http.Response, error) {
				switch req.URL.String() {
				case releaseAPI:
					return response(bytes.NewReader(metadata)), nil
				case baseURL + checksumName:
					return response(strings.NewReader(checksums)), nil
				case baseURL + name:
					return response(bytes.NewReader(archive.Bytes())), nil
				}
				return nil, fmt.Errorf("unexpected request for %s", req.URL)
			})
			info, err := service.Check(context.Background())
			if err != nil || !info.Available || info.InstallPath != path {
				t.Fatalf("Check() = %+v, %v", info, err)
			}
			err = service.Install(context.Background(), tc.tag)
			want := old
			if tc.wantErr == "" {
				if err != nil {
					t.Fatal(err)
				}
				want = binary
			} else if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Install() = %v, want %q", err, tc.wantErr)
			}
			data, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(data, want) {
				t.Fatalf("unexpected installed contents, read error: %v", err)
			}
			installed, err := os.Stat(path)
			if err != nil || installed.Mode().Perm() != original.Mode().Perm() {
				t.Fatalf("executable permissions changed, stat error: %v", err)
			}
			if temp, _ := filepath.Glob(filepath.Join(filepath.Dir(path), ".suox-update-*")); len(temp) != 0 {
				t.Fatalf("left staged executables: %v", temp)
			}
		})
	}
}
