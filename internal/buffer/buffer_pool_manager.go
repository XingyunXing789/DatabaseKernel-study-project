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
}

// NewBufferPoolManager creates a pool of poolSize frames over dm.
func NewBufferPoolManager(poolSize int, dm *storage.DiskManager) *BufferPoolManager {
	if poolSize <= 0 {
		panic(fmt.Sprintf("buffer: pool size must be positive, got %d", poolSize))
	}
	bpm := &BufferPoolManager{
		dm:         dm,
		replacer:   NewLRUKReplacer(poolSize),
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
		bpm.pinCounts[frame]++
		bpm.replacer.RecordAccess(frame)
		bpm.replacer.SetEvictable(frame, false)
		return bpm.pages[frame], nil
	}

	frame, err := bpm.acquireFrame()
	if err != nil {
		return nil, err
	}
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

	pageID := bpm.dm.AllocatePage()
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
	return nil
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

	if bpm.dirty[victim] {
		if err := bpm.dm.WritePage(bpm.pageIDs[victim], bpm.pages[victim]); err != nil {
			// Put the victim back so the frame is not leaked on a write error.
			bpm.replacer.RecordAccess(victim)
			bpm.replacer.SetEvictable(victim, true)
			return common.FrameID(-1), err
		}
	}

	delete(bpm.frameTable, bpm.pageIDs[victim])
	bpm.pageIDs[victim] = common.InvalidPageID
	bpm.pinCounts[victim] = 0
	bpm.dirty[victim] = false
	return victim, nil
}
