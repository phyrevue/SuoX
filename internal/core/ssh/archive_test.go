package sshpool

import (
	"bytes"
	"compress/gzip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestArchiveShellCommandsFishSafeSyntax(t *testing.T) {
	for name, cmd := range map[string]string{
		"compress": CompressShellCommand(),
		"extract":  ExtractShellCommand(),
	} {
		if strings.Contains(cmd, `\`) {
			t.Fatalf("%s shell command contains backslash (unsafe under fish login shell)", name)
		}
		if got := strings.Count(cmd, `'`); got != 2 {
			t.Fatalf("%s shell command has %d single quotes, want exactly 2 (outer /bin/sh -c '...')", name, got)
		}
		if !strings.HasPrefix(cmd, "/bin/sh -c '") || !strings.HasSuffix(cmd, "'") {
			t.Fatalf("%s shell command must be wrapped in /bin/sh -c '...'", name)
		}
	}
}

func TestDetectArchiveFormat(t *testing.T) {
	cases := []struct {
		name     string
		wantFmt  string
		wantStem string
		wantOK   bool
	}{
		{"bgw-workflow.tar.gz", "tar.gz", "bgw-workflow", true},
		{"ARCHIVE.TGZ", "tar.gz", "ARCHIVE", true},
		{"logs.tar.bz2", "tar.bz2", "logs", true},
		{"data.tbz2", "tar.bz2", "data", true},
		{"pkg.tar.xz", "tar.xz", "pkg", true},
		{"pkg.txz", "tar.xz", "pkg", true},
		{"fast.tar.zst", "tar.zst", "fast", true},
		{"fast.tzst", "tar.zst", "fast", true},
		{"raw.tar", "tar", "raw", true},
		{"bundle.zip", "zip", "bundle", true},
		{"output.log.gz", "gz", "output.log", true},
		{"dump.sql.bz2", "bz2", "dump.sql", true},
		{"image.bin.xz", "xz", "image.bin", true},
		{"trace.dat.zst", "zst", "trace.dat", true},
		{"backup.7z", "7z", "backup", true},
		{"media.rar", "rar", "media", true},
		{".tar.gz", "", "", false},
		{"..zip", "", "", false},
		{"notes.txt", "", "", false},
	}
	for _, tc := range cases {
		fmtGot, stemGot, ok := DetectArchiveFormat(tc.name)
		if ok != tc.wantOK || fmtGot != tc.wantFmt || stemGot != tc.wantStem {
			t.Fatalf("DetectArchiveFormat(%q) = (%q, %q, %v), want (%q, %q, %v)",
				tc.name, fmtGot, stemGot, ok, tc.wantFmt, tc.wantStem, tc.wantOK)
		}
	}
}

func TestArchiveShellCommandsUnderShBashAndFish(t *testing.T) {
	if _, err := exec.LookPath("tar"); err != nil {
		t.Skip("tar not available")
	}

	compressScript := CompressShellCommand()
	extractScript := ExtractShellCommand()

	formats := []string{"tar.gz", "tar", "zip"}
	if _, err := exec.LookPath("xz"); err == nil {
		formats = append(formats, "tar.xz")
	}
	if _, err := exec.LookPath("zstd"); err == nil {
		formats = append(formats, "tar.zst")
	}

	for _, shName := range []string{"sh", "bash", "fish"} {
		shBin, err := exec.LookPath(shName)
		if err != nil {
			continue
		}
		t.Run(shName, func(t *testing.T) {
			for _, fmtName := range formats {
				t.Run(fmtName, func(t *testing.T) {
					dir := t.TempDir()
					if err := os.WriteFile(filepath.Join(dir, "space file.txt"), []byte("hello space"), 0o644); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(dir, "quote'dollar$.txt"), []byte("hello quote"), 0o644); err != nil {
						t.Fatal(err)
					}
					subDir := filepath.Join(dir, "中文目录")
					if err := os.MkdirAll(filepath.Join(subDir, "empty"), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(subDir, "nested.dat"), []byte("nested-payload"), 0o644); err != nil {
						t.Fatal(err)
					}

					ext, ok := CompressFormatExt(fmtName)
					if !ok {
						t.Fatalf("unknown format %s", fmtName)
					}
					archiveName := "my archive:1" + ext
					// Zip on Linux/macOS accepts ':', tar accepts it safely because script prefixes './'.
					cPayload := strings.Join([]string{
						dir,
						fmtName,
						archiveName,
						"space file.txt",
						"quote'dollar$.txt",
						"中文目录",
					}, "\n") + "\n"

					cmd := exec.Command(shBin, "-c", compressScript)
					cmd.Stdin = strings.NewReader(cPayload)
					if out, err := cmd.CombinedOutput(); err != nil {
						t.Fatalf("compress %s via %s failed: %v\n%s", fmtName, shName, err, string(out))
					}

					// Re-running compress to the same target must refuse to overwrite.
					cmdDup := exec.Command(shBin, "-c", compressScript)
					cmdDup.Stdin = strings.NewReader(cPayload)
					if out, err := cmdDup.CombinedOutput(); err == nil {
						t.Fatalf("expected overwrite refusal for %s, got success", archiveName)
					} else if !strings.Contains(string(out), "already exists") {
						t.Fatalf("expected 'already exists' error, got: %s", string(out))
					}

					// Extract into subdirectory.
					ePayload := strings.Join([]string{
						dir,
						fmtName,
						archiveName,
						"extracted out",
						"",
					}, "\n") + "\n"
					eCmd := exec.Command(shBin, "-c", extractScript)
					eCmd.Stdin = strings.NewReader(ePayload)
					if out, err := eCmd.CombinedOutput(); err != nil {
						t.Fatalf("extract %s via %s failed: %v\n%s", fmtName, shName, err, string(out))
					}

					outRoot := filepath.Join(dir, "extracted out")
					for rel, want := range map[string]string{
						"space file.txt":    "hello space",
						"quote'dollar$.txt": "hello quote",
						"中文目录/nested.dat":   "nested-payload",
					} {
						got, err := os.ReadFile(filepath.Join(outRoot, rel))
						if err != nil {
							t.Fatalf("missing extracted file %s: %v", rel, err)
						}
						if string(got) != want {
							t.Fatalf("extracted %s = %q, want %q", rel, string(got), want)
						}
					}
				})
			}

			t.Run("single-gz-preserves-source", func(t *testing.T) {
				if _, err := exec.LookPath("gzip"); err != nil {
					t.Skip("gzip not available")
				}
				dir := t.TempDir()
				var gzBuf bytes.Buffer
				gw := gzip.NewWriter(&gzBuf)
				_, _ = gw.Write([]byte("single-file-gzip-content"))
				_ = gw.Close()
				gzPath := filepath.Join(dir, "run.log.gz")
				if err := os.WriteFile(gzPath, gzBuf.Bytes(), 0o644); err != nil {
					t.Fatal(err)
				}

				payload := strings.Join([]string{dir, "gz", "run.log.gz", "", "run.log"}, "\n") + "\n"
				cmd := exec.Command(shBin, "-c", extractScript)
				cmd.Stdin = strings.NewReader(payload)
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("gz extract via %s failed: %v\n%s", shName, err, string(out))
				}
				got, err := os.ReadFile(filepath.Join(dir, "run.log"))
				if err != nil || string(got) != "single-file-gzip-content" {
					t.Fatalf("gz extracted = %q (err=%v)", string(got), err)
				}
				if _, err := os.Stat(gzPath); err != nil {
					t.Fatalf("original .gz file should be preserved: %v", err)
				}
			})
		})
	}
}
