package buffer

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/common"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/storage"
)

func newTestPool(t *testing.T, poolSize int) (*BufferPoolManager, *storage.DiskManager, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.db")
	dm, err := storage.OpenDiskManager(path)
	if err != nil {
		t.Fatalf("OpenDiskManager: %v", err)
	}
	t.Cleanup(func() { _ = dm.Close() })
	return NewBufferPoolManager(poolSize, dm), dm, path
}

func fill(page *storage.Page, b byte) {
	for i := range page.Data() {
		page.Data()[i] = b
	}
}

func TestFetchPageReadsFromDiskAndCachesHit(t *testing.T) {
	bpm, dm, _ := newTestPool(t, 2)

	// Seed page 0 on disk directly through the disk manager.
	id := dm.AllocatePage()
	seed := storage.NewPage()
	fill(seed, 0xAA)
	if err := dm.WritePage(id, seed); err != nil {
		t.Fatalf("WritePage: %v", err)
	}

	first, err := bpm.FetchPage(0)
	if err != nil {
		t.Fatalf("FetchPage(0): %v", err)
	}
	if first.Data()[0] != 0xAA {
		t.Fatalf("first byte = %#x, want 0xAA", first.Data()[0])
	}
	if err := bpm.UnpinPage(0, false); err != nil {
		t.Fatalf("UnpinPage: %v", err)
	}

	second, err := bpm.FetchPage(0)
	if err != nil {
		t.Fatalf("FetchPage(0) second time: %v", err)
	}
	if second != first {
		t.Fatalf("cache hit returned a different page pointer; the page was reloaded from disk")
	}
	if err := bpm.UnpinPage(0, false); err != nil {
		t.Fatalf("UnpinPage: %v", err)
	}
}

func TestNewPageIsWrittenBackOnlyWhenDirtyAndEvicted(t *testing.T) {
	bpm, dm, _ := newTestPool(t, 2)
	_ = dm

	p0, id0, err := bpm.NewPage()
	if err != nil {
		t.Fatalf("NewPage: %v", err)
	}
	if id0 != 0 {
		t.Fatalf("first page id = %d, want 0", id0)
	}
	fill(p0, 0x11)
	if err := bpm.UnpinPage(id0, true); err != nil {
		t.Fatalf("UnpinPage: %v", err)
	}

	p1, id1, err := bpm.NewPage()
	if err != nil {
		t.Fatalf("NewPage: %v", err)
	}
	fill(p1, 0x22)
	if err := bpm.UnpinPage(id1, true); err != nil {
		t.Fatalf("UnpinPage: %v", err)
	}

	// The pool is full (2 frames). Both pages have one access, so both have
	// infinite k-distance and the older one (page 0) is evicted first.
	p2, _, err := bpm.NewPage()
	if err != nil {
		t.Fatalf("NewPage after pool is full: %v", err)
	}
	fill(p2, 0x33)
	if err := bpm.UnpinPage(2, true); err != nil {
		t.Fatalf("UnpinPage: %v", err)
	}

	// Evicting page 0 must have written it back to disk.
	got := storage.NewPage()
	if err := dm.ReadPage(0, got); err != nil {
		t.Fatalf("ReadPage(0): %v", err)
	}
	if got.Data()[0] != 0x11 {
		t.Fatalf("page 0 on disk = %#x, want 0x11 after dirty eviction", got.Data()[0])
	}
}

func TestPinnedPageIsNeverEvicted(t *testing.T) {
	bpm, dm, _ := newTestPool(t, 2)

	pinned, id0, err := bpm.NewPage()
	if err != nil {
		t.Fatalf("NewPage: %v", err)
	}
	fill(pinned, 0x44)

	other, id1, err := bpm.NewPage()
	if err != nil {
		t.Fatalf("NewPage: %v", err)
	}
	fill(other, 0x55)
	if err := bpm.UnpinPage(id1, true); err != nil {
		t.Fatalf("UnpinPage: %v", err)
	}

	// Pool is full; page 0 is still pinned, so page 1 must be the victim.
	evictor, id2, err := bpm.NewPage()
	if err != nil {
		t.Fatalf("NewPage: %v", err)
	}
	fill(evictor, 0x66)
	if id2 != 2 {
		t.Fatalf("page id = %d, want 2", id2)
	}

	again, err := bpm.FetchPage(id0)
	if err != nil {
		t.Fatalf("FetchPage(0): %v", err)
	}
	if again != pinned {
		t.Fatalf("pinned page was evicted and reloaded from disk")
	}
	if again.Data()[0] != 0x44 {
		t.Fatalf("pinned page first byte = %#x, want 0x44", again.Data()[0])
	}
	if err := bpm.UnpinPage(id0, false); err != nil {
		t.Fatalf("UnpinPage: %v", err)
	}
	if err := bpm.UnpinPage(id0, false); err != nil {
		t.Fatalf("UnpinPage(second pin): %v", err)
	}
	if err := bpm.UnpinPage(id2, true); err != nil {
		t.Fatalf("UnpinPage: %v", err)
	}

	got := storage.NewPage()
	if err := dm.ReadPage(id1, got); err != nil {
		t.Fatalf("ReadPage(1): %v", err)
	}
	if got.Data()[0] != 0x55 {
		t.Fatalf("page 1 on disk = %#x, want 0x55", got.Data()[0])
	}
}

func TestAllFramesPinnedReturnsNoFreeFrame(t *testing.T) {
	bpm, dm, _ := newTestPool(t, 1)

	_, id0, err := bpm.NewPage()
	if err != nil {
		t.Fatalf("NewPage: %v", err)
	}
	dm.AllocatePage() // page 1 exists on disk but has no frame

	if _, _, err := bpm.NewPage(); !errors.Is(err, ErrNoFreeFrame) {
		t.Fatalf("NewPage with all frames pinned: err = %v, want ErrNoFreeFrame", err)
	}
	if _, err := bpm.FetchPage(1); !errors.Is(err, ErrNoFreeFrame) {
		t.Fatalf("FetchPage with all frames pinned: err = %v, want ErrNoFreeFrame", err)
	}

	if err := bpm.UnpinPage(id0, false); err != nil {
		t.Fatalf("UnpinPage: %v", err)
	}
	if _, _, err := bpm.NewPage(); err != nil {
		t.Fatalf("NewPage after unpin: %v", err)
	}
}

func TestFlushPageAndFlushAllPages(t *testing.T) {
	bpm, dm, _ := newTestPool(t, 4)

	p0, id0, err := bpm.NewPage()
	if err != nil {
		t.Fatalf("NewPage: %v", err)
	}
	fill(p0, 0x71)
	if err := bpm.UnpinPage(id0, true); err != nil {
		t.Fatalf("UnpinPage: %v", err)
	}
	p1, id1, err := bpm.NewPage()
	if err != nil {
		t.Fatalf("NewPage: %v", err)
	}
	fill(p1, 0x72)
	if err := bpm.UnpinPage(id1, true); err != nil {
		t.Fatalf("UnpinPage: %v", err)
	}

	// Nothing has been written to disk yet.
	got := storage.NewPage()
	if err := dm.ReadPage(id0, got); err != nil {
		t.Fatalf("ReadPage(0): %v", err)
	}
	if got.Data()[0] != 0 {
		t.Fatalf("page 0 on disk = %#x before flush, want 0", got.Data()[0])
	}

	if err := bpm.FlushPage(id0); err != nil {
		t.Fatalf("FlushPage(0): %v", err)
	}
	if err := dm.ReadPage(id0, got); err != nil {
		t.Fatalf("ReadPage(0): %v", err)
	}
	if got.Data()[0] != 0x71 {
		t.Fatalf("page 0 on disk = %#x after FlushPage, want 0x71", got.Data()[0])
	}
	if err := dm.ReadPage(id1, got); err != nil {
		t.Fatalf("ReadPage(1): %v", err)
	}
	if got.Data()[0] != 0 {
		t.Fatalf("page 1 on disk = %#x before FlushAllPages, want 0", got.Data()[0])
	}

	if err := bpm.FlushAllPages(); err != nil {
		t.Fatalf("FlushAllPages: %v", err)
	}
	if err := dm.ReadPage(id1, got); err != nil {
		t.Fatalf("ReadPage(1): %v", err)
	}
	if got.Data()[0] != 0x72 {
		t.Fatalf("page 1 on disk = %#x after FlushAllPages, want 0x72", got.Data()[0])
	}
}

func TestDataSurvivesReopenThroughBufferPool(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	dm, err := storage.OpenDiskManager(path)
	if err != nil {
		t.Fatalf("OpenDiskManager: %v", err)
	}
	bpm := NewBufferPoolManager(3, dm)
	for i := 0; i < 5; i++ {
		page, _, err := bpm.NewPage()
		if err != nil {
			t.Fatalf("NewPage #%d: %v", i, err)
		}
		fill(page, byte(0xC0+i))
		if err := bpm.UnpinPage(common.PageID(i), true); err != nil {
			t.Fatalf("UnpinPage(%d): %v", i, err)
		}
	}
	if err := bpm.FlushAllPages(); err != nil {
		t.Fatalf("FlushAllPages: %v", err)
	}
	if err := dm.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	dm2, err := storage.OpenDiskManager(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer dm2.Close()
	bpm2 := NewBufferPoolManager(2, dm2)

	for i := 0; i < 5; i++ {
		page, err := bpm2.FetchPage(common.PageID(i))
		if err != nil {
			t.Fatalf("FetchPage(%d): %v", i, err)
		}
		if page.Data()[0] != byte(0xC0+i) {
			t.Fatalf("page %d first byte = %#x after reopen, want %#x", i, page.Data()[0], byte(0xC0+i))
		}
		if err := bpm2.UnpinPage(common.PageID(i), false); err != nil {
			t.Fatalf("UnpinPage(%d): %v", i, err)
		}
	}
}

func TestEvictionPrefersLargestKDistance(t *testing.T) {
	bpm, dm, _ := newTestPool(t, 3)

	// Create pages 0, 1, 2; each has exactly one access and is unpinned.
	for i := 0; i < 3; i++ {
		page, id, err := bpm.NewPage()
		if err != nil {
			t.Fatalf("NewPage #%d: %v", i, err)
		}
		fill(page, byte(0x80+i))
		if err := bpm.UnpinPage(id, true); err != nil {
			t.Fatalf("UnpinPage(%d): %v", i, err)
		}
	}

	// Touch pages 0 and 1 again, giving them two accesses (finite distance).
	// Page 2 still has a single access, so it must be evicted first.
	for _, id := range []common.PageID{0, 1} {
		if _, err := bpm.FetchPage(id); err != nil {
			t.Fatalf("FetchPage(%d): %v", id, err)
		}
		if err := bpm.UnpinPage(id, false); err != nil {
			t.Fatalf("UnpinPage(%d): %v", id, err)
		}
	}

	next, _, err := bpm.NewPage()
	if err != nil {
		t.Fatalf("NewPage: %v", err)
	}
	fill(next, 0x83)

	got := storage.NewPage()
	if err := dm.ReadPage(2, got); err != nil {
		t.Fatalf("ReadPage(2): %v", err)
	}
	if got.Data()[0] != 0x82 {
		t.Fatalf("page 2 on disk = %#x, want 0x82 (page 2 should have been evicted)", got.Data()[0])
	}
	if err := dm.ReadPage(0, got); err != nil {
		t.Fatalf("ReadPage(0): %v", err)
	}
	if got.Data()[0] != 0 {
		t.Fatalf("page 0 on disk = %#x, want 0 (page 0 should still be cached)", got.Data()[0])
	}
}

func TestUnpinAndFlushErrors(t *testing.T) {
	bpm, _, _ := newTestPool(t, 2)

	if err := bpm.UnpinPage(0, false); !errors.Is(err, ErrPageNotInPool) {
		t.Fatalf("UnpinPage(unknown): err = %v, want ErrPageNotInPool", err)
	}
	if err := bpm.FlushPage(0); !errors.Is(err, ErrPageNotInPool) {
		t.Fatalf("FlushPage(unknown): err = %v, want ErrPageNotInPool", err)
	}

	_, id, err := bpm.NewPage()
	if err != nil {
		t.Fatalf("NewPage: %v", err)
	}
	if err := bpm.UnpinPage(id, false); err != nil {
		t.Fatalf("UnpinPage: %v", err)
	}
	if err := bpm.UnpinPage(id, false); !errors.Is(err, ErrPageNotPinned) {
		t.Fatalf("UnpinPage on unpinned page: err = %v, want ErrPageNotPinned", err)
	}
}
