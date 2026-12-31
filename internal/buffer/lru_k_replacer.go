// Package buffer implements the in-memory page cache: the LRU-K replacer
// that decides which frame to evict, and the buffer pool manager that keeps
// hot pages in frames and talks to the disk manager on cache misses.
package buffer

import (
	"fmt"

	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/common"
)

// DefaultK is the default number of recent accesses tracked per frame.
const DefaultK = 2

type lruEntry struct {
	// history holds up to k access timestamps, oldest first.
	history   []uint64
	evictable bool
}

// LRUKReplacer tracks frame access history and chooses eviction victims.
//
// Policy: for each evictable frame, compute its backward k-distance
// (time of the last access minus the time of the k-th most recent access).
// Frames accessed fewer than k times have infinite distance and are
// evicted first. Among equal distances, the frame whose last access is
// the oldest is evicted first, so ties are deterministic.
//
// With k == 1 every frame has infinite distance, which degenerates into
// plain LRU.
type LRUKReplacer struct {
	k              int
	capacity       int
	clock          uint64
	entries        map[common.FrameID]*lruEntry
	evictableCount int
}

// NewLRUKReplacer returns a replacer with the default K.
func NewLRUKReplacer(capacity int) *LRUKReplacer {
	return NewLRUKReplacerWithK(capacity, DefaultK)
}

// NewLRUKReplacerWithK returns a replacer for at most capacity frames.
func NewLRUKReplacerWithK(capacity, k int) *LRUKReplacer {
	if capacity <= 0 {
		panic(fmt.Sprintf("buffer: replacer capacity must be positive, got %d", capacity))
	}
	if k <= 0 {
		panic(fmt.Sprintf("buffer: replacer k must be positive, got %d", k))
	}
	return &LRUKReplacer{
		k:        k,
		capacity: capacity,
		entries:  make(map[common.FrameID]*lruEntry),
	}
}

func (r *LRUKReplacer) checkFrame(frameID common.FrameID) {
	if frameID < 0 || int(frameID) >= r.capacity {
		panic(fmt.Sprintf("buffer: frame id %d out of range [0, %d)", frameID, r.capacity))
	}
}

// RecordAccess appends a new access timestamp for frameID. A frame seen
// for the first time is created non-evictable; call SetEvictable to allow
// it to be chosen as a victim.
func (r *LRUKReplacer) RecordAccess(frameID common.FrameID) {
	r.checkFrame(frameID)
	r.clock++
	e := r.entries[frameID]
	if e == nil {
		e = &lruEntry{}
		r.entries[frameID] = e
	}
	e.history = append(e.history, r.clock)
	if len(e.history) > r.k {
		e.history = e.history[len(e.history)-r.k:]
	}
}

// SetEvictable marks whether frameID may be evicted. Frames with a pin
// count above zero must stay non-evictable.
func (r *LRUKReplacer) SetEvictable(frameID common.FrameID, evictable bool) {
	r.checkFrame(frameID)
	e := r.entries[frameID]
	if e == nil {
		return
	}
	if e.evictable == evictable {
		return
	}
	e.evictable = evictable
	if evictable {
		r.evictableCount++
	} else {
		r.evictableCount--
	}
}

// Remove drops frameID from the replacer. Removing a non-evictable frame
// (one that is still pinned) is a no-op and returns false.
func (r *LRUKReplacer) Remove(frameID common.FrameID) bool {
	r.checkFrame(frameID)
	e := r.entries[frameID]
	if e == nil || !e.evictable {
		return false
	}
	delete(r.entries, frameID)
	r.evictableCount--
	return true
}

// Evict picks the victim frame, removes it from the replacer and returns
// it. It returns false when no evictable frame exists.
func (r *LRUKReplacer) Evict() (common.FrameID, bool) {
	var (
		bestSet     bool
		bestFrame   common.FrameID
		bestDist    uint64
		bestLast    uint64
		bestInfinte bool
	)
	for frameID, e := range r.entries {
		if !e.evictable {
			continue
		}
		dist, infinite := r.kDistance(e)
		last := e.history[len(e.history)-1]

		// Prefer infinite distance, then larger distance, then older
		// last access. "infinite" beats any finite distance.
		better := false
		switch {
		case !bestSet:
			better = true
		case infinite && !bestInfinte:
			better = true
		case infinite && bestInfinte:
			better = last < bestLast
		case !infinite && bestInfinte:
			better = false
		case dist != bestDist:
			better = dist > bestDist
		default:
			better = last < bestLast
		}
		if better {
			bestSet = true
			bestFrame = frameID
			bestDist = dist
			bestLast = last
			bestInfinte = infinite
		}
	}
	if !bestSet {
		return common.FrameID(-1), false
	}
	delete(r.entries, bestFrame)
	r.evictableCount--
	return bestFrame, true
}

// kDistance returns the backward k-distance of e: the time of the last
// access minus the time of the k-th most recent access. The second result
// is true when the frame has been accessed fewer than k times.
func (r *LRUKReplacer) kDistance(e *lruEntry) (uint64, bool) {
	if r.k == 1 || len(e.history) < r.k {
		return 0, true
	}
	n := len(e.history)
	return e.history[n-1] - e.history[n-r.k], false
}

// Size reports how many evictable frames are currently tracked.
func (r *LRUKReplacer) Size() int {
	return r.evictableCount
}

// Capacity reports the maximum number of frames this replacer accepts.
func (r *LRUKReplacer) Capacity() int {
	return r.capacity
}
