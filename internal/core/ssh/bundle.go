package sshpool

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"strings"
	"sync"

	"golang.org/x/crypto/ssh"
)

const (
	BundleDownloadHashBegin = "SUOX-BUNDLE-HASH-BEGIN"
	BundleDownloadHashEnd   = "SUOX-BUNDLE-HASH-END"
)

// BundleDownloadCommand builds a zero-backslash, zero-inner-single-quote POSIX
// /bin/sh command that reads newline-delimited absolute file paths from stdin,
// streams a tar archive of those files to stdout, and appends a SHA-256 hash
// section computed right after tar finishes.
func BundleDownloadCommand(hashTool string) (string, error) {
	var hashCmd string
	switch hashTool {
	case "sha256sum":
		hashCmd = `sha256sum "$@" 2>/dev/null`
	case "shasum":
		hashCmd = `shasum -a 256 "$@" 2>/dev/null`
	default:
		return "", fmt.Errorf("bundle download hashing unsupported for tool %q", hashTool)
	}
	return `/bin/sh -c 'set --; while IFS= read -r p; do set -- "$@" "$p"; done; tar -cf - "$@" 2>/dev/null; echo; echo ` +
		BundleDownloadHashBegin + `; ` + hashCmd + `; echo ` + BundleDownloadHashEnd + `'`, nil
}

// BundleUploadCommand builds a zero-backslash, zero-inner-single-quote POSIX
// /bin/sh command that reads 3 header lines (<remoteDir>, <batchID>, <policy>)
// followed by a tar stream from stdin, extracts into a temporary staging dir
// inside <remoteDir>, verifies SHA-256 digests in one batch against the embedded
// manifest, atomically publishes verified files, and reports per-index results.
func BundleUploadCommand(hashTool string) (string, error) {
	var hashCmd string
	switch hashTool {
	case "sha256sum":
		hashCmd = `sha256sum "$@" > hashes 2>/dev/null`
	case "shasum":
		hashCmd = `shasum -a 256 "$@" > hashes 2>/dev/null`
	default:
		return "", fmt.Errorf("bundle upload hashing unsupported for tool %q", hashTool)
	}
	return `/bin/sh -c 'IFS= read -r dst || exit 1; IFS= read -r bid || exit 1; IFS= read -r pol || exit 1; ` +
		`stage="$dst/.tuu-bundle.$bid"; mkdir -p "$stage" || exit 1; ` +
		`cleanup() { rm -rf -- "$stage"; }; trap cleanup EXIT INT TERM; ` +
		`(cd "$stage" && tar -xmf -) || exit 1; cd "$stage" || exit 1; [ -f manifest ] || exit 1; ` +
		`set --; while read -r idx exp; do IFS= read -r name || break; [ -f "$idx" ] && set -- "$@" "$idx"; done < manifest; ` +
		`if [ "$#" -gt 0 ]; then ` + hashCmd + `; else : > hashes; fi; ` +
		`exec 3< hashes; ` +
		`while read -r idx exp; do IFS= read -r name || break; ` +
		`if [ ! -f "$idx" ]; then echo "FAIL $idx"; continue; fi; ` +
		`read -r got f <&3 || { echo "FAIL $idx"; continue; }; ` +
		`case "$got" in *[A-Z]*) got=$(echo "$got" | tr A-Z a-z);; esac; ` +
		`if [ "$got" != "$exp" ] || { [ "$f" != "$idx" ] && [ "$f" != "*$idx" ]; }; then echo "FAIL $idx"; continue; fi; ` +
		`target="$dst/$name"; ` +
		`if [ -d "$target" ]; then echo "FAIL $idx"; continue; fi; ` +
		`if [ "$pol" = "skip" ] && [ -e "$target" ]; then echo "SKIP $idx"; continue; fi; ` +
		`if mv -f -- "$idx" "$target" 2>/dev/null; then echo "OK $idx"; else echo "FAIL $idx"; fi; ` +
		`done < manifest'`, nil
}

func randomBundleID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

type bundleStreamCloser struct {
	io.Reader
	closeOnce sync.Once
	closeFn   func() error
}

func (c *bundleStreamCloser) Close() error {
	var err error
	c.closeOnce.Do(func() {
		if c.closeFn != nil {
			err = c.closeFn()
		}
	})
	return err
}

func openSSHBundleDownload(ctx context.Context, client *ssh.Client, hashTool string, remotePaths []string) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(remotePaths) == 0 {
		return nil, fmt.Errorf("empty bundle download path list")
	}
	for _, p := range remotePaths {
		if !isBatchableHashPath(p) {
			return nil, fmt.Errorf("path %q is not bundleable", p)
		}
	}
	script, err := BundleDownloadCommand(hashTool)
	if err != nil {
		return nil, err
	}
	sess, err := client.NewSession()
	if err != nil {
		return nil, err
	}
	stdin, err := sess.StdinPipe()
	if err != nil {
		_ = sess.Close()
		return nil, err
	}
	stdout, err := sess.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		_ = sess.Close()
		return nil, err
	}
	if err := sess.Start(script); err != nil {
		_ = stdin.Close()
		_ = sess.Close()
		return nil, err
	}

	var payload strings.Builder
	for _, p := range remotePaths {
		payload.WriteString(p)
		payload.WriteByte('\n')
	}
	go func() {
		_, _ = io.WriteString(stdin, payload.String())
		_ = stdin.Close()
	}()

	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = stdin.Close()
			_ = sess.Signal(ssh.SIGTERM)
			_ = sess.Close()
		case <-done:
		}
	}()

	return &bundleStreamCloser{
		Reader: stdout,
		closeFn: func() error {
			close(done)
			_ = stdin.Close()
			if ctx.Err() != nil {
				_ = sess.Signal(ssh.SIGTERM)
			}
			_ = sess.Close()
			return nil
		},
	}, nil
}

func openSSHBundleUpload(ctx context.Context, client *ssh.Client, hashTool, remoteDir, conflictPolicy string) (io.WriteCloser, io.ReadCloser, func() error, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, nil, err
	}
	if !isBatchableHashPath(remoteDir) {
		return nil, nil, nil, fmt.Errorf("remote directory %q is not bundleable", remoteDir)
	}
	pol := "overwrite"
	if conflictPolicy == "skip" {
		pol = "skip"
	}
	script, err := BundleUploadCommand(hashTool)
	if err != nil {
		return nil, nil, nil, err
	}
	sess, err := client.NewSession()
	if err != nil {
		return nil, nil, nil, err
	}
	stdin, err := sess.StdinPipe()
	if err != nil {
		_ = sess.Close()
		return nil, nil, nil, err
	}
	stdout, err := sess.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		_ = sess.Close()
		return nil, nil, nil, err
	}
	if err := sess.Start(script); err != nil {
		_ = stdin.Close()
		_ = sess.Close()
		return nil, nil, nil, err
	}

	header := remoteDir + "\n" + randomBundleID() + "\n" + pol + "\n"
	if _, err := io.WriteString(stdin, header); err != nil {
		_ = stdin.Close()
		_ = sess.Close()
		return nil, nil, nil, err
	}

	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = stdin.Close()
			_ = sess.Signal(ssh.SIGTERM)
			_ = sess.Close()
		case <-done:
		}
	}()

	var waitOnce sync.Once
	var waitErr error
	waitFn := func() error {
		waitOnce.Do(func() {
			defer close(done)
			waitErr = sess.Wait()
			_ = sess.Close()
		})
		return waitErr
	}
	outCloser := &bundleStreamCloser{
		Reader: stdout,
		closeFn: func() error {
			return waitFn()
		},
	}
	return stdin, outCloser, waitFn, nil
}
