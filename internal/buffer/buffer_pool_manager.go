package buffer

import (
	"errors"
	"fmt"
	"sync"

	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/common"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/storage"
)

var (
	// ErrNoFreeFrame means every frame is pinned, so nothing can be evicted.
	ErrNoFreeFrame = errors.New("buffer: no evictable frame available")
	// ErrPageNotInPool means the page has no frame in this pool.
	ErrPageNotInPool = errors.New("buffer: page not in pool")
	// ErrPageNotPinned means UnpinPage was called on a page whose pin count is zero.
	ErrPageNotPinned = errors.New("buffer: page is not pinned")
)

// PoolStats is a snapshot of buffer pool counters since creation.
// Hits and Misses count FetchPage calls only; NewPage allocates a fresh
// page and is neither a hit nor a miss.
type PoolStats struct {
	Hits       int
	Misses     int
	Evictions  int
	WriteBacks int
}

// BufferPoolManager keeps up to poolSize pages in memory (frames) on top of
// a DiskManager. Upper layers never touch the disk directly.
//
// Contract:
//   - FetchPage returns a pinned page: it stays in its frame until the
//     caller calls UnpinPage once.
//   - A frame with pin count > 0 is never chosen as an eviction victim.
//   - Evicting a dirty frame writes the page back before the frame is reused.
//   - Dirty is sticky: once set (via UnpinPage(..., true)) it stays set
//     until the page is flushed to disk.
type BufferPoolManager struct {
	mu sync.Mutex

	dm       *storage.DiskManager
	replacer *LRUKReplacer

	pages     []*storage.Page
	pageIDs   []common.PageID
	pinCounts []int
	dirty     []bool

	frameTable map[common.PageID]common.FrameID

	hits       int
	misses     int
	evictions  int
	writeBacks int
}

// NewBufferPoolManager creates a pool of poolSize frames over dm using the
// default LRU-K policy (K = 2).
func NewBufferPoolManager(poolSize int, dm *storage.DiskManager) *BufferPoolManager {
	return NewBufferPoolManagerWithK(poolSize, dm, DefaultK)
}

// NewBufferPoolManagerWithK creates a pool whose replacer tracks the last k
// accesses per frame. k = 1 degenerates into plain LRU; k = 2 is the
// standard LRU-K used by database page caches.
func NewBufferPoolManagerWithK(poolSize int, dm *storage.DiskManager, k int) *BufferPoolManager {
	if poolSize <= 0 {
		panic(fmt.Sprintf("buffer: pool size must be positive, got %d", poolSize))
	}
	bpm := &BufferPoolManager{
		dm:         dm,
		replacer:   NewLRUKReplacerWithK(poolSize, k),
		pages:      make([]*storage.Page, poolSize),
		pageIDs:    make([]common.PageID, poolSize),
		pinCounts:  make([]int, poolSize),
		dirty:      make([]bool, poolSize),
		frameTable: make(map[common.PageID]common.FrameID, poolSize),
	}
	for i := range bpm.pages {
		bpm.pages[i] = storage.NewPage()
		bpm.pageIDs[i] = common.InvalidPageID
	}
	return bpm
}

// FetchPage returns the page for pageID, pinned. On a cache miss the page is
// read from disk into a free or evicted frame.
func (bpm *BufferPoolManager) FetchPage(pageID common.PageID) (*storage.Page, error) {
	bpm.mu.Lock()
	defer bpm.mu.Unlock()

	if frame, ok := bpm.frameTable[pageID]; ok {
		bpm.hits++
		bpm.pinCounts[frame]++
		bpm.replacer.RecordAccess(frame)
		bpm.replacer.SetEvictable(frame, false)
		return bpm.pages[frame], nil
	}

	frame, err := bpm.acquireFrame()
	if err != nil {
		return nil, err
	}
	bpm.misses++
	if err := bpm.dm.ReadPage(pageID, bpm.pages[frame]); err != nil {
		return nil, err
	}

	bpm.pageIDs[frame] = pageID
	bpm.frameTable[pageID] = frame
	bpm.pinCounts[frame] = 1
	bpm.dirty[frame] = false
	bpm.replacer.RecordAccess(frame)
	return bpm.pages[frame], nil
}

// NewPage allocates a fresh page id on disk and returns its zeroed page,
// pinned in a frame. The page is written back only if it is marked dirty.
func (bpm *BufferPoolManager) NewPage() (*storage.Page, common.PageID, error) {
	bpm.mu.Lock()
	defer bpm.mu.Unlock()

	frame, err := bpm.acquireFrame()
	if err != nil {
		return nil, common.InvalidPageID, err
	}
	pageID, err := bpm.dm.AllocatePage()
	if err != nil {
		// The frame was left free by acquireFrame, so there is nothing to undo.
		return nil, common.InvalidPageID, err
	}

	page := bpm.pages[frame]
	page.Reset()

	bpm.pageIDs[frame] = pageID
	bpm.frameTable[pageID] = frame
	bpm.pinCounts[frame] = 1
	bpm.dirty[frame] = false
	bpm.replacer.RecordAccess(frame)
	return page, pageID, nil
}

// UnpinPage releases one pin on pageID. Pass isDirty=true if the page was
// modified. When the pin count reaches zero the frame becomes evictable.
func (bpm *BufferPoolManager) UnpinPage(pageID common.PageID, isDirty bool) error {
	bpm.mu.Lock()
	defer bpm.mu.Unlock()

	frame, ok := bpm.frameTable[pageID]
	if !ok {
		return fmt.Errorf("%w: page %d", ErrPageNotInPool, pageID)
	}
	if bpm.pinCounts[frame] == 0 {
		return fmt.Errorf("%w: page %d", ErrPageNotPinned, pageID)
	}
	if isDirty {
		bpm.dirty[frame] = true
	}
	bpm.pinCounts[frame]--
	if bpm.pinCounts[frame] == 0 {
		bpm.replacer.SetEvictable(frame, true)
	}
	return nil
}

// FlushPage writes the page to disk immediately and clears its dirty bit.
func (bpm *BufferPoolManager) FlushPage(pageID common.PageID) error {
	bpm.mu.Lock()
	defer bpm.mu.Unlock()

	frame, ok := bpm.frameTable[pageID]
	if !ok {
		return fmt.Errorf("%w: page %d", ErrPageNotInPool, pageID)
	}
	if err := bpm.dm.WritePage(pageID, bpm.pages[frame]); err != nil {
		return err
	}
	bpm.dirty[frame] = false
	return nil
}

// FlushAllPages writes every dirty page in the pool back to disk.
func (bpm *BufferPoolManager) FlushAllPages() error {
	bpm.mu.Lock()
	defer bpm.mu.Unlock()

	for frame, pageID := range bpm.pageIDs {
		if pageID == common.InvalidPageID || !bpm.dirty[frame] {
			continue
		}
		if err := bpm.dm.WritePage(pageID, bpm.pages[frame]); err != nil {
			return err
		}
		bpm.dirty[frame] = false
	}
	// WritePage only hands bytes to the operating system; ask the disk
	// manager to sync so the flushed pages are durable on stable storage.
	return bpm.dm.Flush()
}

// NumPages reports how many pages exist in the underlying database file.
// The catalog uses it to tell a brand-new file from an existing database.
func (bpm *BufferPoolManager) NumPages() int {
	return bpm.dm.NumPages()
}

// Stats returns a snapshot of the pool counters.
func (bpm *BufferPoolManager) Stats() PoolStats {
	bpm.mu.Lock()
	defer bpm.mu.Unlock()
	return PoolStats{
		Hits:       bpm.hits,
		Misses:     bpm.misses,
		Evictions:  bpm.evictions,
		WriteBacks: bpm.writeBacks,
	}
}

// acquireFrame returns an empty frame, evicting a victim if needed.
// The returned frame has no page associated with it yet.
func (bpm *BufferPoolManager) acquireFrame() (common.FrameID, error) {
	for i, pageID := range bpm.pageIDs {
		if pageID == common.InvalidPageID {
			return common.FrameID(i), nil
		}
	}

	victim, ok := bpm.replacer.Evict()
	if !ok {
		return common.FrameID(-1), ErrNoFreeFrame
	}
	bpm.evictions++

	if bpm.dirty[victim] {
		if err := bpm.dm.WritePage(bpm.pageIDs[victim], bpm.pages[victim]); err != nil {
			// Put the victim back so the frame is not leaked on a write error.
			bpm.replacer.RecordAccess(victim)
			bpm.replacer.SetEvictable(victim, true)
			bpm.evictions--
			return common.FrameID(-1), err
		}
		bpm.writeBacks++
	}

	delete(bpm.frameTable, bpm.pageIDs[victim])
	bpm.pageIDs[victim] = common.InvalidPageID
	bpm.pinCounts[victim] = 0
	bpm.dirty[victim] = false
	return victim, nil
}
