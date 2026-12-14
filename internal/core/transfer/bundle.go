package transfer

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"suox/internal/core/store"
	"suox/internal/core/vfs"
)

const (
	bundleSmallFileMaxBytes int64 = 256 * 1024
	bundleMinFiles                = 8
	bundleMaxFilesPerBatch        = 128
	bundleMaxBytesPerBatch  int64 = 16 * 1024 * 1024
	bundleMaxArgBytes             = 32 * 1024
	bundleStreamWorkers           = 2

	bundleHashBeginMarker = "SUOX-BUNDLE-HASH-BEGIN"
	bundleHashEndMarker   = "SUOX-BUNDLE-HASH-END"
)

type bundleDownloadSource interface {
	SupportsRemoteBundleDownload() bool
	OpenRemoteBundleDownload(ctx context.Context, remotePaths []string) (io.ReadCloser, error)
}

type bundleUploadTarget interface {
	SupportsRemoteBundleUpload() bool
	OpenRemoteBundleUpload(ctx context.Context, remoteDir, conflictPolicy string) (io.WriteCloser, io.ReadCloser, func() error, error)
}

func isBundleablePath(p string) bool {
	if len(p) == 0 || len(p) > 4096 || p[0] != '/' {
		return false
	}
	return !strings.ContainsAny(p, "\n\r\\\x00")
}

func isBundleableBaseName(name string) bool {
	if !safeEntryName(name) {
		return false
	}
	return !strings.ContainsAny(name, "\n\r\\\x00")
}

func parseBundleHashLine(line string) (digest, filePath string, ok bool) {
	if len(line) < 67 || line[64] != ' ' || (line[65] != ' ' && line[65] != '*') {
		return "", "", false
	}
	hexPart := line[:64]
	if _, err := hex.DecodeString(hexPart); err != nil {
		return "", "", false
	}
	return strings.ToLower(hexPart), line[66:], true
}

type bundleCommitCallback func(completed []store.TransferItem, totalDelta int64)

// tryRunSmallFileBundles accelerates directory copy tasks containing many small
// files (<= 256 KiB) over a streaming tar+sha256 SSH channel. It handles both
// downloads (regular + snapshot) and uploads, returning any remaining/unverified
// items for normal Plan A SFTP execution so a bundle failure never breaks a task.
func (q *Queue) tryRunSmallFileBundles(
	ctx context.Context,
	task store.TransferTask,
	items []store.TransferItem,
	agg *taskProgressAggregator,
	onBatchCommit bundleCommitCallback,
) ([]store.TransferItem, error) {
	if !task.IsDir || task.Kind != store.TaskCopy || q.engine.Faults != nil || len(items) < bundleMinFiles {
		return items, nil
	}
	srcEp, err := q.resolve(task.SrcEndpoint)
	if err != nil {
		return items, nil
	}
	dstEp, err := q.resolve(task.DstEndpoint)
	if err != nil {
		return items, nil
	}

	if srcEp.FS.Kind() == vfs.EndpointSFTP && dstEp.FS.Kind() == vfs.EndpointLocal {
		if src, ok := srcEp.FS.(bundleDownloadSource); ok && src.SupportsRemoteBundleDownload() {
			return q.runSmallFileBundleDownloads(ctx, task, src, dstEp.FS, items, agg, onBatchCommit)
		}
	}
	if !task.SnapshotDownload && srcEp.FS.Kind() == vfs.EndpointLocal && dstEp.FS.Kind() == vfs.EndpointSFTP {
		if dst, ok := dstEp.FS.(bundleUploadTarget); ok && dst.SupportsRemoteBundleUpload() {
			return q.runSmallFileBundleUploads(ctx, task, srcEp.FS, dst, dstEp.FS, items, agg, onBatchCommit)
		}
	}
	return items, nil
}

func (q *Queue) runSmallFileBundleDownloads(
	ctx context.Context,
	task store.TransferTask,
	src bundleDownloadSource,
	dstFS vfs.FileSystem,
	items []store.TransferItem,
	agg *taskProgressAggregator,
	onBatchCommit bundleCommitCallback,
) ([]store.TransferItem, error) {
	var eligible []store.TransferItem
	var remaining []store.TransferItem
	for _, it := range items {
		if it.State == store.StatePending && it.CommittedOffset == 0 &&
			it.SourceSize >= 0 && it.SourceSize <= bundleSmallFileMaxBytes &&
			isBundleablePath(it.SrcPath) {
			eligible = append(eligible, it)
		} else {
			remaining = append(remaining, it)
		}
	}
	if len(eligible) < bundleMinFiles {
		return items, nil
	}

	// Pre-skip existing targets locally under ConflictSkip to avoid sending them over SSH at all.
	var skippedItems []store.TransferItem
	var toFetch []store.TransferItem
	for _, it := range eligible {
		if it.ConflictPolicy == store.ConflictSkip {
			if _, err := os.Lstat(it.DstPath); err == nil {
				it.Skipped = true
				it.State = store.StateDone
				it.ErrorMsg = "target already exists; skipped"
				skippedItems = append(skippedItems, it)
				if agg != nil {
					agg.FinishItem(it.ID, it.SourceSize, true, it.RouteMode)
				}
				continue
			}
		}
		toFetch = append(toFetch, it)
	}
	if len(skippedItems) > 0 && onBatchCommit != nil {
		onBatchCommit(skippedItems, 0)
	}
	if len(toFetch) < bundleMinFiles {
		remaining = append(remaining, toFetch...)
		return remaining, nil
	}

	// Partition into bounded batches respecting count, byte size, and POSIX arg length.
	var batches [][]store.TransferItem
	var cur []store.TransferItem
	var curBytes int64
	curArgBytes := 0
	flushBatch := func() {
		if len(cur) > 0 {
			batches = append(batches, cur)
			cur = nil
			curBytes = 0
			curArgBytes = 0
		}
	}
	for _, it := range toFetch {
		addArg := len(it.SrcPath) + 1
		if len(cur) > 0 && (len(cur) >= bundleMaxFilesPerBatch ||
			curBytes+it.SourceSize > bundleMaxBytesPerBatch ||
			curArgBytes+addArg > bundleMaxArgBytes) {
			flushBatch()
		}
		cur = append(cur, it)
		curBytes += it.SourceSize
		curArgBytes += addArg
	}
	flushBatch()

	workers := min(bundleStreamWorkers, len(batches))
	batchCh := make(chan []store.TransferItem, len(batches))
	for _, b := range batches {
		batchCh <- b
	}
	close(batchCh)

	var mu sync.Mutex
	var fallback []store.TransferItem
	var cancelErr error
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for batch := range batchCh {
				if err := ctx.Err(); err != nil {
					mu.Lock()
					if cancelErr == nil {
						cancelErr = err
					}
					mu.Unlock()
					return
				}
				fb, err := q.executeBundleDownloadBatch(ctx, task, src, dstFS, batch, agg, onBatchCommit)
				mu.Lock()
				if err != nil {
					if cancelErr == nil {
						cancelErr = err
					}
					mu.Unlock()
					return
				}
				if len(fb) > 0 {
					fallback = append(fallback, fb...)
				}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()

	if cancelErr != nil {
		return nil, cancelErr
	}
	remaining = append(remaining, fallback...)
	return remaining, nil
}

type stagedBundleDownload struct {
	item        store.TransferItem
	stagePath   string
	size        int64
	localDigest string
	origSize    int64
}

func (q *Queue) executeBundleDownloadBatch(
	ctx context.Context,
	task store.TransferTask,
	src bundleDownloadSource,
	dstFS vfs.FileSystem,
	batch []store.TransferItem,
	agg *taskProgressAggregator,
	onBatchCommit bundleCommitCallback,
) ([]store.TransferItem, error) {
	paths := make([]string, len(batch))
	itemsBySrc := make(map[string]store.TransferItem, len(batch))
	for i, it := range batch {
		clean := path.Clean(it.SrcPath)
		paths[i] = clean
		itemsBySrc[clean] = it
	}

	rc, err := src.OpenRemoteBundleDownload(ctx, paths)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return batch, nil
	}
	defer rc.Close()

	br := bufio.NewReaderSize(rc, 256*1024)
	tr := tar.NewReader(br)

	staged := make(map[string]*stagedBundleDownload, len(batch))
	defer func() {
		for _, s := range staged {
			if s.stagePath != "" {
				_ = os.Remove(s.stagePath)
			}
			if agg != nil {
				agg.ClearItem(s.item.ID)
			}
		}
	}()

	copyBuf := make([]byte, 64*1024)
	tarOK := true
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			tarOK = false
			break
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeRegA {
			continue
		}
		cleanName := "/" + strings.TrimPrefix(path.Clean(hdr.Name), "/")
		it, ok := itemsBySrc[cleanName]
		if !ok {
			continue
		}
		if _, dup := staged[cleanName]; dup {
			continue
		}
		if hdr.Size < 0 || hdr.Size > bundleMaxBytesPerBatch {
			continue
		}
		if !task.SnapshotDownload && hdr.Size != it.SourceSize {
			continue
		}

		parent := dstFS.Dir(it.DstPath)
		if !isCreatedDir(ctx, dstFS.CleanPath(parent)) {
			if err := os.MkdirAll(parent, 0o755); err != nil {
				continue
			}
		}
		stagePath := dstFS.Join(parent, dstFS.Base(it.DstPath)+".tuu-part."+it.ID)
		_ = os.Remove(stagePath)
		perm := os.FileMode(hdr.Mode).Perm()
		if perm == 0 {
			perm = 0o644
		}
		f, err := os.OpenFile(stagePath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
		if err != nil {
			continue
		}
		hasher := sha256.New()
		mw := io.MultiWriter(f, hasher)
		written, copyErr := io.CopyBuffer(mw, tr, copyBuf)
		closeErr := f.Close()
		if copyErr != nil || closeErr != nil || written != hdr.Size {
			_ = os.Remove(stagePath)
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if copyErr != nil {
				tarOK = false
				break
			}
			continue
		}
		if agg != nil {
			agg.UpdateItem(it.ID, written, it.RouteMode, store.StateTransferring)
		}
		staged[cleanName] = &stagedBundleDownload{
			item:        it,
			stagePath:   stagePath,
			size:        written,
			localDigest: hex.EncodeToString(hasher.Sum(nil)),
			origSize:    it.SourceSize,
		}
	}

	if !tarOK || len(staged) == 0 {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return batch, nil
	}

	// Scan past trailing tar zero-block padding to the appended SHA-256 section.
	remoteDigests := make(map[string]string, len(staged))
	inHashes := false
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		line, rerr := br.ReadString('\n')
		cleaned := strings.Trim(line, "\x00\r\n")
		if !inHashes {
			if cleaned == bundleHashBeginMarker || strings.HasSuffix(cleaned, bundleHashBeginMarker) {
				inHashes = true
			}
		} else {
			if cleaned == bundleHashEndMarker {
				break
			}
			if digest, filePath, ok := parseBundleHashLine(cleaned); ok {
				remoteDigests[path.Clean(filePath)] = digest
			}
		}
		if rerr != nil {
			break
		}
	}

	if ctx.Err() != nil {
		return nil, ctx.Err()
	}

	var completed []store.TransferItem
	var fallback []store.TransferItem
	var totalDelta int64

	for _, it := range batch {
		clean := path.Clean(it.SrcPath)
		s, ok := staged[clean]
		if !ok {
			fallback = append(fallback, it)
			continue
		}
		remoteDigest, hasHash := remoteDigests[clean]
		if !hasHash || remoteDigest != s.localDigest {
			// File changed mid-read or hash missing: delete stage and fall back individually.
			_ = os.Remove(s.stagePath)
			s.stagePath = ""
			if agg != nil {
				agg.ClearItem(it.ID)
			}
			fallback = append(fallback, it)
			continue
		}

		pubItem := s.item
		pubItem.StagePath = s.stagePath
		pubItem.SourceSize = s.size
		pubItem.CommittedOffset = s.size
		pubItem.VerifyMode = store.VerifyFullSHA256
		pubItem.ExpectedDigest = s.localDigest
		pubItem.ErrorMsg = ""

		skipped, pubErr := q.publishLocalBundledFile(ctx, dstFS, &pubItem)
		if pubErr != nil {
			_ = os.Remove(s.stagePath)
			s.stagePath = ""
			if agg != nil {
				agg.ClearItem(it.ID)
			}
			fallback = append(fallback, it)
			continue
		}
		s.stagePath = "" // Published or removed cleanly; prevent defer removal.
		pubItem.Skipped = skipped
		pubItem.State = store.StateDone
		if skipped {
			pubItem.ErrorMsg = "target already exists; skipped"
		}
		completed = append(completed, pubItem)
		if task.SnapshotDownload && s.size != s.origSize {
			delta := s.size - s.origSize
			totalDelta += delta
			if agg != nil {
				agg.AdjustTotal(delta)
			}
		}
		if agg != nil {
			agg.FinishItem(pubItem.ID, pubItem.SourceSize, pubItem.Skipped, pubItem.RouteMode)
		}
	}

	if len(completed) > 0 && onBatchCommit != nil {
		onBatchCommit(completed, totalDelta)
	}
	return fallback, nil
}

func (q *Queue) publishLocalBundledFile(ctx context.Context, dstFS vfs.FileSystem, item *store.TransferItem) (skipped bool, err error) {
	switch item.ConflictPolicy {
	case store.ConflictSkip:
		if err := dstFS.RenameNoReplace(ctx, item.StagePath, item.DstPath); err != nil {
			if errors.Is(err, vfs.ErrAlreadyExists) {
				_ = os.Remove(item.StagePath)
				return true, nil
			}
			return false, err
		}
		return false, nil
	case store.ConflictRename:
		for attempt := 0; attempt < 32; attempt++ {
			if _, stErr := os.Lstat(item.DstPath); stErr == nil {
				item.DstPath = q.engine.findAvailableName(ctx, dstFS, item.DstPath)
			}
			err := dstFS.RenameNoReplace(ctx, item.StagePath, item.DstPath)
			if err == nil {
				return false, nil
			}
			if errors.Is(err, vfs.ErrAlreadyExists) {
				item.DstPath = q.engine.findAvailableName(ctx, dstFS, item.DstPath)
				continue
			}
			return false, err
		}
		return false, errors.New("exceeded rename attempts")
	default:
		if err := dstFS.AtomicReplace(ctx, item.StagePath, item.DstPath); err != nil {
			return false, err
		}
		return false, nil
	}
}

func (q *Queue) runSmallFileBundleUploads(
	ctx context.Context,
	task store.TransferTask,
	srcFS vfs.FileSystem,
	dst bundleUploadTarget,
	dstFS vfs.FileSystem,
	items []store.TransferItem,
	agg *taskProgressAggregator,
	onBatchCommit bundleCommitCallback,
) ([]store.TransferItem, error) {
	type dirKey struct {
		dir    string
		policy store.ConflictPolicy
	}
	groups := make(map[dirKey][]store.TransferItem)
	var groupOrder []dirKey
	var remaining []store.TransferItem

	for _, it := range items {
		if it.State != store.StatePending || it.CommittedOffset != 0 ||
			it.SourceSize < 0 || it.SourceSize > bundleSmallFileMaxBytes ||
			(it.ConflictPolicy != store.ConflictOverwrite &&
				it.ConflictPolicy != store.ConflictResume &&
				it.ConflictPolicy != store.ConflictSkip) {
			remaining = append(remaining, it)
			continue
		}
		dstDir := dstFS.CleanPath(dstFS.Dir(it.DstPath))
		dstBase := dstFS.Base(it.DstPath)
		if !isBundleablePath(dstDir) || !isBundleableBaseName(dstBase) {
			remaining = append(remaining, it)
			continue
		}
		key := dirKey{dir: dstDir, policy: it.ConflictPolicy}
		if _, exists := groups[key]; !exists {
			groupOrder = append(groupOrder, key)
		}
		groups[key] = append(groups[key], it)
	}

	type uploadBatch struct {
		dir    string
		policy store.ConflictPolicy
		items  []store.TransferItem
	}
	var batches []uploadBatch
	for _, key := range groupOrder {
		grp := groups[key]
		if len(grp) < bundleMinFiles {
			remaining = append(remaining, grp...)
			continue
		}
		var cur []store.TransferItem
		var curBytes int64
		for _, it := range grp {
			if len(cur) > 0 && (len(cur) >= bundleMaxFilesPerBatch || curBytes+it.SourceSize > bundleMaxBytesPerBatch) {
				batches = append(batches, uploadBatch{dir: key.dir, policy: key.policy, items: cur})
				cur = nil
				curBytes = 0
			}
			cur = append(cur, it)
			curBytes += it.SourceSize
		}
		if len(cur) > 0 {
			batches = append(batches, uploadBatch{dir: key.dir, policy: key.policy, items: cur})
		}
	}
	if len(batches) == 0 {
		return items, nil
	}

	workers := min(bundleStreamWorkers, len(batches))
	batchCh := make(chan uploadBatch, len(batches))
	for _, b := range batches {
		batchCh <- b
	}
	close(batchCh)

	var mu sync.Mutex
	var fallback []store.TransferItem
	var cancelErr error
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for b := range batchCh {
				if err := ctx.Err(); err != nil {
					mu.Lock()
					if cancelErr == nil {
						cancelErr = err
					}
					mu.Unlock()
					return
				}
				fb, err := q.executeBundleUploadBatch(ctx, dst, dstFS, b.dir, b.policy, b.items, agg, onBatchCommit)
				mu.Lock()
				if err != nil {
					if cancelErr == nil {
						cancelErr = err
					}
					mu.Unlock()
					return
				}
				if len(fb) > 0 {
					fallback = append(fallback, fb...)
				}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()

	if cancelErr != nil {
		return nil, cancelErr
	}
	remaining = append(remaining, fallback...)
	return remaining, nil
}

type sentUploadEntry struct {
	item   store.TransferItem
	size   int64
	digest string
}

func (q *Queue) executeBundleUploadBatch(
	ctx context.Context,
	dst bundleUploadTarget,
	dstFS vfs.FileSystem,
	remoteDir string,
	policy store.ConflictPolicy,
	batch []store.TransferItem,
	agg *taskProgressAggregator,
	onBatchCommit bundleCommitCallback,
) ([]store.TransferItem, error) {
	polStr := "overwrite"
	if policy == store.ConflictSkip {
		polStr = "skip"
	}
	stdin, stdout, waitFn, err := dst.OpenRemoteBundleUpload(ctx, remoteDir, polStr)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return batch, nil
	}

	sent := make(map[int]sentUploadEntry, len(batch))
	var sentMu sync.Mutex
	writeDone := make(chan error, 1)
	go func() {
		defer stdin.Close()
		bw := bufio.NewWriterSize(stdin, 256*1024)
		tw := tar.NewWriter(bw)
		var manifest bytes.Buffer

		for idx, it := range batch {
			if ctx.Err() != nil {
				writeDone <- ctx.Err()
				return
			}
			beforeSt, err := os.Lstat(it.SrcPath)
			if err != nil || !beforeSt.Mode().IsRegular() || beforeSt.Size() > bundleSmallFileMaxBytes {
				continue
			}
			data, err := os.ReadFile(it.SrcPath)
			if err != nil || int64(len(data)) != beforeSt.Size() {
				continue
			}
			afterSt, err := os.Lstat(it.SrcPath)
			if err != nil || afterSt.Size() != beforeSt.Size() || afterSt.ModTime().UnixNano() != beforeSt.ModTime().UnixNano() {
				// File changed while reading; omit from bundle so single-file path handles it.
				continue
			}
			sum := sha256.Sum256(data)
			digest := hex.EncodeToString(sum[:])
			perm := beforeSt.Mode().Perm()
			if perm == 0 {
				perm = 0o644
			}
			idxStr := strconv.Itoa(idx)
			// Set ModTime explicitly: a zero value is encoded as epoch 0 and
			// `tar -x` would stamp every uploaded file with 1970-01-01.
			hdr := &tar.Header{
				Name:    idxStr,
				Mode:    int64(perm),
				Size:    int64(len(data)),
				ModTime: time.Now(),
			}
			if err := tw.WriteHeader(hdr); err != nil {
				writeDone <- err
				return
			}
			if len(data) > 0 {
				if _, err := tw.Write(data); err != nil {
					writeDone <- err
					return
				}
			}
			fmt.Fprintf(&manifest, "%d %s\n%s\n", idx, digest, dstFS.Base(it.DstPath))
			sentMu.Lock()
			sent[idx] = sentUploadEntry{item: it, size: int64(len(data)), digest: digest}
			sentMu.Unlock()
			if agg != nil {
				agg.UpdateItem(it.ID, int64(len(data)), it.RouteMode, store.StateTransferring)
			}
		}

		manifestBytes := manifest.Bytes()
		if err := tw.WriteHeader(&tar.Header{
			Name: "manifest",
			Mode: 0o600,
			Size: int64(len(manifestBytes)),
		}); err != nil {
			writeDone <- err
			return
		}
		if len(manifestBytes) > 0 {
			if _, err := tw.Write(manifestBytes); err != nil {
				writeDone <- err
				return
			}
		}
		if err := tw.Close(); err != nil {
			writeDone <- err
			return
		}
		writeDone <- bw.Flush()
	}()

	results := make(map[int]string, len(batch))
	scanner := bufio.NewScanner(stdout)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) == 2 {
			if idx, convErr := strconv.Atoi(fields[1]); convErr == nil {
				results[idx] = fields[0]
			}
		}
	}
	_ = stdout.Close()
	<-writeDone
	if waitFn != nil {
		_ = waitFn()
	}

	if ctx.Err() != nil {
		if agg != nil {
			for _, it := range batch {
				agg.ClearItem(it.ID)
			}
		}
		return nil, ctx.Err()
	}

	sentMu.Lock()
	defer sentMu.Unlock()

	var completed []store.TransferItem
	var fallback []store.TransferItem
	for idx, it := range batch {
		entry, wasSent := sent[idx]
		status := results[idx]
		if !wasSent || (status != "OK" && status != "SKIP") {
			if agg != nil {
				agg.ClearItem(it.ID)
			}
			fallback = append(fallback, it)
			continue
		}
		doneItem := entry.item
		doneItem.State = store.StateDone
		doneItem.ErrorMsg = ""
		if status == "SKIP" {
			doneItem.Skipped = true
			doneItem.ErrorMsg = "target already exists; skipped"
		} else {
			doneItem.SourceSize = entry.size
			doneItem.CommittedOffset = entry.size
			doneItem.VerifyMode = store.VerifyFullSHA256
			doneItem.ExpectedDigest = entry.digest
		}
		completed = append(completed, doneItem)
		if agg != nil {
			agg.FinishItem(doneItem.ID, doneItem.SourceSize, doneItem.Skipped, doneItem.RouteMode)
		}
	}

	if len(completed) > 0 && onBatchCommit != nil {
		onBatchCommit(completed, 0)
	}
	return fallback, nil
}
