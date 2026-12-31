package storage

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/common"
)

func mustOpen(t *testing.T, path string) *DiskManager {
	t.Helper()
	dm, err := OpenDiskManager(path)
	if err != nil {
		t.Fatalf("OpenDiskManager(%q): %v", path, err)
	}
	t.Cleanup(func() { _ = dm.Close() })
	return dm
}

func mustAllocate(t *testing.T, dm *DiskManager) common.PageID {
	t.Helper()
	id, err := dm.AllocatePage()
	if err != nil {
		t.Fatalf("AllocatePage: %v", err)
	}
	return id
}

func fillPage(p *Page, b byte) {
	for i := range p.Data() {
		p.Data()[i] = b
	}
}

func TestAllocatePageIsMonotonic(t *testing.T) {
	dm := mustOpen(t, filepath.Join(t.TempDir(), "test.db"))
	if got := dm.NumPages(); got != 0 {
		t.Fatalf("NumPages = %d, want 0", got)
	}
	for want := common.PageID(0); want < 5; want++ {
		got, err := dm.AllocatePage()
		if err != nil {
			t.Fatalf("AllocatePage: %v", err)
		}
		if got != want {
			t.Fatalf("AllocatePage = %d, want %d", got, want)
		}
	}
	if got := dm.NumPages(); got != 5 {
		t.Fatalf("NumPages = %d, want 5", got)
	}
}

func TestWriteAndReadBackPages(t *testing.T) {
	dm := mustOpen(t, filepath.Join(t.TempDir(), "test.db"))
	for i := 0; i < 4; i++ {
		id := mustAllocate(t, dm)
		p := NewPage()
		fillPage(p, byte(i+1))
		if err := dm.WritePage(id, p); err != nil {
			t.Fatalf("WritePage(%d): %v", id, err)
		}
	}
	for i := 0; i < 4; i++ {
		got := NewPage()
		if err := dm.ReadPage(common.PageID(i), got); err != nil {
			t.Fatalf("ReadPage(%d): %v", i, err)
		}
		for j, b := range got.Data() {
			if b != byte(i+1) {
				t.Fatalf("page %d byte %d = %d, want %d", i, j, b, byte(i+1))
			}
		}
	}
}

func TestReopenKeepsPagesAndNextID(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	dm := mustOpen(t, path)
	for i := 0; i < 3; i++ {
		id := mustAllocate(t, dm)
		p := NewPage()
		fillPage(p, byte(0x10+i))
		if err := dm.WritePage(id, p); err != nil {
			t.Fatalf("WritePage(%d): %v", id, err)
		}
	}
	if err := dm.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	reopened, err := OpenDiskManager(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer reopened.Close()

	if got := reopened.NumPages(); got != 3 {
		t.Fatalf("NumPages after reopen = %d, want 3", got)
	}
	got := NewPage()
	if err := reopened.ReadPage(1, got); err != nil {
		t.Fatalf("ReadPage(1): %v", err)
	}
	for j, b := range got.Data() {
		if b != 0x11 {
			t.Fatalf("page 1 byte %d = %d after reopen, want %d", j, b, 0x11)
		}
	}
	if id, err := reopened.AllocatePage(); err != nil || id != 3 {
		t.Fatalf("AllocatePage after reopen = (%d, %v), want (3, nil)", id, err)
	}
}

func TestReadUnallocatedPageFails(t *testing.T) {
	dm := mustOpen(t, filepath.Join(t.TempDir(), "test.db"))
	err := dm.ReadPage(0, NewPage())
	if !errors.Is(err, ErrPageOutOfRange) {
		t.Fatalf("ReadPage(0) error = %v, want ErrPageOutOfRange", err)
	}
}

func TestWriteUnallocatedPageFails(t *testing.T) {
	dm := mustOpen(t, filepath.Join(t.TempDir(), "test.db"))
	if err := dm.WritePage(0, NewPage()); !errors.Is(err, ErrPageOutOfRange) {
		t.Fatalf("WritePage(0) error = %v, want ErrPageOutOfRange", err)
	}
	mustAllocate(t, dm)
	if err := dm.WritePage(1, NewPage()); !errors.Is(err, ErrPageOutOfRange) {
		t.Fatalf("WritePage(1) error = %v, want ErrPageOutOfRange", err)
	}
}

func TestReadAllocatedButUnwrittenPageIsZero(t *testing.T) {
	dm := mustOpen(t, filepath.Join(t.TempDir(), "test.db"))
	mustAllocate(t, dm)
	mustAllocate(t, dm)
	p := NewPage()
	fillPage(p, 0xFF)
	if err := dm.ReadPage(1, p); err != nil {
		t.Fatalf("ReadPage(1): %v", err)
	}
	for i, b := range p.Data() {
		if b != 0 {
			t.Fatalf("byte %d = %d, want 0 for unwritten page", i, b)
		}
	}
}

func TestNeighborPagesAreNotTouched(t *testing.T) {
	dm := mustOpen(t, filepath.Join(t.TempDir(), "test.db"))
	for i := 0; i < 3; i++ {
		id := mustAllocate(t, dm)
		p := NewPage()
		fillPage(p, byte(0xA0+i))
		if err := dm.WritePage(id, p); err != nil {
			t.Fatalf("WritePage(%d): %v", id, err)
		}
	}
	got := NewPage()
	if err := dm.ReadPage(1, got); err != nil {
		t.Fatalf("ReadPage(1): %v", err)
	}
	for i, b := range got.Data() {
		if b != 0xA1 {
			t.Fatalf("page 1 byte %d = %d, want %d", i, b, 0xA1)
		}
	}
}

func TestPageOffsetMatchesFormula(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	dm := mustOpen(t, path)
	for i := common.PageID(0); i < 8; i++ {
		mustAllocate(t, dm)
	}
	p := NewPage()
	fillPage(p, 0x5A)
	if err := dm.WritePage(7, p); err != nil {
		t.Fatalf("WritePage(7): %v", err)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if got, want := len(raw), 8*common.PageSize; got != want {
		t.Fatalf("file size = %d, want %d", got, want)
	}
	offset := 7 * common.PageSize
	for i := 0; i < common.PageSize; i++ {
		if raw[offset+i] != 0x5A {
			t.Fatalf("file byte at offset %d = %d, want 0x5A", offset+i, raw[offset+i])
		}
	}
	if raw[offset-1] != 0 {
		t.Fatalf("byte before page 7 = %d, want 0", raw[offset-1])
	}
}

func TestOpenRejectsFileWithPartialPage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "broken.db")
	if err := os.WriteFile(path, make([]byte, 100), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if _, err := OpenDiskManager(path); err == nil {
		t.Fatalf("OpenDiskManager accepted a file whose size is not a multiple of PageSize")
	}
}

func TestFlushDoesNotLoseData(t *testing.T) {
	dm := mustOpen(t, filepath.Join(t.TempDir(), "test.db"))
	id := mustAllocate(t, dm)
	p := NewPage()
	fillPage(p, 0x3C)
	if err := dm.WritePage(id, p); err != nil {
		t.Fatalf("WritePage: %v", err)
	}
	if err := dm.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	got := NewPage()
	if err := dm.ReadPage(id, got); err != nil {
		t.Fatalf("ReadPage: %v", err)
	}
	if got.Data()[0] != 0x3C {
		t.Fatalf("first byte = %d, want 0x3C", got.Data()[0])
	}
}

func TestAllocatePageExtendsFileImmediately(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	dm := mustOpen(t, path)
	for i := 0; i < 3; i++ {
		mustAllocate(t, dm)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if want := int64(3 * common.PageSize); info.Size() != want {
		t.Fatalf("file size after 3 allocations = %d, want %d", info.Size(), want)
	}
}

func TestAllocatedButUnwrittenPageSurvivesReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	dm := mustOpen(t, path)

	for i := 0; i < 5; i++ {
		mustAllocate(t, dm)
	}
	p := NewPage()
	fillPage(p, 0x7E)
	if err := dm.WritePage(0, p); err != nil {
		t.Fatalf("WritePage(0): %v", err)
	}
	if err := dm.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	reopened, err := OpenDiskManager(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer reopened.Close()

	if got := reopened.NumPages(); got != 5 {
		t.Fatalf("NumPages after reopen = %d, want 5 (allocated pages must not disappear)", got)
	}
	got := NewPage()
	fillPage(got, 0xFF)
	if err := reopened.ReadPage(4, got); err != nil {
		t.Fatalf("ReadPage(4) after reopen: %v", err)
	}
	for i, b := range got.Data() {
		if b != 0 {
			t.Fatalf("page 4 byte %d = %d, want 0 for an unwritten page", i, b)
		}
	}
	if id, err := reopened.AllocatePage(); err != nil || id != 5 {
		t.Fatalf("AllocatePage after reopen = (%d, %v), want (5, nil)", id, err)
	}
}
