package transfer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"suox/internal/core/store"
	"suox/internal/core/vfs"
)

// S2SProvider decouples Queue from live SSH sessions so Phase 2 routing and concurrency can be tested cleanly.
type S2SProvider interface {
	Probe(ctx context.Context, kind store.TaskKind, srcEndpoint, dstEndpoint string) S2SRouteDecision
	Open(ctx context.Context, kind store.TaskKind, taskID string, mode store.RouteMode, srcEndpoint, dstEndpoint string) (S2STransport, error)
}

const (
	defaultDirTransferWorkers    = 6
	smallFileDirTransferWorkers  = 16
	smallFileSizeThreshold       = 256 * 1024
	smallFileConcurrencyMinCount = 16
	sameServerCopyWorkers        = 4
	taskProgressEmitInterval     = 150 * time.Millisecond
	taskDBPersistInterval        = 250 * time.Millisecond
	itemBatchFlushCount          = 32
	DefaultS2SMaxConcurrent      = 4
	MaxS2SMaxConcurrent          = 8
)

type s2sWaiter struct {
	epA     string
	epB     string
	ch      chan struct{}
	granted bool
}

type progressAggregatorKey struct{}
type createdDirsKey struct{}
type itemBatcherKey struct{}
type asyncCloserKey struct{}

// createdDirSet records destination directories already ensured in Phase 1 of
// a directory transfer so file workers can skip redundant MkdirAll round-trips.
type createdDirSet map[string]struct{}

func withCreatedDirs(ctx context.Context, dirs createdDirSet) context.Context {
	if len(dirs) == 0 {
		return ctx
	}
	return context.WithValue(ctx, createdDirsKey{}, dirs)
}

func isCreatedDir(ctx context.Context, cleanDir string) bool {
	if ctx == nil || cleanDir == "" {
		return false
	}
	dirs, _ := ctx.Value(createdDirsKey{}).(createdDirSet)
	if len(dirs) == 0 {
		return false
	}
	_, ok := dirs[cleanDir]
	return ok
}

// itemBatchWriter coalesces completed small-file item updates inside a
// directory copy into batched SQLite transactions.
type itemBatchWriter struct {
	db      *store.DB
	mu      sync.Mutex
	pending []store.TransferItem
}

func newItemBatchWriter(db *store.DB) *itemBatchWriter {
	return &itemBatchWriter{db: db}
}

func withItemBatcher(ctx context.Context, b *itemBatchWriter) context.Context {
	if b == nil {
		return ctx
	}
	return context.WithValue(ctx, itemBatcherKey{}, b)
}

func itemBatcherFromContext(ctx context.Context) *itemBatchWriter {
	if ctx == nil {
		return nil
	}
	b, _ := ctx.Value(itemBatcherKey{}).(*itemBatchWriter)
	return b
}

func (b *itemBatchWriter) Add(item store.TransferItem) error {
	b.mu.Lock()
	b.pending = append(b.pending, item)
	if len(b.pending) < itemBatchFlushCount {
		b.mu.Unlock()
		return nil
	}
	batch := b.pending
	b.pending = nil
	b.mu.Unlock()
	return b.db.UpsertItemsBatch(batch)
}

func (b *itemBatchWriter) Flush() error {
	b.mu.Lock()
	batch := b.pending
	b.pending = nil
	b.mu.Unlock()
	if len(batch) == 0 {
		return nil
	}
	return b.db.UpsertItemsBatch(batch)
}

func (b *itemBatchWriter) FlushWithTask(task store.TransferTask) error {
	b.mu.Lock()
	batch := b.pending
	b.pending = nil
	b.mu.Unlock()
	if len(batch) == 0 {
		return b.db.UpdateTask(task)
	}
	return b.db.UpsertItemsAndTask(task, batch)
}

// asyncCloser lets directory workers close finished SFTP file handles without
// blocking on the SSH_FXP_CLOSE RTT, while ensuring every handle finishes
// closing before the task returns.
type asyncCloser struct {
	wg  sync.WaitGroup
	sem chan struct{}
}

func newAsyncCloser(limit int) *asyncCloser {
	if limit <= 0 {
		limit = 32
	}
	return &asyncCloser{sem: make(chan struct{}, limit)}
}

func withAsyncCloser(ctx context.Context, c *asyncCloser) context.Context {
	if c == nil {
		return ctx
	}
	return context.WithValue(ctx, asyncCloserKey{}, c)
}

func asyncCloseOrSync(ctx context.Context, closer io.Closer) {
	if closer == nil {
		return
	}
	if ctx != nil {
		if ac, ok := ctx.Value(asyncCloserKey{}).(*asyncCloser); ok && ac != nil {
			select {
			case ac.sem <- struct{}{}:
				ac.wg.Add(1)
				go func() {
					defer func() {
						<-ac.sem
						ac.wg.Done()
					}()
					_ = closer.Close()
				}()
				return
			default:
			}
		}
	}
	_ = closer.Close()
}

func (c *asyncCloser) Wait() {
	if c != nil {
		c.wg.Wait()
	}
}

// taskProgressAggregator combines concurrent per-file byte progress inside a
// directory transfer into monotonic task-level ProgressEvents and aggregate speed.
type taskProgressAggregator struct {
	mu               sync.Mutex
	taskID           string
	routeMode        store.RouteMode
	totalBytes       int64
	initialDoneBytes int64
	completedBytes   int64
	inFlight         map[string]int64
	startedAt        time.Time
	lastEmitAt       time.Time
	lastSpeedAt      time.Time
	lastSpeedBytes   int64
	lastBps          int64
	onEvent          func(ProgressEvent)
}

func newTaskProgressAggregator(taskID string, routeMode store.RouteMode, totalBytes, doneBytes int64, onEvent func(ProgressEvent)) *taskProgressAggregator {
	now := time.Now()
	return &taskProgressAggregator{
		taskID:           taskID,
		routeMode:        routeMode,
		totalBytes:       totalBytes,
		initialDoneBytes: doneBytes,
		completedBytes:   doneBytes,
		inFlight:         make(map[string]int64),
		startedAt:        now,
		lastSpeedAt:      now,
		lastSpeedBytes:   doneBytes,
		onEvent:          onEvent,
	}
}

func withProgressAggregator(ctx context.Context, agg *taskProgressAggregator) context.Context {
	if agg == nil {
		return ctx
	}
	return context.WithValue(ctx, progressAggregatorKey{}, agg)
}

func progressAggregatorFromContext(ctx context.Context) *taskProgressAggregator {
	if ctx == nil {
		return nil
	}
	agg, _ := ctx.Value(progressAggregatorKey{}).(*taskProgressAggregator)
	return agg
}

func (a *taskProgressAggregator) AdjustTotal(delta int64) {
	if delta == 0 {
		return
	}
	a.mu.Lock()
	a.totalBytes += delta
	if a.totalBytes < 0 {
		a.totalBytes = 0
	}
	a.mu.Unlock()
}

func (a *taskProgressAggregator) UpdateItem(itemID string, transferred int64, routeMode store.RouteMode, state store.ItemState) {
	a.mu.Lock()
	if transferred < 0 {
		transferred = 0
	}
	a.inFlight[itemID] = transferred
	if routeMode != "" {
		a.routeMode = routeMode
	}
	a.emitLocked(state, false)
	a.mu.Unlock()
}

func (a *taskProgressAggregator) ClearItem(itemID string) {
	a.mu.Lock()
	delete(a.inFlight, itemID)
	a.mu.Unlock()
}

func (a *taskProgressAggregator) FinishItem(itemID string, itemSize int64, skipped bool, routeMode store.RouteMode) {
	a.mu.Lock()
	delete(a.inFlight, itemID)
	if !skipped && itemSize > 0 {
		a.completedBytes += itemSize
	}
	if routeMode != "" {
		a.routeMode = routeMode
	}
	a.emitLocked(store.StateTransferring, false)
	a.mu.Unlock()
}

func (a *taskProgressAggregator) emitLocked(state store.ItemState, force bool) {
	if a.onEvent == nil {
		return
	}
	now := time.Now()
	if !force && !a.lastEmitAt.IsZero() && now.Sub(a.lastEmitAt) < taskProgressEmitInterval {
		return
	}
	current := a.completedBytes
	for _, b := range a.inFlight {
		current += b
	}
	if a.totalBytes > 0 && current > a.totalBytes {
		current = a.totalBytes
	}
	if elapsed := now.Sub(a.lastSpeedAt); elapsed >= 500*time.Millisecond {
		if current >= a.lastSpeedBytes {
			a.lastBps = int64(float64(current-a.lastSpeedBytes) / elapsed.Seconds())
		}
		a.lastSpeedBytes = current
		a.lastSpeedAt = now
	} else if a.lastBps == 0 && current > a.initialDoneBytes {
		if totalElapsed := now.Sub(a.startedAt).Seconds(); totalElapsed > 0 {
			a.lastBps = int64(float64(current-a.initialDoneBytes) / totalElapsed)
		}
	}
	a.lastEmitAt = now
	ev := ProgressEvent{
		TaskID:           a.taskID,
		State:            state,
		RouteMode:        a.routeMode,
		TransferredBytes: current,
		TotalBytes:       a.totalBytes,
		BytesPerSec:      a.lastBps,
	}
	a.onEvent(ev)
}

type Queue struct {
	db          *store.DB
	engine      *Engine
	resolve     FSResolver
	s2s         S2SProvider
	FileWorkers int

	mu               sync.Mutex
	cancels          map[string]context.CancelFunc
	starting         map[string]struct{}
	reasons          map[string]store.ItemState // StatePaused or StateCanceled
	doneChans        map[string]chan struct{}
	lastProgress     map[string]ProgressEvent
	autoResume       map[string]map[string]bool // endpointID -> set of taskIDs suspended on disconnect
	externalRunning  func() map[string]ProgressEvent
	s2sMaxConcurrent int
	s2sInFlight      map[string]int
	s2sWaiters       []*s2sWaiter
	onEvent          func(ProgressEvent)
}

func NewQueue(db *store.DB, resolve FSResolver, onEvent func(ProgressEvent)) *Queue {
	q := &Queue{
		db:               db,
		resolve:          resolve,
		cancels:          make(map[string]context.CancelFunc),
		starting:         make(map[string]struct{}),
		reasons:          make(map[string]store.ItemState),
		doneChans:        make(map[string]chan struct{}),
		lastProgress:     make(map[string]ProgressEvent),
		autoResume:       make(map[string]map[string]bool),
		s2sMaxConcurrent: DefaultS2SMaxConcurrent,
		s2sInFlight:      make(map[string]int),
	}
	dispatch := func(ev ProgressEvent) {
		q.recordProgress(ev)
		if onEvent != nil {
			onEvent(ev)
		}
	}
	q.onEvent = dispatch
	q.engine = NewEngine(db, resolve, dispatch)
	return q
}

// SetExternalRunningProvider registers a callback returning live tasks owned by
// other SuoX processes so startup reconciliation and auto-resume never pause or
// hijack tasks actively running in sibling windows.
func (q *Queue) SetExternalRunningProvider(fn func() map[string]ProgressEvent) {
	q.mu.Lock()
	q.externalRunning = fn
	q.mu.Unlock()
}

func (q *Queue) externalRunningTasks() map[string]ProgressEvent {
	q.mu.Lock()
	fn := q.externalRunning
	q.mu.Unlock()
	if fn == nil {
		return nil
	}
	return fn()
}

func (q *Queue) recordProgress(ev ProgressEvent) {
	if ev.TaskID == "" {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	_, running := q.cancels[ev.TaskID]
	_, starting := q.starting[ev.TaskID]
	if !running && !starting {
		return
	}
	if ev.State.IsTerminal() || ev.State == store.StatePaused || ev.State == store.StateFailed {
		delete(q.lastProgress, ev.TaskID)
		return
	}
	prev := q.lastProgress[ev.TaskID]
	if ev.RouteMode == "" {
		ev.RouteMode = prev.RouteMode
	}
	if ev.TotalBytes == 0 {
		ev.TotalBytes = prev.TotalBytes
	}
	q.lastProgress[ev.TaskID] = ev
}

// RunningSnapshots returns the latest progress snapshot for every task currently
// starting or actively running in this process.
func (q *Queue) RunningSnapshots() map[string]ProgressEvent {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.cancels) == 0 && len(q.starting) == 0 {
		return nil
	}
	out := make(map[string]ProgressEvent, len(q.cancels)+len(q.starting))
	for id := range q.starting {
		if ev, ok := q.lastProgress[id]; ok {
			out[id] = ev
		} else {
			out[id] = ProgressEvent{TaskID: id, State: store.StatePending}
		}
	}
	for id := range q.cancels {
		if ev, ok := q.lastProgress[id]; ok {
			out[id] = ev
		} else {
			out[id] = ProgressEvent{TaskID: id, State: store.StatePending}
		}
	}
	return out
}

func clampS2SMaxConcurrent(limit int) int {
	if limit <= 0 {
		return DefaultS2SMaxConcurrent
	}
	if limit > MaxS2SMaxConcurrent {
		return MaxS2SMaxConcurrent
	}
	return limit
}

// SetS2SMaxConcurrent configures the per-endpoint concurrency limit for S2S
// direct transfers and wakes any waiting S2S tasks that can now proceed.
func (q *Queue) SetS2SMaxConcurrent(limit int) {
	q.mu.Lock()
	q.s2sMaxConcurrent = clampS2SMaxConcurrent(limit)
	q.dispatchS2SWaitersLocked()
	q.mu.Unlock()
}

func (q *Queue) canGrantS2SLocked(epA, epB string) bool {
	limit := clampS2SMaxConcurrent(q.s2sMaxConcurrent)
	return q.s2sInFlight[epA] < limit && q.s2sInFlight[epB] < limit
}

func (q *Queue) claimS2SLocked(epA, epB string) {
	q.s2sInFlight[epA]++
	if epB != epA {
		q.s2sInFlight[epB]++
	}
}

func (q *Queue) releaseS2SLocked(epA, epB string) {
	q.s2sInFlight[epA]--
	if q.s2sInFlight[epA] <= 0 {
		delete(q.s2sInFlight, epA)
	}
	if epB != epA {
		q.s2sInFlight[epB]--
		if q.s2sInFlight[epB] <= 0 {
			delete(q.s2sInFlight, epB)
		}
	}
}

func (q *Queue) hasQueuedWaiterForLocked(epA, epB string) bool {
	for _, w := range q.s2sWaiters {
		if w.epA == epA || w.epA == epB || w.epB == epA || w.epB == epB {
			return true
		}
	}
	return false
}

func (q *Queue) dispatchS2SWaitersLocked() {
	if len(q.s2sWaiters) == 0 {
		return
	}
	kept := q.s2sWaiters[:0]
	for _, w := range q.s2sWaiters {
		if q.canGrantS2SLocked(w.epA, w.epB) {
			q.claimS2SLocked(w.epA, w.epB)
			w.granted = true
			close(w.ch)
			continue
		}
		kept = append(kept, w)
	}
	q.s2sWaiters = kept
}

func (q *Queue) makeS2SRelease(epA, epB string) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			q.mu.Lock()
			q.releaseS2SLocked(epA, epB)
			q.dispatchS2SWaitersLocked()
			q.mu.Unlock()
		})
	}
}

// acquireS2SSlot waits in FIFO order until both endpoints are below the S2S
// concurrency cap (or ctx is canceled). If the task must wait, onWait is called
// before blocking so the UI can display the pending state.
func (q *Queue) acquireS2SSlot(ctx context.Context, epA, epB string, onWait func()) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	q.mu.Lock()
	if !q.hasQueuedWaiterForLocked(epA, epB) && q.canGrantS2SLocked(epA, epB) {
		q.claimS2SLocked(epA, epB)
		q.mu.Unlock()
		return q.makeS2SRelease(epA, epB), nil
	}
	w := &s2sWaiter{epA: epA, epB: epB, ch: make(chan struct{})}
	q.s2sWaiters = append(q.s2sWaiters, w)
	q.mu.Unlock()

	if onWait != nil {
		onWait()
	}

	select {
	case <-w.ch:
		return q.makeS2SRelease(epA, epB), nil
	case <-ctx.Done():
		q.mu.Lock()
		if w.granted {
			q.releaseS2SLocked(epA, epB)
			q.dispatchS2SWaitersLocked()
			q.mu.Unlock()
			return nil, ctx.Err()
		}
		for i, cur := range q.s2sWaiters {
			if cur == w {
				q.s2sWaiters = append(q.s2sWaiters[:i], q.s2sWaiters[i+1:]...)
				break
			}
		}
		q.mu.Unlock()
		return nil, ctx.Err()
	}
}

func (q *Queue) IsRunning(taskID string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if _, ok := q.cancels[taskID]; ok {
		return true
	}
	_, ok := q.starting[taskID]
	return ok
}

// ReconcileStaleTasksOnStartup transitions any persisted in-flight transfer_tasks rows (e.g. "transferring")
// with no active worker goroutine in this or any live sibling window to "paused" so the UI immediately
// offers a direct Resume action, while preserving transfer_items states for exact crash-window recovery.
func (q *Queue) ReconcileStaleTasksOnStartup() error {
	tasks, err := q.db.ListTasks()
	if err != nil {
		return err
	}
	var candidates []store.TransferTask
	for _, t := range tasks {
		if t.State.IsTerminal() || t.State == store.StatePaused || t.State == store.StateFailed {
			continue
		}
		if q.IsRunning(t.ID) {
			continue
		}
		candidates = append(candidates, t)
	}
	if len(candidates) == 0 {
		return nil
	}
	externalRunning := q.externalRunningTasks()
	for _, t := range candidates {
		if q.IsRunning(t.ID) {
			continue
		}
		if _, activeElsewhere := externalRunning[t.ID]; activeElsewhere {
			continue
		}
		errMsg := t.ErrorMsg
		if errMsg == "" {
			errMsg = "Interrupted on previous exit; click Resume to continue from checkpoint"
		}
		if _, err := q.db.ReconcileTaskToPaused(t.ID, t.State, t.UpdatedAt, errMsg); err != nil {
			return err
		}
	}
	return nil
}

// CancelAllForShutdown signals all locally running tasks to pause and returns
// their completion channels so shutdown can wait for checkpoint persistence.
func (q *Queue) CancelAllForShutdown() []chan struct{} {
	q.mu.Lock()
	cancels := make([]context.CancelFunc, 0, len(q.cancels))
	doneChans := make([]chan struct{}, 0, len(q.doneChans))
	for id, cancel := range q.cancels {
		if q.reasons[id] != store.StateCanceled {
			q.reasons[id] = store.StatePaused
		}
		cancels = append(cancels, cancel)
		if ch := q.doneChans[id]; ch != nil {
			doneChans = append(doneChans, ch)
		}
	}
	q.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
	return doneChans
}

// WaitDoneChannels waits until every channel in chans closes or timeout elapses.
func WaitDoneChannels(chans []chan struct{}, timeout time.Duration) bool {
	if len(chans) == 0 {
		return true
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for _, ch := range chans {
		select {
		case <-ch:
		case <-timer.C:
			return false
		}
	}
	return true
}

// SuspendTasksForEndpoint pauses running tasks referencing endpointID when a connection drops
// and marks them for automatic resume upon reconnection.
func (q *Queue) SuspendTasksForEndpoint(endpointID string) {
	tasks, err := q.db.ListTasks()
	if err != nil {
		return
	}
	for _, t := range tasks {
		if t.SrcEndpoint != endpointID && t.DstEndpoint != endpointID {
			continue
		}
		if q.IsRunning(t.ID) {
			q.mu.Lock()
			if q.autoResume[endpointID] == nil {
				q.autoResume[endpointID] = make(map[string]bool)
			}
			q.autoResume[endpointID][t.ID] = true
			q.mu.Unlock()
			_ = q.PauseTask(t.ID)
		}
	}
}

// ResumeTasksForEndpoint resumes tasks suspended due to disconnect (plus any network-interrupted
// non-terminal tasks for that endpoint that are not running) once the SSH session reconnects.
func (q *Queue) ResumeTasksForEndpoint(endpointID string) int {
	q.mu.Lock()
	toResume := make(map[string]bool)
	for id := range q.autoResume[endpointID] {
		toResume[id] = true
	}
	delete(q.autoResume, endpointID)
	q.mu.Unlock()

	// Also pick up stale non-terminal tasks left in active state (e.g. transferring) for this endpoint,
	// skipping any task actively owned by another live SuoX window.
	if tasks, err := q.db.ListTasks(); err == nil {
		var candidates []string
		for _, t := range tasks {
			if t.SrcEndpoint != endpointID && t.DstEndpoint != endpointID {
				continue
			}
			if !t.State.IsTerminal() && t.State != store.StatePaused && !q.IsRunning(t.ID) {
				candidates = append(candidates, t.ID)
			}
		}
		if len(candidates) > 0 {
			externalRunning := q.externalRunningTasks()
			for _, id := range candidates {
				if _, activeElsewhere := externalRunning[id]; !activeElsewhere {
					toResume[id] = true
				}
			}
		}
	}

	resumed := 0
	for id := range toResume {
		if err := q.ResumeTask(id); err == nil {
			resumed++
		}
	}
	return resumed
}

func (q *Queue) SetS2SProvider(provider S2SProvider) {
	q.mu.Lock()
	q.s2s = provider
	q.mu.Unlock()
}

func (q *Queue) Engine() *Engine {
	return q.engine
}

type ServerToServerPolicy struct {
	Disabled      bool  `json:"disabled"`
	MinBytes      int64 `json:"minBytes"`
	MaxConcurrent int   `json:"maxConcurrent,omitempty"`
}

func (p ServerToServerPolicy) accepts(item store.TransferItem) bool {
	return !p.Disabled && !item.IsDir && (p.MinBytes <= 0 || item.SourceSize > p.MinBytes)
}

func isServerToServer(route store.RouteMode) bool {
	return route == store.RouteS2SPush || route == store.RouteS2SPull
}

type EnqueueRequest struct {
	Kind                   store.TaskKind       `json:"kind"`
	SrcEndpoint            string               `json:"srcEndpoint"`
	DstEndpoint            string               `json:"dstEndpoint"`
	SrcPath                string               `json:"srcPath"`
	DstDir                 string               `json:"dstDir"`
	ConflictPolicy         store.ConflictPolicy `json:"conflictPolicy"`
	SnapshotDownload       bool                 `json:"snapshotDownload"`
	PreferSnapshotDownload bool                 `json:"preferSnapshotDownload"`
	ServerToServer         ServerToServerPolicy `json:"serverToServer"`
}

func isSubPath(parent, child string) bool {
	if parent == "/" {
		return child != "/"
	}
	return strings.HasPrefix(child, parent+"/")
}

func (q *Queue) Enqueue(ctx context.Context, req EnqueueRequest) (store.TransferTask, error) {
	srcEp, err := q.resolve(req.SrcEndpoint)
	if err != nil {
		return store.TransferTask{}, err
	}
	dstEp, err := q.resolve(req.DstEndpoint)
	if err != nil {
		return store.TransferTask{}, err
	}

	srcStat, err := srcEp.FS.Stat(ctx, req.SrcPath)
	if err != nil {
		return store.TransferTask{}, fmt.Errorf("stat source: %w", err)
	}

	policy := req.ConflictPolicy
	if policy == "" {
		policy = store.ConflictResume
	}
	isDownload := req.Kind == store.TaskCopy && srcEp.FS.Kind() == vfs.EndpointSFTP && dstEp.FS.Kind() == vfs.EndpointLocal
	regularFile := os.FileMode(srcStat.Mode).IsRegular() && safeEntryName(srcStat.Name)
	snapshotDownload := req.PreferSnapshotDownload && isDownload &&
		(regularFile || (srcStat.IsDir && !srcStat.IsSymlink && safeEntryName(srcStat.Name)))
	if req.SnapshotDownload {
		if !isDownload || !regularFile {
			return store.TransferTask{}, errors.New("snapshot downloads require a regular SFTP file and a local destination")
		}
		policy = store.ConflictRename
		snapshotDownload = true
	}

	srcClean := srcEp.FS.CleanPath(srcStat.Path)
	dstRoot := dstEp.FS.CleanPath(dstEp.FS.Join(req.DstDir, srcEp.FS.Base(srcClean)))

	// Same-endpoint self-path, symlink-alias, hardlink-alias, and canonical ancestor-path protection.
	if vfs.SharesNamespace(srcEp.FS, dstEp.FS) {
		same, _ := srcEp.FS.SameFile(ctx, srcClean, dstRoot)
		srcReal, srcRealErr := srcEp.FS.RealPath(ctx, srcClean)
		dstReal, dstRealErr := dstEp.FS.RealPath(ctx, dstRoot)
		if !same && srcRealErr == nil && dstRealErr == nil && srcReal == dstReal {
			same = true
		}
		if same {
			if req.Kind == store.TaskCopy && policy == store.ConflictRename {
				dstRoot = q.engine.findAvailableName(ctx, dstEp.FS, dstRoot)
			} else {
				return store.TransferTask{}, ErrSameSourceAndTarget
			}
		} else if srcStat.IsDir {
			if isSubPath(srcClean, dstRoot) || (srcRealErr == nil && dstRealErr == nil && isSubPath(srcReal, dstReal)) {
				return store.TransferTask{}, ErrTargetInsideSource
			}
		}
	}

	routeMode := store.RouteSFTP
	if srcEp.FS.Kind() == vfs.EndpointLocal && dstEp.FS.Kind() == vfs.EndpointLocal {
		routeMode = store.RouteLocal
	} else if srcEp.FS.ID() == dstEp.FS.ID() {
		if req.Kind == store.TaskMove {
			routeMode = store.RouteSameHost
		} else if sameServerCopier(srcEp.FS, dstEp.FS) != nil {
			routeMode = store.RouteSameHostCopy
		}
	} else if srcEp.FS.Kind() == vfs.EndpointSFTP && dstEp.FS.Kind() == vfs.EndpointSFTP {
		routeMode = store.RouteRelay
	}

	taskID := uuid.NewString()

	var items []store.TransferItem
	var totalBytes int64

	if !srcStat.IsDir {
		itemID := uuid.NewString()
		items = append(items, store.TransferItem{
			ID:             itemID,
			TaskID:         taskID,
			RelPath:        srcStat.Name,
			SrcPath:        srcClean,
			DstPath:        dstRoot,
			IsDir:          false,
			State:          store.StatePending,
			SourceSize:     srcStat.Size,
			ConflictPolicy: policy,
			RouteMode:      routeMode,
		})
		totalBytes = srcStat.Size
	} else {
		// Always enqueue the root target directory so empty directories are created faithfully.
		items = append(items, store.TransferItem{
			ID:             uuid.NewString(),
			TaskID:         taskID,
			RelPath:        ".",
			SrcPath:        srcClean,
			DstPath:        dstRoot,
			IsDir:          true,
			State:          store.StatePending,
			ConflictPolicy: policy,
			RouteMode:      routeMode,
		})
		scanned, bytesSum, err := q.scanDir(ctx, srcEp.FS, dstEp.FS, taskID, srcClean, dstRoot, "", policy, routeMode)
		if err != nil {
			return store.TransferTask{}, err
		}
		items = append(items, scanned...)
		totalBytes = bytesSum
	}
	if routeMode == store.RouteRelay && slices.ContainsFunc(items, req.ServerToServer.accepts) {
		q.mu.Lock()
		provider := q.s2s
		q.mu.Unlock()
		if provider != nil {
			decision := provider.Probe(ctx, req.Kind, req.SrcEndpoint, req.DstEndpoint)
			if isServerToServer(decision.RouteMode) {
				routeMode = decision.RouteMode
				for i := range items {
					if req.ServerToServer.accepts(items[i]) {
						items[i].RouteMode = routeMode
					}
				}
			}
		}
	}

	task := store.TransferTask{
		ID:               taskID,
		Kind:             req.Kind,
		SrcEndpoint:      req.SrcEndpoint,
		DstEndpoint:      req.DstEndpoint,
		SrcPath:          srcClean,
		DstPath:          dstRoot,
		IsDir:            srcStat.IsDir,
		SnapshotDownload: snapshotDownload,
		ConflictPolicy:   policy,
		RouteMode:        routeMode,
		State:            store.StatePending,
		TotalBytes:       totalBytes,
	}

	if req.ServerToServer.MaxConcurrent > 0 {
		q.SetS2SMaxConcurrent(req.ServerToServer.MaxConcurrent)
	}
	// Reserve ownership before persisting to SQLite so a sibling window starting
	// concurrently already sees this task as running in our process.
	q.mu.Lock()
	q.starting[task.ID] = struct{}{}
	q.mu.Unlock()
	started := false
	defer func() {
		if !started {
			q.mu.Lock()
			delete(q.starting, task.ID)
			q.mu.Unlock()
		}
	}()
	if err := q.db.CreateTaskWithItems(task, items); err != nil {
		return store.TransferTask{}, err
	}

	q.startTaskAsync(task.ID)
	started = true
	return task, nil
}

// safeEntryName rejects names that could escape the transfer target even after
// dependency-level normalization (e.g. Windows separators surviving path.Base).
func safeEntryName(name string) bool {
	if name == "" || name == "." || name == ".." {
		return false
	}
	return !strings.ContainsAny(name, "/\\\x00")
}

func (q *Queue) scanDir(
	ctx context.Context,
	srcFS, dstFS vfs.FileSystem,
	taskID, srcDir, dstDir, relPrefix string,
	policy store.ConflictPolicy,
	route store.RouteMode,
) ([]store.TransferItem, int64, error) {
	entries, err := srcFS.List(ctx, srcDir)
	if err != nil {
		return nil, 0, err
	}
	var out []store.TransferItem
	var total int64
	for _, ent := range entries {
		if !safeEntryName(ent.Name) {
			return nil, 0, fmt.Errorf("refusing unsafe entry name %q in listing of %q", ent.Name, srcDir)
		}
		rel := ent.Name
		if relPrefix != "" {
			rel = relPrefix + "/" + ent.Name
		}
		// Never follow directory symlinks during recursive traversal to prevent cycles.
		if ent.IsDir && !ent.IsSymlink {
			subDst := dstFS.Join(dstDir, ent.Name)
			if !isSubPath(dstDir, dstFS.CleanPath(subDst)) {
				return nil, 0, fmt.Errorf("refusing target %q outside destination directory %q", subDst, dstDir)
			}
			// Explicitly record every subdirectory so nested empty directories are created too.
			out = append(out, store.TransferItem{
				ID:             uuid.NewString(),
				TaskID:         taskID,
				RelPath:        rel,
				SrcPath:        ent.Path,
				DstPath:        subDst,
				IsDir:          true,
				State:          store.StatePending,
				ConflictPolicy: policy,
				RouteMode:      route,
			})
			subItems, subTotal, err := q.scanDir(ctx, srcFS, dstFS, taskID, ent.Path, subDst, rel, policy, route)
			if err != nil {
				return nil, 0, err
			}
			out = append(out, subItems...)
			total += subTotal
			continue
		}
		if ent.IsSymlink {
			continue
		}
		dstPath := dstFS.Join(dstDir, ent.Name)
		if !isSubPath(dstDir, dstFS.CleanPath(dstPath)) {
			return nil, 0, fmt.Errorf("refusing target %q outside destination directory %q", dstPath, dstDir)
		}
		out = append(out, store.TransferItem{
			ID:             uuid.NewString(),
			TaskID:         taskID,
			RelPath:        rel,
			SrcPath:        ent.Path,
			DstPath:        dstPath,
			IsDir:          false,
			State:          store.StatePending,
			SourceSize:     ent.Size,
			ConflictPolicy: policy,
			RouteMode:      route,
		})
		total += ent.Size
	}
	return out, total, nil
}

func (q *Queue) ResumeTask(taskID string) error {
	if q.IsRunning(taskID) {
		return nil
	}
	if external := q.externalRunningTasks(); external != nil {
		if _, activeElsewhere := external[taskID]; activeElsewhere {
			return nil
		}
	}
	task, err := q.db.GetTask(taskID)
	if err != nil {
		return err
	}
	if task.State.IsTerminal() {
		return fmt.Errorf("cannot resume task in terminal state %q", task.State)
	}
	q.startTaskAsync(taskID)
	return nil
}

func (q *Queue) PauseTask(taskID string) error {
	for {
		q.mu.Lock()
		cancel, running := q.cancels[taskID]
		doneCh := q.doneChans[taskID]
		if running {
			// Never downgrade an already requested Cancel into Pause.
			if q.reasons[taskID] != store.StateCanceled {
				q.reasons[taskID] = store.StatePaused
			}
		}
		q.mu.Unlock()

		if !running {
			break
		}
		if err := q.stopRunningTask(taskID, cancel, doneCh); err != nil {
			return err
		}
		q.mu.Lock()
		_, restarted := q.cancels[taskID]
		q.mu.Unlock()
		if !restarted {
			return nil
		}
		// A new run started while the old one was stopping; stop it as well.
	}

	task, err := q.db.GetTask(taskID)
	if err != nil {
		return err
	}
	if !task.State.IsTerminal() {
		task.State = store.StatePaused
		if err := q.db.UpdateTask(task); err != nil {
			return err
		}
		q.emitTaskState(task)
	}
	return nil
}

func (q *Queue) CancelTask(taskID string) error {
	for {
		q.mu.Lock()
		cancel, running := q.cancels[taskID]
		doneCh := q.doneChans[taskID]
		if running {
			q.reasons[taskID] = store.StateCanceled
		}
		q.mu.Unlock()

		if !running {
			break
		}
		if err := q.stopRunningTask(taskID, cancel, doneCh); err != nil {
			return err
		}
		q.mu.Lock()
		_, restarted := q.cancels[taskID]
		q.mu.Unlock()
		if !restarted {
			return nil
		}
	}

	task, err := q.db.GetTask(taskID)
	if err != nil {
		return err
	}
	if task.State.IsTerminal() {
		return nil
	}
	return q.markTaskCanceled(task)
}

// stopRunningTask cancels the worker and bounds the wait: pkg/sftp calls do not
// honor ctx, so a black-holed connection is unblocked by force-closing the
// endpoint transports (pool keepalive reconnects afterwards).
func (q *Queue) stopRunningTask(taskID string, cancel context.CancelFunc, doneCh chan struct{}) error {
	cancel()
	if doneCh == nil {
		return nil
	}
	select {
	case <-doneCh:
		return nil
	case <-time.After(10 * time.Second):
	}
	if task, err := q.db.GetTask(taskID); err == nil {
		for _, epID := range []string{task.SrcEndpoint, task.DstEndpoint} {
			if ep, err := q.resolve(epID); err == nil {
				if fc, ok := ep.FS.(interface{ ForceClose() }); ok {
					fc.ForceClose()
				}
			}
		}
	}
	select {
	case <-doneCh:
		return nil
	case <-time.After(10 * time.Second):
		return errors.New("task worker did not stop after closing transports")
	}
}

func (q *Queue) WaitTask(taskID string) {
	q.mu.Lock()
	doneCh := q.doneChans[taskID]
	q.mu.Unlock()
	if doneCh != nil {
		<-doneCh
	}
}

func (q *Queue) startTaskAsync(taskID string) {
	q.mu.Lock()
	delete(q.starting, taskID)
	if _, running := q.cancels[taskID]; running {
		q.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	doneCh := make(chan struct{})
	q.cancels[taskID] = cancel
	q.reasons[taskID] = ""
	q.doneChans[taskID] = doneCh
	q.mu.Unlock()

	go func() {
		defer func() {
			q.mu.Lock()
			delete(q.cancels, taskID)
			delete(q.reasons, taskID)
			delete(q.doneChans, taskID)
			delete(q.lastProgress, taskID)
			q.mu.Unlock()
			cancel()
			close(doneCh)
		}()
		q.runTask(ctx, taskID)
	}()
}

func (q *Queue) getStopReason(taskID string) store.ItemState {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.reasons[taskID] == store.StateCanceled {
		return store.StateCanceled
	}
	return store.StatePaused
}

func (q *Queue) markTaskCanceled(task store.TransferTask) error {
	items, err := q.db.ListItemsByTask(task.ID)
	commitBlocked := false
	if err == nil {
		dstEp, dstErr := q.resolve(task.DstEndpoint)
		for _, it := range items {
			if it.State.IsTerminal() {
				continue
			}
			if isCommitPhase(it.State) {
				// The commit intent is already persisted (target published and/or source
				// quarantined). Canceling here would strand .tuu-del/.tuu-part files with no
				// recovery entry, so drive the crash-safe forward flow to completion instead.
				updated, execErr := q.engine.ExecuteItemWithS2S(context.Background(), task, it, nil)
				if execErr != nil || !updated.State.IsTerminal() {
					commitBlocked = true
				}
				continue
			}
			// Best-effort cleanup of temp stage file; restore backup if official target is missing.
			if dstErr == nil {
				if it.StagePath != "" {
					if dir := serverCopyStageDir(dstEp.FS, it); dir != "" {
						_ = dstEp.FS.Remove(context.Background(), dir, true)
					} else {
						_ = dstEp.FS.Remove(context.Background(), it.StagePath, false)
					}
				}
				if it.BackupPath != "" {
					q.engine.restoreBackupIfTargetMissing(context.Background(), dstEp.FS, it)
				}
			}
			it.State = store.StateCanceled
			it.ErrorMsg = ""
			_ = q.db.UpsertItem(it)
		}
	}
	if commitBlocked {
		// Keep a non-terminal state so Resume (manual or on reconnect) can finish recovery.
		task.State = store.StateFailed
		task.ErrorMsg = "cancel deferred: committed items need endpoint access to finish recovery; resume to complete"
	} else {
		task.State = store.StateCanceled
		task.ErrorMsg = ""
	}
	if err := q.db.UpdateTask(task); err != nil {
		return err
	}
	q.emitTaskState(task)
	return nil
}

func (q *Queue) runTask(ctx context.Context, taskID string) {
	task, err := q.db.GetTask(taskID)
	if err != nil {
		return
	}
	if task.State.IsTerminal() {
		return
	}

	// Gate concurrent S2S direct transfers per endpoint so excess tasks queue
	// cleanly in StatePending instead of exhausting remote MaxSessions / MaxStartups
	// and falling back to slower local relay.
	releaseS2S := func() {}
	if isServerToServer(task.RouteMode) {
		rel, slotErr := q.acquireS2SSlot(ctx, task.SrcEndpoint, task.DstEndpoint, func() {
			if task.State != store.StatePending || task.ErrorMsg != "" {
				task.State = store.StatePending
				task.ErrorMsg = ""
				_ = q.db.UpdateTask(task)
			}
			q.emitTaskState(task)
		})
		if slotErr != nil {
			if q.getStopReason(task.ID) == store.StateCanceled {
				_ = q.markTaskCanceled(task)
			} else {
				task.State = store.StatePaused
				_ = q.db.UpdateTask(task)
				q.emitTaskState(task)
			}
			return
		}
		releaseS2S = rel
		defer releaseS2S()
	}

	// Resolve both ends before negotiating a transport. An offline resume must
	// leave the previous route and its partial files available for the next try.
	for _, endpoint := range []string{task.SrcEndpoint, task.DstEndpoint} {
		if _, err := q.resolve(endpoint); err != nil {
			if ctx.Err() != nil && q.getStopReason(task.ID) == store.StateCanceled {
				_ = q.markTaskCanceled(task)
				return
			}
			task.State = store.StateFailed
			if ctx.Err() != nil {
				task.State = store.StatePaused
			}
			task.ErrorMsg = fmt.Sprintf("endpoint %s unavailable: %v", endpoint, err)
			_ = q.db.UpdateTask(task)
			q.emitTaskState(task)
			return
		}
	}
	task.State = store.StateTransferring
	task.ErrorMsg = ""
	_ = q.db.UpdateTask(task)
	q.emitTaskState(task)

	items, err := q.db.ListItemsByTask(taskID)
	if err != nil {
		task.State = store.StateFailed
		task.ErrorMsg = err.Error()
		_ = q.db.UpdateTask(task)
		q.emitTaskState(task)
		return
	}
	if task.SnapshotDownload && task.IsDir {
		task.TotalBytes = 0
		for _, item := range items {
			task.TotalBytes += item.SourceSize
		}
	}

	// Start the shared direct session at the first eligible file, so earlier relay files can start immediately.
	var activeS2S S2STransport
	defer func() {
		if activeS2S != nil {
			_ = activeS2S.Close()
		}
	}()

	var doneBytes int64
	allDoneClean := true
	hasRetained := false
	hasChanged := false

	// Fast parallel path for non-S2S directory transfers (SFTP download/upload,
	// snapshot directory downloads, local copies, relays, same-server copies, and moves):
	// create all directories sequentially in parent-before-child order, then execute
	// regular files across bounded concurrent workers with aggregated progress reporting.
	hasS2SItem := false
	for _, it := range items {
		if !it.IsDir && isServerToServer(it.RouteMode) {
			hasS2SItem = true
			break
		}
	}
	handledParallel := false
	if task.IsDir && !isServerToServer(task.RouteMode) && !hasS2SItem {
		var dirItems []store.TransferItem
		var fileItems []store.TransferItem
		for _, it := range items {
			switch it.State {
			case store.StateDone:
				if !it.Skipped {
					doneBytes += it.SourceSize
				}
				continue
			case store.StateCompletedSourceRetain:
				if !it.Skipped {
					doneBytes += it.SourceSize
				}
				hasRetained = true
				allDoneClean = false
				continue
			case store.StateCompletedSourceChanged:
				if !it.Skipped {
					doneBytes += it.SourceSize
				}
				hasChanged = true
				allDoneClean = false
				continue
			}
			if it.IsDir {
				dirItems = append(dirItems, it)
			} else {
				fileItems = append(fileItems, it)
			}
		}

		createdDirs := make(createdDirSet, len(dirItems))
		for _, dirIt := range dirItems {
			if ctx.Err() != nil {
				if q.getStopReason(taskID) == store.StateCanceled {
					_ = q.markTaskCanceled(task)
				} else {
					task.State = store.StatePaused
					task.TransferredBytes = doneBytes
					_ = q.db.UpdateTask(task)
					q.emitTaskState(task)
				}
				return
			}
			updatedDir, execErr := q.engine.ExecuteItemWithS2S(ctx, task, dirIt, nil)
			if execErr != nil {
				if errors.Is(execErr, context.Canceled) {
					if q.getStopReason(taskID) == store.StateCanceled {
						_ = q.markTaskCanceled(task)
					} else {
						task.State = store.StatePaused
						task.TransferredBytes = doneBytes
						_ = q.db.UpdateTask(task)
						q.emitTaskState(task)
					}
					return
				}
				task.State = store.StateFailed
				task.ErrorMsg = execErr.Error()
				task.TransferredBytes = doneBytes
				_ = q.db.UpdateTask(task)
				q.emitTaskState(task)
				return
			}
			switch updatedDir.State {
			case store.StateCompletedSourceRetain:
				hasRetained = true
				allDoneClean = false
				if !updatedDir.Skipped {
					createdDirs[updatedDir.DstPath] = struct{}{}
				}
			case store.StateCompletedSourceChanged:
				hasChanged = true
				allDoneClean = false
			case store.StateDone:
				if !updatedDir.Skipped {
					createdDirs[updatedDir.DstPath] = struct{}{}
				}
			default:
				allDoneClean = false
			}
		}

		if len(fileItems) > 0 {
			agg := newTaskProgressAggregator(task.ID, task.RouteMode, task.TotalBytes, doneBytes, q.onEvent)
			runCtx, cancelRun := context.WithCancel(ctx)
			defer cancelRun()
			var resMu sync.Mutex

			bundleCtx := withProgressAggregator(runCtx, agg)
			bundleCtx = withCreatedDirs(bundleCtx, createdDirs)
			remainingFiles, bundleErr := q.tryRunSmallFileBundles(bundleCtx, task, fileItems, agg, func(completed []store.TransferItem, totalDelta int64) {
				resMu.Lock()
				task.TotalBytes += totalDelta
				for _, c := range completed {
					if !c.Skipped {
						doneBytes += c.SourceSize
					}
				}
				task.TransferredBytes = doneBytes
				_ = q.db.UpsertItemsAndTask(task, completed)
				resMu.Unlock()
			})
			if bundleErr != nil {
				if errors.Is(bundleErr, context.Canceled) {
					if q.getStopReason(taskID) == store.StateCanceled {
						_ = q.markTaskCanceled(task)
					} else {
						task.State = store.StatePaused
						task.TransferredBytes = doneBytes
						_ = q.db.UpdateTask(task)
						q.emitTaskState(task)
					}
					return
				}
				task.State = store.StateFailed
				task.ErrorMsg = bundleErr.Error()
				task.TransferredBytes = doneBytes
				_ = q.db.UpdateTask(task)
				q.emitTaskState(task)
				return
			}
			fileItems = remainingFiles

			if len(fileItems) > 0 {
				workers := q.FileWorkers
				if workers <= 0 {
					if task.RouteMode == store.RouteSameHostCopy {
						workers = sameServerCopyWorkers
					} else {
						smallCount := 0
						for _, f := range fileItems {
							if f.SourceSize <= smallFileSizeThreshold {
								smallCount++
							}
						}
						if smallCount >= smallFileConcurrencyMinCount {
							workers = smallFileDirTransferWorkers
						} else {
							workers = defaultDirTransferWorkers
						}
					}
				}
				workers = min(workers, len(fileItems))

				var batcher *itemBatchWriter
				if task.Kind == store.TaskCopy && q.engine.Faults == nil {
					batcher = newItemBatchWriter(q.db)
				}
				closer := newAsyncCloser(max(workers*2, 32))
				workerCtx := withProgressAggregator(runCtx, agg)
				workerCtx = withCreatedDirs(workerCtx, createdDirs)
				workerCtx = withItemBatcher(workerCtx, batcher)
				workerCtx = withAsyncCloser(workerCtx, closer)

				jobs := make(chan store.TransferItem, len(fileItems))
				for _, f := range fileItems {
					jobs <- f
				}
				close(jobs)

				var firstErr error
				var fallbackToSFTP bool
				var inFlightPausedBytes int64
				lastDBPersist := time.Now()
				var wg sync.WaitGroup
				for w := 0; w < workers; w++ {
					wg.Add(1)
					go func() {
						defer wg.Done()
						for it := range jobs {
							if runCtx.Err() != nil {
								return
							}
							resMu.Lock()
							if fallbackToSFTP && it.RouteMode == store.RouteSameHostCopy && !isCommitPhase(it.State) {
								it.RouteMode = store.RouteSFTP
							}
							taskSnapshot := task
							resMu.Unlock()

							updated, execErr := q.engine.ExecuteItemWithS2S(workerCtx, taskSnapshot, it, nil)
							resMu.Lock()
							if updated.RouteMode == store.RouteSFTP && task.RouteMode == store.RouteSameHostCopy {
								fallbackToSFTP = true
								task.RouteMode = store.RouteSFTP
							}
							if execErr != nil {
								agg.ClearItem(it.ID)
								if firstErr == nil {
									firstErr = execErr
									cancelRun()
								}
								if errors.Is(execErr, context.Canceled) {
									if !isCommitPhase(updated.State) && q.getStopReason(taskID) != store.StateCanceled {
										updated.State = store.StatePaused
										_ = q.db.UpsertItem(updated)
									}
								}
								inFlightPausedBytes += updated.CommittedOffset
								resMu.Unlock()
								return
							}
							if task.SnapshotDownload {
								task.TotalBytes += updated.SourceSize - it.SourceSize
							}
							if !updated.Skipped {
								doneBytes += updated.SourceSize
							}
							switch updated.State {
							case store.StateCompletedSourceRetain:
								hasRetained = true
								allDoneClean = false
							case store.StateCompletedSourceChanged:
								hasChanged = true
								allDoneClean = false
							case store.StateDone:
							default:
								allDoneClean = false
							}
							task.TransferredBytes = doneBytes
							agg.FinishItem(it.ID, updated.SourceSize, updated.Skipped, task.RouteMode)
							if time.Since(lastDBPersist) >= taskDBPersistInterval {
								if batcher != nil {
									_ = batcher.FlushWithTask(task)
								} else {
									_ = q.db.UpdateTask(task)
								}
								lastDBPersist = time.Now()
							}
							resMu.Unlock()
						}
					}()
				}
				wg.Wait()
				closer.Wait()
				if batcher != nil {
					_ = batcher.Flush()
				}

				if firstErr != nil {
					if errors.Is(firstErr, context.Canceled) {
						if q.getStopReason(taskID) == store.StateCanceled {
							_ = q.markTaskCanceled(task)
						} else {
							task.State = store.StatePaused
							task.TransferredBytes = doneBytes + inFlightPausedBytes
							_ = q.db.UpdateTask(task)
							q.emitTaskState(task)
						}
						return
					}
					task.State = store.StateFailed
					task.ErrorMsg = firstErr.Error()
					task.TransferredBytes = doneBytes + inFlightPausedBytes
					_ = q.db.UpdateTask(task)
					q.emitTaskState(task)
					return
				}
			}
		}

		handledParallel = true
	}

	if !handledParallel {
		for _, it := range items {
			if ctx.Err() != nil {
				if q.getStopReason(taskID) == store.StateCanceled {
					_ = q.markTaskCanceled(task)
				} else {
					task.State = store.StatePaused
					task.TransferredBytes = doneBytes
					_ = q.db.UpdateTask(task)
					q.emitTaskState(task)
				}
				return
			}

			if it.State == store.StateDone {
				if task.SnapshotDownload && !task.IsDir {
					task.TotalBytes = it.SourceSize
					task.DstPath = it.DstPath
				}
				if !it.Skipped {
					doneBytes += it.SourceSize
				}
				continue
			}
			if it.State == store.StateCompletedSourceRetain {
				if !it.Skipped {
					doneBytes += it.SourceSize
				}
				hasRetained = true
				allDoneClean = false
				continue
			}
			if it.State == store.StateCompletedSourceChanged {
				if !it.Skipped {
					doneBytes += it.SourceSize
				}
				hasChanged = true
				allDoneClean = false
				continue
			}

			if !it.IsDir && !isCommitPhase(it.State) && isServerToServer(it.RouteMode) {
				if activeS2S == nil && isServerToServer(task.RouteMode) {
					activeS2S = q.openServerToServer(ctx, &task)
					if activeS2S == nil && ctx.Err() == nil {
						releaseS2S()
					}
				}
				if ctx.Err() == nil {
					it.RouteMode = store.RouteRelay
					if activeS2S != nil {
						it.RouteMode = activeS2S.Mode()
					}
				}
			}

			if task.SnapshotDownload {
				task.TransferredBytes = doneBytes
			}
			if task.RouteMode == store.RouteSFTP && it.RouteMode == store.RouteSameHostCopy && !isCommitPhase(it.State) {
				it.RouteMode = store.RouteSFTP
			}
			updated, execErr := it, ctx.Err()
			if execErr == nil {
				updated, execErr = q.engine.ExecuteItemWithS2S(ctx, task, it, activeS2S)
			}
			if task.RouteMode == store.RouteSameHostCopy && updated.RouteMode == store.RouteSFTP {
				task.RouteMode = store.RouteSFTP
			}
			if task.SnapshotDownload {
				if task.IsDir {
					task.TotalBytes += updated.SourceSize - it.SourceSize
				} else {
					task.TotalBytes = updated.SourceSize
					task.DstPath = updated.DstPath
				}
			}
			// If an item fell back from S2S to Relay mid-directory, tear down S2S session and keep Relay for remaining items.
			if activeS2S != nil && isServerToServer(it.RouteMode) && updated.RouteMode == store.RouteRelay {
				_ = activeS2S.Close()
				activeS2S = nil
				releaseS2S()
				task.RouteMode = store.RouteRelay
				_ = q.db.UpdateTask(task)
			} else if activeS2S != nil && isServerToServer(updated.RouteMode) && task.RouteMode != updated.RouteMode {
				task.RouteMode = updated.RouteMode
				_ = q.db.UpdateTask(task)
			}
			if execErr != nil {
				if errors.Is(execErr, context.Canceled) {
					if q.getStopReason(taskID) == store.StateCanceled {
						_ = q.markTaskCanceled(task)
						return
					}
					if !isCommitPhase(updated.State) {
						updated.State = store.StatePaused
						_ = q.db.UpsertItem(updated)
					}
					task.State = store.StatePaused
					task.TransferredBytes = doneBytes + updated.CommittedOffset
					_ = q.db.UpdateTask(task)
					q.emitTaskState(task)
					return
				}
				task.State = store.StateFailed
				task.ErrorMsg = execErr.Error()
				task.TransferredBytes = doneBytes + updated.CommittedOffset
				_ = q.db.UpdateTask(task)
				q.emitTaskState(task)
				return
			}

			if !updated.Skipped {
				doneBytes += updated.SourceSize
			}
			switch updated.State {
			case store.StateCompletedSourceRetain:
				hasRetained = true
				allDoneClean = false
			case store.StateCompletedSourceChanged:
				hasChanged = true
				allDoneClean = false
			case store.StateDone:
			default:
				allDoneClean = false
			}

			task.TransferredBytes = doneBytes
			_ = q.db.UpdateTask(task)
		}
	}

	// Clean empty source directories bottom-up for directory move only when all items completed cleanly.
	if task.IsDir && task.Kind == store.TaskMove && allDoneClean {
		if srcEp, err := q.resolve(task.SrcEndpoint); err == nil && !srcEp.Site.ConservativeMove {
			var srcDirs []string
			for _, it := range items {
				if it.IsDir {
					srcDirs = append(srcDirs, it.SrcPath)
				}
			}
			sort.Slice(srcDirs, func(i, j int) bool {
				return len(srcDirs[i]) > len(srcDirs[j])
			})
			for _, d := range srcDirs {
				_ = srcEp.FS.Remove(ctx, d, false)
			}
		}
	}

	switch {
	case hasChanged:
		task.State = store.StateCompletedSourceChanged
		task.ErrorMsg = "target committed; one or more source files changed and were preserved"
	case hasRetained:
		task.State = store.StateCompletedSourceRetain
		task.ErrorMsg = "target committed; source files retained"
	default:
		task.State = store.StateDone
		task.ErrorMsg = ""
	}
	// Skipped items moved no bytes; report what actually transferred, not the plan size.
	task.TransferredBytes = doneBytes
	_ = q.db.UpdateTask(task)
	q.emitTaskState(task)
}

func (q *Queue) openServerToServer(ctx context.Context, task *store.TransferTask) S2STransport {
	q.mu.Lock()
	provider := q.s2s
	q.mu.Unlock()
	if provider != nil {
		transport, err := provider.Open(ctx, task.Kind, task.ID, task.RouteMode, task.SrcEndpoint, task.DstEndpoint)
		if transport != nil && err == nil {
			return transport
		}
		if transport != nil {
			_ = transport.Close()
		}
		if err != nil && ctx.Err() == nil {
			task.ErrorMsg = fmt.Sprintf("S2S setup fallback to relay: %v", err)
		}
	}
	if ctx.Err() != nil {
		return nil
	}
	task.RouteMode = store.RouteRelay
	_ = q.db.UpdateTask(*task)
	q.emitTaskState(*task)
	return nil
}

func (q *Queue) emitTaskState(task store.TransferTask) {
	if q.onEvent != nil {
		q.onEvent(ProgressEvent{
			TaskID:           task.ID,
			State:            task.State,
			RouteMode:        task.RouteMode,
			TransferredBytes: task.TransferredBytes,
			TotalBytes:       task.TotalBytes,
			Message:          task.ErrorMsg,
		})
	}
}
