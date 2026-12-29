package sshpool

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"

	"golang.org/x/crypto/ssh"
)

const maxArchiveStderrBytes = 4096

type archiveExtSpec struct {
	ext    string
	format string
}

// Ordered longest-first so compound .tar.* extensions match before .gz/.bz2/.xz/.zst.
var supportedExtractExts = []archiveExtSpec{
	{ext: ".tar.gz", format: "tar.gz"},
	{ext: ".tar.bz2", format: "tar.bz2"},
	{ext: ".tar.xz", format: "tar.xz"},
	{ext: ".tar.zst", format: "tar.zst"},
	{ext: ".tbz2", format: "tar.bz2"},
	{ext: ".tzst", format: "tar.zst"},
	{ext: ".tgz", format: "tar.gz"},
	{ext: ".tbz", format: "tar.bz2"},
	{ext: ".txz", format: "tar.xz"},
	{ext: ".tar", format: "tar"},
	{ext: ".zip", format: "zip"},
	{ext: ".bz2", format: "bz2"},
	{ext: ".zst", format: "zst"},
	{ext: ".rar", format: "rar"},
	{ext: ".gz", format: "gz"},
	{ext: ".xz", format: "xz"},
	{ext: ".7z", format: "7z"},
}

// DetectArchiveFormat matches a filename against supported archive extensions
// and returns the canonical format token and stem (filename without extension).
func DetectArchiveFormat(filename string) (format, stem string, ok bool) {
	lower := strings.ToLower(filename)
	for _, spec := range supportedExtractExts {
		if strings.HasSuffix(lower, spec.ext) {
			s := filename[:len(filename)-len(spec.ext)]
			if s == "" || s == "." || s == ".." {
				return "", "", false
			}
			return spec.format, s, true
		}
	}
	return "", "", false
}

// CompressFormatExt returns the canonical file extension for a supported compress format.
func CompressFormatExt(format string) (string, bool) {
	switch format {
	case "tar.gz":
		return ".tar.gz", true
	case "zip":
		return ".zip", true
	case "tar.xz":
		return ".tar.xz", true
	case "tar.zst":
		return ".tar.zst", true
	case "tar":
		return ".tar", true
	default:
		return "", false
	}
}

func validArchiveDir(dir string) error {
	if dir == "" || strings.ContainsAny(dir, "\x00\n\r") {
		return fmt.Errorf("invalid archive working directory %q", dir)
	}
	return nil
}

func validArchiveName(name string) error {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\\x00\n\r") {
		return fmt.Errorf("invalid archive entry name %q", name)
	}
	return nil
}

// CompressShellCommand returns a zero-backslash, zero-inner-single-quote POSIX
// /bin/sh command that reads working directory, format, output archive filename,
// and newline-delimited item names from stdin, then creates the archive safely
// under any login shell (sh, bash, zsh, dash, fish).
func CompressShellCommand() string {
	return `/bin/sh -c 'IFS= read -r dir || exit 1; IFS= read -r fmt || exit 1; IFS= read -r out || exit 1; ` +
		`cd -- "$dir" || exit 1; ` +
		`if [ -e "./$out" ]; then echo "archive already exists: $out" >&2; exit 1; fi; ` +
		`set --; while IFS= read -r item; do [ -n "$item" ] && set -- "$@" "$item"; done; ` +
		`if [ "$#" -eq 0 ]; then echo "no items to compress" >&2; exit 1; fi; ` +
		`fail=0; ` +
		`case "$fmt" in ` +
		`tar.gz) command -v tar >/dev/null 2>&1 || { echo "missing tool: tar" >&2; exit 127; }; tar -czf "./$out" -- "$@" || fail=1 ;; ` +
		`tar.xz) command -v tar >/dev/null 2>&1 || { echo "missing tool: tar" >&2; exit 127; }; tar -cJf "./$out" -- "$@" || fail=1 ;; ` +
		`tar.zst) command -v tar >/dev/null 2>&1 || { echo "missing tool: tar" >&2; exit 127; }; command -v zstd >/dev/null 2>&1 || { echo "missing tool: zstd" >&2; exit 127; }; ` +
		`if tar --help 2>&1 | grep -q -- --zstd; then tar --zstd -cf "./$out" -- "$@" || fail=1; else tar -I zstd -cf "./$out" -- "$@" || fail=1; fi ;; ` +
		`tar) command -v tar >/dev/null 2>&1 || { echo "missing tool: tar" >&2; exit 127; }; tar -cf "./$out" -- "$@" || fail=1 ;; ` +
		`zip) if command -v zip >/dev/null 2>&1; then ` +
		`zargs=""; for x in "$@"; do case "$x" in -*) set -- "$@" "./$x";; *) set -- "$@" "$x";; esac; shift; done; ` +
		`zip -r -q "./$out" "$@" || fail=1; ` +
		`elif command -v python3 >/dev/null 2>&1; then ` +
		`python3 -c "import os,sys,zipfile; z=zipfile.ZipFile(sys.argv[1],chr(119),zipfile.ZIP_DEFLATED); [z.write(p) for a in sys.argv[2:] for p in ([a] if not os.path.isdir(a) or os.path.islink(a) else [r for r,ds,fs in os.walk(a) if not ds and not fs]+[os.path.join(r,f) for r,ds,fs in os.walk(a) for f in fs])]; z.close()" "./$out" "$@" || fail=1; ` +
		`else echo "missing tool: zip" >&2; exit 127; fi ;; ` +
		`*) echo "unsupported archive format: $fmt" >&2; exit 1 ;; ` +
		`esac; ` +
		`if [ "$fail" -ne 0 ]; then rm -f -- "./$out"; exit 1; fi'`
}

// ExtractShellCommand returns a zero-backslash, zero-inner-single-quote POSIX
// /bin/sh command that reads working directory, format, archive filename,
// optional target subdirectory name, and optional single-file output name from
// stdin, then extracts the archive safely under any login shell.
func ExtractShellCommand() string {
	return `/bin/sh -c 'IFS= read -r dir || exit 1; IFS= read -r fmt || exit 1; IFS= read -r src || exit 1; ` +
		`IFS= read -r sub; IFS= read -r outname; ` +
		`cd -- "$dir" || exit 1; ` +
		`if [ ! -f "./$src" ]; then echo "archive not found: $src" >&2; exit 1; fi; ` +
		`preflight=0; case "$fmt" in ` +
		`tar|tar.gz|tar.bz2|tar.xz|tar.zst) ` +
		`if ! command -v tar >/dev/null 2>&1; then preflight=1; ` +
		`elif tar -tf "./$src" | while IFS= read -r member; do case "$member" in /*|../*|*/../*|..|*/.. ) exit 1;; esac; done; then :; else preflight=1; fi; ` +
		`if tar -tvf "./$src" 2>/dev/null | grep -Eq "^[lhbcp]"; then preflight=1; fi ;; ` +
		`zip) if command -v unzip >/dev/null 2>&1; then ` +
		`if unzip -Z -1 "./$src" | while IFS= read -r member; do case "$member" in /*|../*|*/../*|..|*/.. ) exit 1;; esac; done; then :; else preflight=1; fi; ` +
		`if unzip -Z -v "./$src" 2>/dev/null | grep -Eq "^[[:space:]]*l[-rwx]"; then preflight=1; fi; ` +
		`else preflight=1; fi ;; ` +
		`7z|rar) preflight=1 ;; ` +
		`esac; if [ "$preflight" -ne 0 ]; then echo "unsafe archive entries rejected" >&2; exit 1; fi; ` +
		`created_sub=0; ` +
		`if [ -n "$sub" ]; then dst="./$sub"; if [ ! -d "$dst" ]; then mkdir -p -- "$dst" || exit 1; created_sub=1; fi; else dst="."; fi; ` +
		`finaldst="$dst"; stage="$dst/.suox-extract-$$"; (umask 077; mkdir -- "$stage") || exit 1; dst="$stage"; ` +
		`fail=0; ` +
		`case "$fmt" in ` +
		`tar.gz) if ! command -v tar >/dev/null 2>&1; then echo "missing tool: tar" >&2; fail=127; else tar -xzf "./$src" -C "$dst" || fail=1; fi ;; ` +
		`tar.bz2) if ! command -v tar >/dev/null 2>&1; then echo "missing tool: tar" >&2; fail=127; else tar -xjf "./$src" -C "$dst" || fail=1; fi ;; ` +
		`tar.xz) if ! command -v tar >/dev/null 2>&1; then echo "missing tool: tar" >&2; fail=127; else tar -xJf "./$src" -C "$dst" || fail=1; fi ;; ` +
		`tar.zst) if ! command -v tar >/dev/null 2>&1; then echo "missing tool: tar" >&2; fail=127; elif ! command -v zstd >/dev/null 2>&1; then echo "missing tool: zstd" >&2; fail=127; ` +
		`elif tar --help 2>&1 | grep -q -- --zstd; then tar --zstd -xf "./$src" -C "$dst" || fail=1; else tar -I zstd -xf "./$src" -C "$dst" || fail=1; fi ;; ` +
		`tar) if ! command -v tar >/dev/null 2>&1; then echo "missing tool: tar" >&2; fail=127; else tar -xf "./$src" -C "$dst" || fail=1; fi ;; ` +
		`zip) if command -v unzip >/dev/null 2>&1; then unzip -o -q "./$src" -d "$dst" || fail=1; ` +
		`elif command -v python3 >/dev/null 2>&1; then python3 -m zipfile -e "./$src" "$dst" || fail=1; ` +
		`else echo "missing tool: unzip" >&2; fail=127; fi ;; ` +
		`gz) if ! command -v gzip >/dev/null 2>&1; then echo "missing tool: gzip" >&2; fail=127; elif [ -z "$outname" ]; then echo "missing output name" >&2; fail=1; ` +
		`else tmp="$dst/.suox-extract.$$"; gzip -dc "./$src" > "$tmp" && mv -f -- "$tmp" "$dst/$outname" || { rm -f -- "$tmp"; fail=1; }; fi ;; ` +
		`bz2) if ! command -v bzip2 >/dev/null 2>&1; then echo "missing tool: bzip2" >&2; fail=127; elif [ -z "$outname" ]; then echo "missing output name" >&2; fail=1; ` +
		`else tmp="$dst/.suox-extract.$$"; bzip2 -dc "./$src" > "$tmp" && mv -f -- "$tmp" "$dst/$outname" || { rm -f -- "$tmp"; fail=1; }; fi ;; ` +
		`xz) if ! command -v xz >/dev/null 2>&1; then echo "missing tool: xz" >&2; fail=127; elif [ -z "$outname" ]; then echo "missing output name" >&2; fail=1; ` +
		`else tmp="$dst/.suox-extract.$$"; xz -dc "./$src" > "$tmp" && mv -f -- "$tmp" "$dst/$outname" || { rm -f -- "$tmp"; fail=1; }; fi ;; ` +
		`zst) if ! command -v zstd >/dev/null 2>&1; then echo "missing tool: zstd" >&2; fail=127; elif [ -z "$outname" ]; then echo "missing output name" >&2; fail=1; ` +
		`else tmp="$dst/.suox-extract.$$"; zstd -dc "./$src" > "$tmp" && mv -f -- "$tmp" "$dst/$outname" || { rm -f -- "$tmp"; fail=1; }; fi ;; ` +
		`7z) if command -v 7z >/dev/null 2>&1; then 7z x -y "-o$dst" "./$src" >/dev/null || fail=1; ` +
		`elif command -v 7za >/dev/null 2>&1; then 7za x -y "-o$dst" "./$src" >/dev/null || fail=1; ` +
		`else echo "missing tool: 7z" >&2; fail=127; fi ;; ` +
		`rar) if command -v unrar >/dev/null 2>&1; then unrar x -y -o+ "./$src" "$dst/" >/dev/null || fail=1; ` +
		`elif command -v unar >/dev/null 2>&1; then unar -f -o "$dst" "./$src" >/dev/null || fail=1; ` +
		`else echo "missing tool: unrar" >&2; fail=127; fi ;; ` +
		`*) echo "unsupported archive format: $fmt" >&2; fail=1 ;; ` +
		`esac; ` +
		`if [ "$fail" -ne 0 ]; then rm -rf -- "$stage"; if [ "$created_sub" -eq 1 ]; then rmdir -- "$finaldst" 2>/dev/null || true; fi; exit "$fail"; fi; ` +
		`unsafe=$(find "$stage" -type l -print; find "$stage" -type b -print; find "$stage" -type c -print; find "$stage" -type p -print; find "$stage" -type s -print; find "$stage" -type f -links +1 -print); ` +
		`if [ -n "$unsafe" ]; then rm -rf -- "$stage"; if [ "$created_sub" -eq 1 ]; then rmdir -- "$finaldst" 2>/dev/null || true; fi; echo "unsafe archive entries rejected" >&2; exit 1; fi; ` +
		`for item in "$stage"/* "$stage"/.[!.]*; do [ -e "$item" ] || continue; name=${item##*/}; target="$finaldst/$name"; if [ -e "$target" ] || [ -L "$target" ]; then rm -rf -- "$stage"; echo "destination exists: $name" >&2; exit 1; fi; mv -- "$item" "$target" || { rm -rf -- "$stage"; exit 1; }; done; rmdir -- "$stage" 2>/dev/null || rm -rf -- "$stage"'`
}

type limitedBuffer struct {
	buf bytes.Buffer
	max int
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	rem := l.max - l.buf.Len()
	if rem > 0 {
		if len(p) > rem {
			_, _ = l.buf.Write(p[:rem])
		} else {
			_, _ = l.buf.Write(p)
		}
	}
	return len(p), nil
}

func (l *limitedBuffer) String() string {
	return strings.TrimSpace(l.buf.String())
}

func runRemoteShellWithStdin(ctx context.Context, client *ssh.Client, script, stdinPayload string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if client == nil {
		return fmt.Errorf("ssh client not connected")
	}
	sess, err := client.NewSession()
	if err != nil {
		return err
	}
	defer sess.Close()

	stderr := &limitedBuffer{max: maxArchiveStderrBytes}
	sess.Stdin = strings.NewReader(stdinPayload)
	sess.Stdout = io.Discard
	sess.Stderr = stderr

	if err := sess.Start(script); err != nil {
		return err
	}

	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = sess.Signal(ssh.SIGTERM)
			_ = sess.Close()
		case <-done:
		}
	}()

	err = sess.Wait()
	close(done)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		if msg := stderr.String(); msg != "" {
			return fmt.Errorf("%s", msg)
		}
		return err
	}
	return nil
}

// RunRemoteCompress creates an archive on the remote host via SSH Exec.
func RunRemoteCompress(ctx context.Context, client *ssh.Client, workDir, format, archiveName string, itemNames []string) error {
	if err := validArchiveDir(workDir); err != nil {
		return err
	}
	if _, ok := CompressFormatExt(format); !ok {
		return fmt.Errorf("unsupported archive format %q", format)
	}
	if err := validArchiveName(archiveName); err != nil {
		return err
	}
	if len(itemNames) == 0 {
		return fmt.Errorf("no items selected to compress")
	}
	var payload strings.Builder
	payload.WriteString(workDir)
	payload.WriteByte('\n')
	payload.WriteString(format)
	payload.WriteByte('\n')
	payload.WriteString(archiveName)
	payload.WriteByte('\n')
	for _, name := range itemNames {
		if err := validArchiveName(name); err != nil {
			return err
		}
		payload.WriteString(name)
		payload.WriteByte('\n')
	}
	return runRemoteShellWithStdin(ctx, client, CompressShellCommand(), payload.String())
}

// RunRemoteExtract extracts an archive on the remote host via SSH Exec.
func RunRemoteExtract(ctx context.Context, client *ssh.Client, workDir, format, archiveName, targetDirName, singleOutName string) error {
	if err := validArchiveDir(workDir); err != nil {
		return err
	}
	if err := validArchiveName(archiveName); err != nil {
		return err
	}
	if targetDirName != "" {
		if err := validArchiveName(targetDirName); err != nil {
			return err
		}
	}
	if singleOutName != "" {
		if err := validArchiveName(singleOutName); err != nil {
			return err
		}
	}
	var payload strings.Builder
	payload.WriteString(workDir)
	payload.WriteByte('\n')
	payload.WriteString(format)
	payload.WriteByte('\n')
	payload.WriteString(archiveName)
	payload.WriteByte('\n')
	payload.WriteString(targetDirName)
	payload.WriteByte('\n')
	payload.WriteString(singleOutName)
	payload.WriteByte('\n')
	return runRemoteShellWithStdin(ctx, client, ExtractShellCommand(), payload.String())
}
