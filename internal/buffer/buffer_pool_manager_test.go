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
	id, err := dm.AllocatePage()
	if err != nil {
		t.Fatalf("AllocatePage: %v", err)
	}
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
	if _, err := dm.AllocatePage(); err != nil { // page 1 exists on disk but has no frame
		t.Fatalf("AllocatePage: %v", err)
	}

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

func TestStatsCountHitsMissesEvictionsAndWriteBacks(t *testing.T) {
	bpm, dm, _ := newTestPool(t, 2)

	// Two pages already exist on disk.
	for i := 0; i < 2; i++ {
		id, err := dm.AllocatePage()
		if err != nil {
			t.Fatalf("AllocatePage: %v", err)
		}
		seed := storage.NewPage()
		fill(seed, byte(0x30+i))
		if err := dm.WritePage(id, seed); err != nil {
			t.Fatalf("WritePage(%d): %v", id, err)
		}
	}

	// Miss page 0, hit page 0, miss page 1, hit page 0 again (0 is still cached).
	for _, step := range []struct {
		id  common.PageID
		hit bool
	}{{0, false}, {0, true}, {1, false}, {0, true}} {
		if _, err := bpm.FetchPage(step.id); err != nil {
			t.Fatalf("FetchPage(%d): %v", step.id, err)
		}
		if err := bpm.UnpinPage(step.id, true); err != nil {
			t.Fatalf("UnpinPage(%d): %v", step.id, err)
		}
	}

	// Pool size 2, frames hold pages 0 and 1. NewPage forces one eviction:
	// both frames have two accesses now, so distance picks the victim; the
	// evicted page is dirty and must be written back.
	extra, extraID, err := bpm.NewPage()
	if err != nil {
		t.Fatalf("NewPage: %v", err)
	}
	fill(extra, 0x3F)
	if err := bpm.UnpinPage(extraID, false); err != nil {
		t.Fatalf("UnpinPage: %v", err)
	}

	stats := bpm.Stats()
	if stats.Hits != 2 {
		t.Fatalf("Hits = %d, want 2", stats.Hits)
	}
	if stats.Misses != 2 {
		t.Fatalf("Misses = %d, want 2", stats.Misses)
	}
	if stats.Evictions != 1 {
		t.Fatalf("Evictions = %d, want 1", stats.Evictions)
	}
	if stats.WriteBacks != 1 {
		t.Fatalf("WriteBacks = %d, want 1", stats.WriteBacks)
	}
}

func TestScanLoopHitRates(t *testing.T) {
	const (
		numPages = 16
		poolSize = 4
	)
	bpm, dm, _ := newTestPool(t, poolSize)
	for i := 0; i < numPages; i++ {
		if _, err := dm.AllocatePage(); err != nil {
			t.Fatalf("AllocatePage: %v", err)
		}
	}
	visit := func(id common.PageID) {
		t.Helper()
		if _, err := bpm.FetchPage(id); err != nil {
			t.Fatalf("FetchPage(%d): %v", id, err)
		}
		if err := bpm.UnpinPage(id, false); err != nil {
			t.Fatalf("UnpinPage(%d): %v", id, err)
		}
	}

	// Phase 1: one sequential scan over all 16 pages. Every access is the
	// first touch of that page, so every access must miss.
	for id := common.PageID(0); id < numPages; id++ {
		visit(id)
	}
	s1 := bpm.Stats()
	if s1.Hits != 0 || s1.Misses != numPages {
		t.Fatalf("after scan: stats = %+v, want 0 hits and %d misses", s1, numPages)
	}

	// Phase 2: loop over 4 hot pages (working set == pool size) six times.
	// The first round warms the pool (4 misses); the next five rounds must
	// all hit (5 * 4 = 20 hits).
	for round := 0; round < 6; round++ {
		for id := common.PageID(0); id < 4; id++ {
			visit(id)
		}
	}
	s2 := bpm.Stats()
	if got := s2.Hits - s1.Hits; got != 20 {
		t.Fatalf("hot loop (working set 4, pool 4) added %d hits, want 20", got)
	}
	if got := s2.Misses - s1.Misses; got != 4 {
		t.Fatalf("hot loop (working set 4, pool 4) added %d misses, want 4", got)
	}

	// Phase 3: loops over 8 pages (working set 2x pool size) six times.
	// The frames holding pages 1..3 were hot in phase 2, so they have a
	// finite k-distance; the cold pages loaded by this scan flood have
	// infinite distance and are evicted first. LRU-K therefore keeps the
	// hot frames: round 1 hits all 4 hot pages, later rounds keep 3 of
	// them, for 4 + 5*3 = 19 hits out of 48 accesses.
	for round := 0; round < 6; round++ {
		for id := common.PageID(0); id < 8; id++ {
			visit(id)
		}
	}
	s3 := bpm.Stats()
	if got := s3.Hits - s2.Hits; got != 19 {
		t.Fatalf("scan flood (working set 8, pool 4) added %d hits, want 19", got)
	}
	if got := s3.Misses - s2.Misses; got != 29 {
		t.Fatalf("scan flood added %d misses, want 29", got)
	}
}

func runWarmThenFlood(t *testing.T, k, poolSize int) (hits int) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "warm-flood.db")
	dm, err := storage.OpenDiskManager(path)
	if err != nil {
		t.Fatalf("OpenDiskManager: %v", err)
	}
	t.Cleanup(func() { _ = dm.Close() })
	bpm := NewBufferPoolManagerWithK(poolSize, dm, k)
	for i := 0; i < 8; i++ {
		if _, err := dm.AllocatePage(); err != nil {
			t.Fatalf("AllocatePage: %v", err)
		}
	}

	visit := func(id common.PageID) {
		t.Helper()
		if _, err := bpm.FetchPage(id); err != nil {
			t.Fatalf("FetchPage(%d): %v", id, err)
		}
		if err := bpm.UnpinPage(id, false); err != nil {
			t.Fatalf("UnpinPage(%d): %v", id, err)
		}
	}
	for round := 0; round < 3; round++ {
		for id := common.PageID(0); id < 4; id++ {
			visit(id)
		}
	}
	before := bpm.Stats().Hits
	for round := 0; round < 6; round++ {
		for id := common.PageID(0); id < 8; id++ {
			visit(id)
		}
	}
	return bpm.Stats().Hits - before
}

func TestLRUKProtectsHotFramesUnlikeLRU(t *testing.T) {
	// Same workload: warm 4 hot pages, then flood with an 8-page scan six
	// times, using a pool of 4 frames. Plain LRU (K=1) evicts hot pages
	// during the flood; LRU-K (K=2) keeps frames that proved reuse.
	if got := runWarmThenFlood(t, 1, 4); got != 4 {
		t.Fatalf("K=1 (LRU) hits during flood = %d, want 4", got)
	}
	if got := runWarmThenFlood(t, 2, 4); got != 19 {
		t.Fatalf("K=2 (LRU-K) hits during flood = %d, want 19", got)
	}
}
