package sshpool

import (
	"bufio"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

const (
	remoteHashMaxBatch      = 32
	remoteHashIdleTimeout   = 20 * time.Second
	remoteHashBurstWindow   = 500 * time.Millisecond
	remoteHashCoalesceDelay = 3 * time.Millisecond
)

type hashResult struct {
	digest string
	err    error
}

type hashJob struct {
	path string
	ctx  context.Context
	res  chan hashResult
}

// hashShellConn abstracts a long-lived remote shell process so the batcher can
// be driven by either an *ssh.Session in production or a local pipe in tests.
type hashShellConn struct {
	stdin  io.WriteCloser
	stdout io.Reader
	close  func()
}

// remoteHashBatcher multiplexes concurrent RemoteFullHash requests over a single
// lazily-started persistent SSH Exec session and invokes sha256sum/shasum on
// batches of queued paths in one process, avoiding per-file SSH channel opens
// and shell forks while respecting OpenSSH MaxSessions.
type remoteHashBatcher struct {
	tool       string
	startShell func() (*hashShellConn, error)
	fallback   func(ctx context.Context, path string) (string, error)

	mu        sync.Mutex
	pending   []*hashJob
	wake      chan struct{}
	running   bool
	closed    bool
	closeCh   chan struct{}
	shellMu   sync.Mutex
	shell     *hashShellConn
	nextBatch uint64
}

func newRemoteHashBatcher(client *ssh.Client, tool string) *remoteHashBatcher {
	return newRemoteHashBatcherWithFuncs(
		tool,
		func() (*hashShellConn, error) {
			return openSSHHashShell(client, tool)
		},
		func(ctx context.Context, remotePath string) (string, error) {
			return runRemoteSHA256(ctx, client, tool, remotePath)
		},
	)
}

func newRemoteHashBatcherWithFuncs(
	tool string,
	startShell func() (*hashShellConn, error),
	fallback func(ctx context.Context, path string) (string, error),
) *remoteHashBatcher {
	return &remoteHashBatcher{
		tool:       tool,
		startShell: startShell,
		fallback:   fallback,
		wake:       make(chan struct{}, 1),
		closeCh:    make(chan struct{}),
	}
}

func batchShellCommand(tool string) (string, error) {
	var cmd string
	switch tool {
	case "sha256sum":
		cmd = `sha256sum "$@" 2>/dev/null`
	case "shasum":
		cmd = `shasum -a 256 "$@" 2>/dev/null`
	default:
		return "", fmt.Errorf("batch hashing unsupported for tool %q", tool)
	}
	// Each request header is "<batchID> <count>\n" followed by <count> raw paths.
	// Only absolute paths without newlines, backslashes, or NUL bytes enter this
	// path; POSIX quoted "$@" passes spaces, quotes, and Unicode verbatim.
	return `/bin/sh -c 'while read -r id n; do set --; i=0; while [ "$i" -lt "$n" ]; do IFS= read -r p || exit 0; set -- "$@" "$p"; i=$((i+1)); done; ` + cmd + `; printf "END %s\n" "$id"; done'`, nil
}

func openSSHHashShell(client *ssh.Client, tool string) (*hashShellConn, error) {
	script, err := batchShellCommand(tool)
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
	var closeOnce sync.Once
	return &hashShellConn{
		stdin:  stdin,
		stdout: stdout,
		close: func() {
			closeOnce.Do(func() {
				_ = stdin.Close()
				_ = sess.Signal(ssh.SIGTERM)
				_ = sess.Close()
			})
		},
	}, nil
}

func isBatchableHashPath(p string) bool {
	if len(p) == 0 || len(p) > 4096 || p[0] != '/' {
		return false
	}
	return !strings.ContainsAny(p, "\n\r\\\x00")
}

func parseBatchHashLine(line string) (digest, filePath string, ok bool) {
	// Standard GNU sha256sum and Perl shasum format: "<64-hex>  <path>" or "<64-hex> *<path>".
	if len(line) < 67 || line[64] != ' ' || (line[65] != ' ' && line[65] != '*') {
		return "", "", false
	}
	hexPart := line[:64]
	if _, err := hex.DecodeString(hexPart); err != nil {
		return "", "", false
	}
	return strings.ToLower(hexPart), line[66:], true
}

func (b *remoteHashBatcher) Hash(ctx context.Context, remotePath string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if (b.tool != "sha256sum" && b.tool != "shasum") || !isBatchableHashPath(remotePath) {
		return b.fallback(ctx, remotePath)
	}

	job := &hashJob{
		path: remotePath,
		ctx:  ctx,
		res:  make(chan hashResult, 1),
	}

	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return "", io.ErrClosedPipe
	}
	b.pending = append(b.pending, job)
	if !b.running {
		b.running = true
		go b.runLoop()
	}
	select {
	case b.wake <- struct{}{}:
	default:
	}
	b.mu.Unlock()

	select {
	case r := <-job.res:
		return r.digest, r.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func (b *remoteHashBatcher) Close() {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	b.closed = true
	close(b.closeCh)
	pending := b.pending
	b.pending = nil
	b.mu.Unlock()

	b.closeShell()
	for _, job := range pending {
		job.res <- hashResult{err: io.ErrClosedPipe}
	}
}

func (b *remoteHashBatcher) closeShell() {
	b.shellMu.Lock()
	sh := b.shell
	b.shell = nil
	b.shellMu.Unlock()
	if sh != nil && sh.close != nil {
		sh.close()
	}
}

func (b *remoteHashBatcher) closeShellIf(target *hashShellConn) {
	b.shellMu.Lock()
	if b.shell != target {
		b.shellMu.Unlock()
		return
	}
	b.shell = nil
	b.shellMu.Unlock()
	if target != nil && target.close != nil {
		target.close()
	}
}

func (b *remoteHashBatcher) runLoop() {
	defer func() {
		b.closeShell()
		b.mu.Lock()
		b.running = false
		hasMore := !b.closed && len(b.pending) > 0
		if hasMore {
			b.running = true
		}
		b.mu.Unlock()
		if hasMore {
			go b.runLoop()
		}
	}()

	var lastBatchEnd time.Time
	var reader *bufio.Reader
	var readerShell *hashShellConn
	idle := time.NewTimer(remoteHashIdleTimeout)
	defer idle.Stop()

	for {
		batch := b.drainBatch(lastBatchEnd)
		if len(batch) == 0 {
			if !idle.Stop() {
				select {
				case <-idle.C:
				default:
				}
			}
			idle.Reset(remoteHashIdleTimeout)
			select {
			case <-b.wake:
				continue
			case <-b.closeCh:
				return
			case <-idle.C:
				b.mu.Lock()
				empty := len(b.pending) == 0
				b.mu.Unlock()
				if empty {
					return
				}
				continue
			}
		}

		b.execBatch(batch, &reader, &readerShell)
		lastBatchEnd = time.Now()
	}
}

func (b *remoteHashBatcher) drainBatch(lastBatchEnd time.Time) []*hashJob {
	b.mu.Lock()
	if len(b.pending) == 0 {
		b.mu.Unlock()
		return nil
	}
	// During an active multi-file burst, wait a tiny slice when only a few
	// requests have landed so sibling workers coalesce into one sha256sum call.
	// Single isolated hash calls (idle > 500ms) dispatch with zero added delay.
	needCoalesce := !lastBatchEnd.IsZero() &&
		time.Since(lastBatchEnd) < remoteHashBurstWindow &&
		len(b.pending) < remoteHashMaxBatch
	b.mu.Unlock()

	if needCoalesce {
		timer := time.NewTimer(remoteHashCoalesceDelay)
		select {
		case <-timer.C:
		case <-b.closeCh:
			timer.Stop()
		}
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.pending) == 0 {
		return nil
	}
	batch := make([]*hashJob, 0, min(len(b.pending), remoteHashMaxBatch))
	idx := 0
	for idx < len(b.pending) && len(batch) < remoteHashMaxBatch {
		job := b.pending[idx]
		idx++
		if job.ctx.Err() != nil {
			continue
		}
		batch = append(batch, job)
	}
	b.pending = b.pending[idx:]
	if len(b.pending) == 0 {
		b.pending = nil
	}
	return batch
}

func (b *remoteHashBatcher) execBatch(batch []*hashJob, reader **bufio.Reader, readerShell **hashShellConn) {
	// Deduplicate paths within the same batch while keeping all waiting jobs.
	uniquePaths := make([]string, 0, len(batch))
	jobsByPath := make(map[string][]*hashJob, len(batch))
	for _, job := range batch {
		if _, exists := jobsByPath[job.path]; !exists {
			uniquePaths = append(uniquePaths, job.path)
		}
		jobsByPath[job.path] = append(jobsByPath[job.path], job)
	}

	sh, err := b.ensureShell()
	if err != nil {
		b.fallbackJobs(batch)
		return
	}
	if *readerShell != sh {
		*reader = bufio.NewReaderSize(sh.stdout, 64*1024)
		*readerShell = sh
	}

	// Abort the persistent shell if EVERY job in this batch is canceled while
	// running (e.g., user canceled a task hashing a huge file on the server).
	batchDone := make(chan struct{})
	go func() {
		for _, job := range batch {
			select {
			case <-batchDone:
				return
			case <-job.ctx.Done():
			}
		}
		select {
		case <-batchDone:
		default:
			b.closeShellIf(sh)
		}
	}()

	b.nextBatch++
	batchID := b.nextBatch
	var req strings.Builder
	fmt.Fprintf(&req, "%d %d\n", batchID, len(uniquePaths))
	for _, p := range uniquePaths {
		req.WriteString(p)
		req.WriteByte('\n')
	}

	if _, err := io.WriteString(sh.stdin, req.String()); err != nil {
		close(batchDone)
		b.closeShell()
		*reader = nil
		*readerShell = nil
		b.fallbackJobs(batch)
		return
	}

	sentinel := fmt.Sprintf("END %d", batchID)
	digests := make(map[string]string, len(uniquePaths))
	var readErr error
	for {
		line, err := (*reader).ReadString('\n')
		trimmed := strings.TrimRight(line, "\r\n")
		if trimmed == sentinel {
			break
		}
		if trimmed != "" {
			if digest, filePath, ok := parseBatchHashLine(trimmed); ok {
				digests[filePath] = digest
			}
		}
		if err != nil {
			readErr = err
			break
		}
	}
	close(batchDone)

	if readErr != nil {
		b.closeShell()
		*reader = nil
		*readerShell = nil
		// Deliver any digests already parsed before the break, and fall back for the rest.
		var remaining []*hashJob
		for _, p := range uniquePaths {
			if digest, ok := digests[p]; ok {
				for _, job := range jobsByPath[p] {
					job.res <- hashResult{digest: digest}
				}
			} else {
				remaining = append(remaining, jobsByPath[p]...)
			}
		}
		if len(remaining) > 0 {
			b.fallbackJobs(remaining)
		}
		return
	}

	var missing []*hashJob
	for _, p := range uniquePaths {
		if digest, ok := digests[p]; ok {
			for _, job := range jobsByPath[p] {
				job.res <- hashResult{digest: digest}
			}
		} else {
			missing = append(missing, jobsByPath[p]...)
		}
	}
	if len(missing) > 0 {
		// Fall back individually for any path absent from batch output to surface
		// exact errors or handle non-standard hash output formatting safely.
		b.fallbackJobs(missing)
	}
}

func (b *remoteHashBatcher) ensureShell() (*hashShellConn, error) {
	b.shellMu.Lock()
	if b.shell != nil {
		sh := b.shell
		b.shellMu.Unlock()
		return sh, nil
	}
	b.shellMu.Unlock()

	b.mu.Lock()
	closed := b.closed
	b.mu.Unlock()
	if closed {
		return nil, io.ErrClosedPipe
	}

	sh, err := b.startShell()
	if err != nil {
		return nil, err
	}

	b.shellMu.Lock()
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		b.shellMu.Unlock()
		if sh.close != nil {
			sh.close()
		}
		return nil, io.ErrClosedPipe
	}
	b.mu.Unlock()
	b.shell = sh
	b.shellMu.Unlock()
	return sh, nil
}

func (b *remoteHashBatcher) isClosed() bool {
	b.mu.Lock()
	closed := b.closed
	b.mu.Unlock()
	return closed
}

func (b *remoteHashBatcher) fallbackJobs(jobs []*hashJob) {
	for _, job := range jobs {
		if err := job.ctx.Err(); err != nil {
			job.res <- hashResult{err: err}
			continue
		}
		if b.isClosed() {
			job.res <- hashResult{err: io.ErrClosedPipe}
			continue
		}
		digest, err := b.fallback(job.ctx, job.path)
		if err == nil && digest == "" {
			err = errors.New("empty remote sha256 digest")
		}
		job.res <- hashResult{digest: digest, err: err}
	}
}
