package transfer

import (
	"sort"
	"sync"
)

type chunkRange struct {
	start int64
	end   int64
}

// WatermarkTracker tracks acknowledged out-of-order write intervals and advances
// committedOffset strictly contiguously (zero holes permitted before committedOffset).
type WatermarkTracker struct {
	mu              sync.Mutex
	committedOffset int64
	pending         []chunkRange
}

func NewWatermarkTracker(initialCommitted int64) *WatermarkTracker {
	if initialCommitted < 0 {
		initialCommitted = 0
	}
	return &WatermarkTracker{committedOffset: initialCommitted}
}

// Ack records a successfully acknowledged write interval [start, end) and returns
// the newly advanced contiguous committedOffset.
func (w *WatermarkTracker) Ack(start, end int64) int64 {
	if end <= start {
		return w.Committed()
	}
	w.mu.Lock()
	defer w.mu.Unlock()

	if end <= w.committedOffset {
		return w.committedOffset
	}
	if start < w.committedOffset {
		start = w.committedOffset
	}

	w.pending = append(w.pending, chunkRange{start: start, end: end})
	sort.Slice(w.pending, func(i, j int) bool {
		if w.pending[i].start != w.pending[j].start {
			return w.pending[i].start < w.pending[j].start
		}
		return w.pending[i].end < w.pending[j].end
	})

	// Merge overlapping/adjacent ranges and advance committedOffset contiguously.
	merged := w.pending[:0]
	for _, r := range w.pending {
		if r.end <= w.committedOffset {
			continue
		}
		if r.start <= w.committedOffset {
			if r.end > w.committedOffset {
				w.committedOffset = r.end
			}
			continue
		}
		if len(merged) > 0 && r.start <= merged[len(merged)-1].end {
			if r.end > merged[len(merged)-1].end {
				merged[len(merged)-1].end = r.end
			}
		} else {
			merged = append(merged, r)
		}
	}
	w.pending = merged
	return w.committedOffset
}

func (w *WatermarkTracker) Committed() int64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.committedOffset
}
