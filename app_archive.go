package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/bzip2"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	sshpool "suox/internal/core/ssh"
)

const archiveCommandTimeout = 10 * time.Minute

func (a *App) archiveBaseContext() context.Context {
	if a.ctx != nil {
		return a.ctx
	}
	return context.Background()
}

func validateArchiveComponent(name string) error {
	if err := singleName(name); err != nil {
		return err
	}
	if strings.ContainsAny(name, "\n\r") {
		return fmt.Errorf("invalid name %q: must not contain newlines", name)
	}
	return nil
}

// CompressEntries compresses the selected entries inside dirPath into archiveName
// using the requested format (tar.gz, zip, tar.xz, tar.zst, tar).
// Works for both local endpoints and remote SSH endpoints with Exec support.
func (a *App) CompressEntries(endpointID, dirPath string, names []string, archiveName, format string) (string, error) {
	format = strings.TrimSpace(strings.ToLower(format))
	ext, ok := sshpool.CompressFormatExt(format)
	if !ok {
		return "", fmt.Errorf("unsupported archive format %q", format)
	}
	archiveName = strings.TrimSpace(archiveName)
	if archiveName == "" {
		return "", errors.New("archive name is required")
	}
	if !strings.HasSuffix(strings.ToLower(archiveName), ext) {
		archiveName += ext
	}
	if err := validateArchiveComponent(archiveName); err != nil {
		return "", err
	}
	if len(names) == 0 {
		return "", errors.New("no items selected to compress")
	}

	seen := make(map[string]struct{}, len(names))
	cleaned := make([]string, 0, len(names))
	for _, n := range names {
		if err := validateArchiveComponent(n); err != nil {
			return "", err
		}
		if n == archiveName {
			return "", fmt.Errorf("archive name %q conflicts with selected item", archiveName)
		}
		if _, dup := seen[n]; dup {
			continue
		}
		seen[n] = struct{}{}
		cleaned = append(cleaned, n)
	}

	ctx, cancel := context.WithTimeout(a.archiveBaseContext(), archiveCommandTimeout)
	defer cancel()

	if endpointID == "" || endpointID == "local" {
		if dirPath == "" {
			return "", errors.New("directory path is required")
		}
		if err := localCompressEntries(ctx, dirPath, format, archiveName, cleaned); err != nil {
			return "", err
		}
		return filepath.Join(dirPath, archiveName), nil
	}

	ep, sess, err := a.resolveEndpointAutoReconnect(ctx, endpointID)
	if err != nil {
		return "", err
	}
	if sess == nil || sess.Client == nil {
		return "", errors.New("remote SSH session is not connected")
	}
	if !sess.ExecSupported {
		return "", errors.New("remote server does not support SSH exec commands (SFTP-only)")
	}
	if err := sshpool.RunRemoteCompress(ctx, sess.Client, dirPath, format, archiveName, cleaned); err != nil {
		return "", err
	}
	return ep.FS.Join(dirPath, archiveName), nil
}

// ExtractArchive extracts an archive file in place (intoSubdir=false) or into
// a sibling folder named after the archive's stem (intoSubdir=true).
// Works for both local endpoints and remote SSH endpoints with Exec support.
func (a *App) ExtractArchive(endpointID, archivePath string, intoSubdir bool) (string, error) {
	if strings.TrimSpace(archivePath) == "" {
		return "", errors.New("archive path is required")
	}

	ctx, cancel := context.WithTimeout(a.archiveBaseContext(), archiveCommandTimeout)
	defer cancel()

	if endpointID == "" || endpointID == "local" {
		dirPath := filepath.Dir(archivePath)
		archiveName := filepath.Base(archivePath)
		if err := validateArchiveComponent(archiveName); err != nil {
			return "", err
		}
		format, stem, ok := sshpool.DetectArchiveFormat(archiveName)
		if !ok {
			return "", fmt.Errorf("unsupported archive format for %q", archiveName)
		}
		if err := validateArchiveComponent(stem); err != nil {
			return "", err
		}
		targetDirName := ""
		dstDir := dirPath
		if intoSubdir {
			targetDirName = stem
			dstDir = filepath.Join(dirPath, targetDirName)
		}
		singleOutName := ""
		if isSingleFileArchiveFormat(format) {
			singleOutName = stem
		}
		if err := localExtractArchive(ctx, dirPath, format, archiveName, targetDirName, singleOutName); err != nil {
			return "", err
		}
		return dstDir, nil
	}

	ep, sess, err := a.resolveEndpointAutoReconnect(ctx, endpointID)
	if err != nil {
		return "", err
	}
	if sess == nil || sess.Client == nil {
		return "", errors.New("remote SSH session is not connected")
	}
	if !sess.ExecSupported {
		return "", errors.New("remote server does not support SSH exec commands (SFTP-only)")
	}

	dirPath := ep.FS.Dir(archivePath)
	archiveName := path.Base(strings.TrimRight(archivePath, "/"))
	if err := validateArchiveComponent(archiveName); err != nil {
		return "", err
	}
	format, stem, ok := sshpool.DetectArchiveFormat(archiveName)
	if !ok {
		return "", fmt.Errorf("unsupported archive format for %q", archiveName)
	}
	if err := validateArchiveComponent(stem); err != nil {
		return "", err
	}
	targetDirName := ""
	dstDir := dirPath
	if intoSubdir {
		targetDirName = stem
		dstDir = ep.FS.Join(dirPath, targetDirName)
	}
	singleOutName := ""
	if isSingleFileArchiveFormat(format) {
		singleOutName = stem
	}
	if err := sshpool.RunRemoteExtract(ctx, sess.Client, dirPath, format, archiveName, targetDirName, singleOutName); err != nil {
		return "", err
	}
	return dstDir, nil
}

func isSingleFileArchiveFormat(format string) bool {
	switch format {
	case "gz", "bz2", "xz", "zst":
		return true
	default:
		return false
	}
}

func runLocalArchiveCmd(ctx context.Context, dir, bin string, args ...string) error {
	if _, err := exec.LookPath(bin); err != nil {
		return fmt.Errorf("missing tool: %s", bin)
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return fmt.Errorf("%s", msg)
		}
		return err
	}
	return nil
}

func localTarSupportsZstdFlag(ctx context.Context) bool {
	cmd := exec.CommandContext(ctx, "tar", "--help")
	out, _ := cmd.CombinedOutput()
	return bytes.Contains(out, []byte("--zstd"))
}

func localCompressEntries(ctx context.Context, dirPath, format, archiveName string, itemNames []string) error {
	outPath := filepath.Join(dirPath, archiveName)
	if _, err := os.Lstat(outPath); err == nil {
		return fmt.Errorf("archive already exists: %s", archiveName)
	}

	if format == "zip" {
		if err := localZipCreate(ctx, dirPath, outPath, itemNames); err != nil {
			_ = os.Remove(outPath)
			return err
		}
		return nil
	}

	outArg := "./" + archiveName
	var err error
	switch format {
	case "tar.gz":
		args := append([]string{"-czf", outArg, "--"}, itemNames...)
		err = runLocalArchiveCmd(ctx, dirPath, "tar", args...)
	case "tar.xz":
		args := append([]string{"-cJf", outArg, "--"}, itemNames...)
		err = runLocalArchiveCmd(ctx, dirPath, "tar", args...)
	case "tar.zst":
		if _, lookErr := exec.LookPath("zstd"); lookErr != nil {
			return fmt.Errorf("missing tool: zstd")
		}
		var args []string
		if localTarSupportsZstdFlag(ctx) {
			args = append([]string{"--zstd", "-cf", outArg, "--"}, itemNames...)
		} else {
			args = append([]string{"-I", "zstd", "-cf", outArg, "--"}, itemNames...)
		}
		err = runLocalArchiveCmd(ctx, dirPath, "tar", args...)
	case "tar":
		args := append([]string{"-cf", outArg, "--"}, itemNames...)
		err = runLocalArchiveCmd(ctx, dirPath, "tar", args...)
	default:
		return fmt.Errorf("unsupported archive format %q", format)
	}
	if err != nil {
		_ = os.Remove(outPath)
		return err
	}
	return nil
}

func localZipCreate(ctx context.Context, dirPath, outPath string, itemNames []string) error {
	f, err := os.OpenFile(outPath, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	zw := zip.NewWriter(f)
	closeErr := func(opErr error) error {
		_ = zw.Close()
		_ = f.Close()
		return opErr
	}

	for _, name := range itemNames {
		if err := ctx.Err(); err != nil {
			return closeErr(err)
		}
		fullPath := filepath.Join(dirPath, name)
		info, err := os.Lstat(fullPath)
		if err != nil {
			return closeErr(err)
		}
		if !info.IsDir() {
			if err := addFileToZip(ctx, zw, fullPath, name, info); err != nil {
				return closeErr(err)
			}
			continue
		}
		err = filepath.Walk(fullPath, func(walkPath string, wi os.FileInfo, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			rel, err := filepath.Rel(dirPath, walkPath)
			if err != nil {
				return err
			}
			zipName := filepath.ToSlash(rel)
			if wi.IsDir() {
				if !strings.HasSuffix(zipName, "/") {
					zipName += "/"
				}
				hdr, err := zip.FileInfoHeader(wi)
				if err != nil {
					return err
				}
				hdr.Name = zipName
				_, err = zw.CreateHeader(hdr)
				return err
			}
			return addFileToZip(ctx, zw, walkPath, zipName, wi)
		})
		if err != nil {
			return closeErr(err)
		}
	}

	if err := zw.Close(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func addFileToZip(ctx context.Context, zw *zip.Writer, srcPath, zipName string, info os.FileInfo) error {
	hdr, err := zip.FileInfoHeader(info)
	if err != nil {
		return err
	}
	hdr.Name = filepath.ToSlash(zipName)
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(srcPath)
		if err != nil {
			return err
		}
		hdr.Method = zip.Store
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			return err
		}
		_, err = io.WriteString(w, target)
		return err
	}
	hdr.Method = zip.Deflate
	w, err := zw.CreateHeader(hdr)
	if err != nil {
		return err
	}
	in, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer in.Close()
	buf := make([]byte, 32*1024)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, rerr := in.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return werr
			}
		}
		if rerr == io.EOF {
			return nil
		}
		if rerr != nil {
			return rerr
		}
	}
}

func localExtractArchive(ctx context.Context, dirPath, format, archiveName, targetDirName, singleOutName string) error {
	srcPath := filepath.Join(dirPath, archiveName)
	st, err := os.Stat(srcPath)
	if err != nil {
		return err
	}
	if st.IsDir() {
		return fmt.Errorf("archive path is a directory: %s", archiveName)
	}

	dstDir := dirPath
	createdSub := false
	if targetDirName != "" {
		dstDir = filepath.Join(dirPath, targetDirName)
		if _, err := os.Stat(dstDir); errors.Is(err, os.ErrNotExist) {
			if err := os.MkdirAll(dstDir, 0o755); err != nil {
				return err
			}
			createdSub = true
		}
	}

	cleanupEmptySub := func(opErr error) error {
		if opErr != nil && createdSub {
			_ = os.Remove(dstDir)
		}
		return opErr
	}

	srcArg := "./" + archiveName
	switch format {
	case "zip":
		return cleanupEmptySub(localZipExtract(ctx, srcPath, dstDir))
	case "tar.gz":
		return cleanupEmptySub(safeTarExtract(ctx, srcPath, dstDir, "gz"))
	case "tar.bz2":
		return cleanupEmptySub(safeTarExtract(ctx, srcPath, dstDir, "bz2"))
	case "tar.xz":
		return cleanupEmptySub(safeTarExtractCmd(ctx, srcPath, dstDir, "xz"))
	case "tar.zst":
		if _, lookErr := exec.LookPath("zstd"); lookErr != nil {
			return cleanupEmptySub(fmt.Errorf("missing tool: zstd"))
		}
		return cleanupEmptySub(safeTarExtractCmd(ctx, srcPath, dstDir, "zstd"))
	case "tar":
		return cleanupEmptySub(safeTarExtract(ctx, srcPath, dstDir, ""))
	case "gz":
		return cleanupEmptySub(localStreamDecompressFile(ctx, srcPath, filepath.Join(dstDir, singleOutName), func(r io.Reader) (io.ReadCloser, error) {
			return gzip.NewReader(r)
		}))
	case "bz2":
		return cleanupEmptySub(localStreamDecompressFile(ctx, srcPath, filepath.Join(dstDir, singleOutName), func(r io.Reader) (io.ReadCloser, error) {
			return io.NopCloser(bzip2.NewReader(r)), nil
		}))
	case "xz":
		return cleanupEmptySub(localCmdDecompressFile(ctx, dirPath, "xz", []string{"-dc", srcArg}, filepath.Join(dstDir, singleOutName)))
	case "zst":
		return cleanupEmptySub(localCmdDecompressFile(ctx, dirPath, "zstd", []string{"-dc", srcArg}, filepath.Join(dstDir, singleOutName)))
	case "7z":
		return cleanupEmptySub(safeExternalExtract(ctx, dirPath, srcArg, dstDir, "7z"))
	case "rar":
		return cleanupEmptySub(safeExternalExtract(ctx, dirPath, srcArg, dstDir, "rar"))
	default:
		return cleanupEmptySub(fmt.Errorf("unsupported archive format %q", format))
	}
}

func safeExternalExtract(ctx context.Context, workDir, srcArg, dstDir, format string) error {
	stage, err := os.MkdirTemp(dstDir, ".suox-extract-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	_ = os.Chmod(stage, 0o700)
	var cmdErr error
	if format == "7z" {
		bin := "7z"
		if _, e := exec.LookPath(bin); e != nil {
			bin = "7za"
		}
		cmdErr = runLocalArchiveCmd(ctx, workDir, bin, "x", "-y", "-o"+stage, srcArg)
	} else if _, e := exec.LookPath("unrar"); e == nil {
		cmdErr = runLocalArchiveCmd(ctx, workDir, "unrar", "x", "-y", "-o+", srcArg, stage+"/")
	} else if _, e := exec.LookPath("unar"); e == nil {
		cmdErr = runLocalArchiveCmd(ctx, workDir, "unar", "-f", "-o", stage, srcArg)
	} else {
		return fmt.Errorf("missing tool for %s", format)
	}
	if cmdErr != nil {
		return cmdErr
	}
	if err := filepath.Walk(stage, func(p string, info os.FileInfo, e error) error {
		if e != nil {
			return e
		}
		if p == stage {
			return nil
		}
		if info.Mode()&os.ModeType != 0 && !info.IsDir() {
			return fmt.Errorf("unsafe extracted entry %q", p)
		}
		if !info.IsDir() {
			if st, ok := info.Sys().(*syscall.Stat_t); ok && st.Nlink > 1 {
				return fmt.Errorf("hardlinked extracted entry %q", p)
			}
		}
		return nil
	}); err != nil {
		return err
	}
	ents, err := os.ReadDir(stage)
	if err != nil {
		return err
	}
	for _, ent := range ents {
		target := filepath.Join(dstDir, ent.Name())
		if _, e := os.Lstat(target); e == nil {
			return fmt.Errorf("destination exists: %s", ent.Name())
		}
		if err := os.Rename(filepath.Join(stage, ent.Name()), target); err != nil {
			return err
		}
	}
	return nil
}

func localZipExtract(ctx context.Context, srcPath, dstDir string) error {
	zr, err := zip.OpenReader(srcPath)
	if err != nil {
		return err
	}
	defer zr.Close()

	cleanDst := filepath.Clean(dstDir)
	prefix := cleanDst + string(filepath.Separator)

	for _, f := range zr.File {
		if err := ctx.Err(); err != nil {
			return err
		}
		if filepath.IsAbs(filepath.FromSlash(f.Name)) || hasArchiveTraversal(f.Name) {
			return fmt.Errorf("archive entry %q escapes destination directory", f.Name)
		}
		targetPath := filepath.Clean(filepath.Join(cleanDst, filepath.FromSlash(f.Name)))
		if targetPath != cleanDst && !strings.HasPrefix(targetPath, prefix) {
			return fmt.Errorf("archive entry %q escapes destination directory", f.Name)
		}
		if f.Mode()&os.ModeSymlink != 0 || f.Mode()&os.ModeIrregular != 0 || f.Mode()&os.ModeNamedPipe != 0 {
			return fmt.Errorf("unsafe archive entry %q", f.Name)
		}
		if f.FileInfo().IsDir() {
			if err := ensureNoSymlinkParents(cleanDst, targetPath); err != nil {
				return err
			}
			if err := os.MkdirAll(targetPath, 0o755); err != nil {
				return err
			}
			continue
		}
		if err := ensureNoSymlinkParents(cleanDst, filepath.Dir(targetPath)); err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
			return err
		}
		if st, err := os.Lstat(targetPath); err == nil {
			if st.Mode()&os.ModeSymlink != 0 || st.Mode()&os.ModeIrregular != 0 || st.Sys() != nil && st.Sys().(*syscall.Stat_t).Nlink > 1 {
				return fmt.Errorf("unsafe existing destination %q", targetPath)
			}
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		if f.Mode()&os.ModeSymlink != 0 {
			linkBytes, rerr := io.ReadAll(io.LimitReader(rc, 4096))
			_ = rc.Close()
			if rerr != nil {
				return rerr
			}
			linkTarget := string(linkBytes)
			resolvedTarget := filepath.Clean(filepath.Join(filepath.Dir(targetPath), linkTarget))
			if filepath.IsAbs(linkTarget) || (resolvedTarget != cleanDst && !strings.HasPrefix(resolvedTarget, prefix)) {
				return fmt.Errorf("archive symlink %q escapes destination directory", f.Name)
			}
			_ = os.Remove(targetPath)
			if err := os.Symlink(linkTarget, targetPath); err != nil {
				return err
			}
			continue
		}
		mode := f.Mode().Perm()
		if mode == 0 {
			mode = 0o644
		}
		out, err := os.OpenFile(targetPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
		if err != nil {
			_ = rc.Close()
			return err
		}
		_, copyErr := io.Copy(out, rc)
		closeRcErr := rc.Close()
		closeOutErr := out.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeRcErr != nil {
			return closeRcErr
		}
		if closeOutErr != nil {
			return closeOutErr
		}
	}
	return nil
}

func hasArchiveTraversal(name string) bool {
	for _, seg := range strings.Split(strings.ReplaceAll(name, "\\", "/"), "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

func ensureNoSymlinkParents(root, target string) error {
	root = filepath.Clean(root)
	target = filepath.Clean(target)
	if target != root && !strings.HasPrefix(target, root+string(filepath.Separator)) {
		return fmt.Errorf("path outside destination")
	}
	cur := root
	rel, _ := filepath.Rel(root, target)
	for _, seg := range strings.Split(rel, string(filepath.Separator)) {
		if seg == "." || seg == "" {
			continue
		}
		cur = filepath.Join(cur, seg)
		if st, err := os.Lstat(cur); err == nil && st.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("symlink parent %q", cur)
		}
	}
	return nil
}

func safeTarExtract(ctx context.Context, srcPath, dstDir, compression string) error {
	f, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer f.Close()
	var r io.Reader = f
	var closeR io.Closer
	switch compression {
	case "gz":
		gz, e := gzip.NewReader(f)
		if e != nil {
			return e
		}
		r = gz
		closeR = gz
	case "bz2":
		r = bzip2.NewReader(f)
	}
	if closeR != nil {
		defer closeR.Close()
	}
	return safeTarExtractReader(ctx, tar.NewReader(r), dstDir)
}

func safeTarExtractCmd(ctx context.Context, srcPath, dstDir, decoder string) error {
	if _, err := exec.LookPath(decoder); err != nil {
		return fmt.Errorf("missing tool: %s", decoder)
	}
	cmdCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(cmdCtx, decoder, "-dc", srcPath)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return err
	}
	extractErr := safeTarExtractReader(cmdCtx, tar.NewReader(stdout), dstDir)
	if extractErr != nil {
		cancel()
		_ = stdout.Close()
	}
	waitErr := cmd.Wait()
	if extractErr != nil {
		return extractErr
	}
	if waitErr != nil {
		if stderr.Len() > 0 {
			return fmt.Errorf("%s", strings.TrimSpace(stderr.String()))
		}
		return waitErr
	}
	return nil
}

func safeTarExtractReader(ctx context.Context, tr *tar.Reader, dstDir string) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		h, e := tr.Next()
		if e == io.EOF {
			break
		}
		if e != nil {
			return e
		}
		if h.Typeflag != tar.TypeReg && h.Typeflag != tar.TypeRegA && h.Typeflag != tar.TypeDir {
			return fmt.Errorf("unsafe tar entry %q", h.Name)
		}
		if filepath.IsAbs(filepath.FromSlash(h.Name)) || hasArchiveTraversal(h.Name) {
			return fmt.Errorf("tar entry %q escapes destination", h.Name)
		}
		target := filepath.Clean(filepath.Join(dstDir, filepath.FromSlash(h.Name)))
		if target != filepath.Clean(dstDir) && !strings.HasPrefix(target, filepath.Clean(dstDir)+string(filepath.Separator)) {
			return fmt.Errorf("tar entry escapes destination")
		}
		if err := ensureNoSymlinkParents(dstDir, filepath.Dir(target)); err != nil {
			return err
		}
		if h.Typeflag == tar.TypeDir {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		out, e := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o644)
		if e != nil {
			return e
		}
		_, e = io.Copy(out, tr)
		cerr := out.Close()
		if e != nil {
			return e
		}
		if cerr != nil {
			return cerr
		}
	}
	return nil
}

func localStreamDecompressFile(ctx context.Context, srcPath, dstPath string, wrap func(io.Reader) (io.ReadCloser, error)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	in, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer in.Close()

	dec, err := wrap(in)
	if err != nil {
		return err
	}
	defer dec.Close()

	tmp, err := os.CreateTemp(filepath.Dir(dstPath), ".suox-extract-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmpPath)
		}
	}()

	buf := make([]byte, 32*1024)
	for {
		if err := ctx.Err(); err != nil {
			_ = tmp.Close()
			return err
		}
		n, rerr := dec.Read(buf)
		if n > 0 {
			if _, werr := tmp.Write(buf[:n]); werr != nil {
				_ = tmp.Close()
				return werr
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			_ = tmp.Close()
			return rerr
		}
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		return err
	}
	ok = true
	return nil
}

func localCmdDecompressFile(ctx context.Context, dirPath, bin string, args []string, dstPath string) error {
	if _, err := exec.LookPath(bin); err != nil {
		return fmt.Errorf("missing tool: %s", bin)
	}
	tmp, err := os.CreateTemp(filepath.Dir(dstPath), ".suox-extract-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmpPath)
		}
	}()

	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dirPath
	cmd.Stdout = tmp
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	runErr := cmd.Run()
	closeErr := tmp.Close()
	if runErr != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return fmt.Errorf("%s", msg)
		}
		return runErr
	}
	if closeErr != nil {
		return closeErr
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		return err
	}
	ok = true
	return nil
}
