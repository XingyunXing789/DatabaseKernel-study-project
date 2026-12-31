package buffer

import (
	"sync"

	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/common"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/storage"
)

// PageGuard holds exactly one pin on a page and releases it explicitly with
// Release. Go has no destructors, so the intended usage is:
//
//	guard, err := bpm.FetchPageGuarded(pageID)
//	if err != nil {
//	    return err
//	}
//	defer guard.Release()
//
//	page := guard.Page()
//	// modify page ...
//	guard.MarkDirty()
//
// Contract:
//   - A guard owns one pin, acquired when the guard is created.
//   - Release unpins the page once; calling Release again is a no-op.
//   - MarkDirty records that the page was modified; the dirty bit is
//     applied to the frame when the guard releases its pin.
//   - After Release the page pointer must not be used: the frame may be
//     evicted and reused by the next caller.
type PageGuard struct {
	mu       sync.Mutex
	bpm      *BufferPoolManager
	page     *storage.Page
	pageID   common.PageID
	dirty    bool
	released bool
}

// Page returns the guarded page. It stays valid only until Release.
func (g *PageGuard) Page() *storage.Page {
	return g.page
}

// PageID returns the id of the guarded page.
func (g *PageGuard) PageID() common.PageID {
	return g.pageID
}

// MarkDirty records that the page was modified. Multiple calls are harmless.
func (g *PageGuard) MarkDirty() {
	g.mu.Lock()
	g.dirty = true
	g.mu.Unlock()
}

// Released reports whether Release has already been called.
func (g *PageGuard) Released() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.released
}

// Release unpins the page, marking it dirty if MarkDirty was called.
// It is idempotent: the second and later calls do nothing and return nil.
func (g *PageGuard) Release() error {
	g.mu.Lock()
	defer g.mu.Unlock()

	if g.released {
		return nil
	}
	g.released = true
	return g.bpm.UnpinPage(g.pageID, g.dirty)
}

// FetchPageGuarded fetches pageID and returns a guard that pins it.
// Equivalent to FetchPage followed by wrapping the pin in a guard.
func (bpm *BufferPoolManager) FetchPageGuarded(pageID common.PageID) (*PageGuard, error) {
	page, err := bpm.FetchPage(pageID)
	if err != nil {
		return nil, err
	}
	return &PageGuard{bpm: bpm, page: page, pageID: pageID}, nil
}

// NewPageGuarded allocates a new page and returns a guard that pins it.
// The new page id is available as guard.PageID().
func (bpm *BufferPoolManager) NewPageGuarded() (*PageGuard, error) {
	page, pageID, err := bpm.NewPage()
	if err != nil {
		return nil, err
	}
	return &PageGuard{bpm: bpm, page: page, pageID: pageID}, nil
}
