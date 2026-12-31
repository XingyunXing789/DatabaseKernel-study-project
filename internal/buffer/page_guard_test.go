package buffer

import (
	"errors"
	"testing"

	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/storage"
)

func TestGuardReleasesPinAndMarksDirty(t *testing.T) {
	bpm, dm, _ := newTestPool(t, 1)

	guard, err := bpm.NewPageGuarded()
	if err != nil {
		t.Fatalf("NewPageGuarded: %v", err)
	}
	fill(guard.Page(), 0x91)
	guard.MarkDirty()
	if err := guard.Release(); err != nil {
		t.Fatalf("Release: %v", err)
	}
	if !guard.Released() {
		t.Fatalf("Released() = false after Release")
	}

	// With the only frame now unpinned, a new page must be able to evict the
	// guard's page and write it back.
	if _, err := bpm.NewPageGuarded(); err != nil {
		t.Fatalf("NewPageGuarded after Release: %v", err)
	}

	got := storage.NewPage()
	if err := dm.ReadPage(guard.PageID(), got); err != nil {
		t.Fatalf("ReadPage: %v", err)
	}
	if got.Data()[0] != 0x91 {
		t.Fatalf("dirty page first byte on disk = %#x, want 0x91", got.Data()[0])
	}
}

func TestGuardReleaseIsIdempotent(t *testing.T) {
	bpm, _, _ := newTestPool(t, 2)

	guard, err := bpm.NewPageGuarded()
	if err != nil {
		t.Fatalf("NewPageGuarded: %v", err)
	}
	if err := guard.Release(); err != nil {
		t.Fatalf("first Release: %v", err)
	}
	if err := guard.Release(); err != nil {
		t.Fatalf("second Release = %v, want nil (idempotent)", err)
	}
	if err := guard.Release(); err != nil {
		t.Fatalf("third Release = %v, want nil (idempotent)", err)
	}

	// The frame really was unpinned exactly once: both frames must be usable.
	if _, err := bpm.NewPageGuarded(); err != nil {
		t.Fatalf("NewPageGuarded #2: %v", err)
	}
	if _, err := bpm.NewPageGuarded(); err != nil {
		t.Fatalf("NewPageGuarded #3: %v", err)
	}
}

func TestGuardWithoutMarkDirtyIsNotWrittenBack(t *testing.T) {
	bpm, dm, _ := newTestPool(t, 1)

	guard, err := bpm.NewPageGuarded()
	if err != nil {
		t.Fatalf("NewPageGuarded: %v", err)
	}
	fill(guard.Page(), 0xAB)
	if err := guard.Release(); err != nil {
		t.Fatalf("Release: %v", err)
	}

	// Force eviction of the clean page.
	if _, err := bpm.NewPageGuarded(); err != nil {
		t.Fatalf("NewPageGuarded: %v", err)
	}

	got := storage.NewPage()
	fill(got, 0xFF)
	if err := dm.ReadPage(guard.PageID(), got); err != nil {
		t.Fatalf("ReadPage: %v", err)
	}
	if got.Data()[0] != 0 {
		t.Fatalf("clean evicted page first byte = %#x, want 0 (must not be written back)", got.Data()[0])
	}
	if stats := bpm.Stats(); stats.WriteBacks != 0 {
		t.Fatalf("WriteBacks = %d, want 0 for a clean eviction", stats.WriteBacks)
	}
}

func TestForgottenGuardPinsFramesUntilNoFreeFrame(t *testing.T) {
	bpm, _, _ := newTestPool(t, 2)

	g1, err := bpm.NewPageGuarded()
	if err != nil {
		t.Fatalf("NewPageGuarded #1: %v", err)
	}
	g2, err := bpm.NewPageGuarded()
	if err != nil {
		t.Fatalf("NewPageGuarded #2: %v", err)
	}
	if _, err := bpm.NewPageGuarded(); !errors.Is(err, ErrNoFreeFrame) {
		t.Fatalf("NewPageGuarded with two live guards: err = %v, want ErrNoFreeFrame", err)
	}

	if err := g1.Release(); err != nil {
		t.Fatalf("Release g1: %v", err)
	}
	if _, err := bpm.NewPageGuarded(); err != nil {
		t.Fatalf("NewPageGuarded after releasing one guard: %v", err)
	}
	if err := g2.Release(); err != nil {
		t.Fatalf("Release g2: %v", err)
	}
}

func TestFetchPageGuardedPinsSamePageAsFetchPage(t *testing.T) {
	bpm, dm, _ := newTestPool(t, 1)

	id, err := dm.AllocatePage()
	if err != nil {
		t.Fatalf("AllocatePage: %v", err)
	}
	seed := storage.NewPage()
	fill(seed, 0x5D)
	if err := dm.WritePage(id, seed); err != nil {
		t.Fatalf("WritePage: %v", err)
	}

	guard, err := bpm.FetchPageGuarded(id)
	if err != nil {
		t.Fatalf("FetchPageGuarded: %v", err)
	}
	if guard.PageID() != id {
		t.Fatalf("PageID = %d, want %d", guard.PageID(), id)
	}
	if guard.Page().Data()[0] != 0x5D {
		t.Fatalf("first byte = %#x, want 0x5D", guard.Page().Data()[0])
	}
	if _, err := bpm.NewPageGuarded(); !errors.Is(err, ErrNoFreeFrame) {
		t.Fatalf("pool should be fully pinned while the guard is alive, got err = %v", err)
	}
	if err := guard.Release(); err != nil {
		t.Fatalf("Release: %v", err)
	}
	if stats := bpm.Stats(); stats.Hits != 0 || stats.Misses != 1 {
		t.Fatalf("Stats = %+v, want 1 miss and 0 hits", stats)
	}
}

func TestGuardOnFetchNotFound(t *testing.T) {
	bpm, _, _ := newTestPool(t, 1)
	guard, err := bpm.FetchPageGuarded(0)
	if !errors.Is(err, storage.ErrPageOutOfRange) {
		t.Fatalf("FetchPageGuarded(0) on empty db: err = %v, want ErrPageOutOfRange", err)
	}
	if guard != nil {
		t.Fatalf("FetchPageGuarded returned a non-nil guard on error")
	}
}
