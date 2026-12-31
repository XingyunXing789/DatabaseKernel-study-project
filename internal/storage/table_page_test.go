package storage

import (
	"bytes"
	"errors"
	"testing"

	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/common"
)

func newTablePage(t *testing.T) (*Page, *TablePage) {
	t.Helper()
	p := NewPage()
	return p, FormatTablePage(p)
}

func record(size int, fill byte) []byte {
	b := bytes.Repeat([]byte{fill}, size)
	return b
}

func TestFormatTablePageInitialState(t *testing.T) {
	_, tp := newTablePage(t)
	if tp.TupleCount() != 0 || tp.NumSlots() != 0 {
		t.Fatalf("fresh page: tuples=%d slots=%d, want 0/0", tp.TupleCount(), tp.NumSlots())
	}
	if tp.NextPageID() != common.InvalidPageID {
		t.Fatalf("NextPageID = %d, want %d", tp.NextPageID(), common.InvalidPageID)
	}
	if got, want := tp.FreeSpace(), common.PageSize-tablePageHeaderSize; got != want {
		t.Fatalf("FreeSpace = %d, want %d", got, want)
	}
	tp.SetNextPageID(7)
	if tp.NextPageID() != 7 {
		t.Fatalf("NextPageID = %d, want 7", tp.NextPageID())
	}
}

func TestOpenUnformattedPageFails(t *testing.T) {
	if _, err := OpenTablePage(NewPage()); !errors.Is(err, ErrNotTablePage) {
		t.Fatalf("OpenTablePage(zero page): err = %v, want ErrNotTablePage", err)
	}
	p, _ := newTablePage(t)
	p.Data()[offNumSlots] = 0
	writeI32(p.Data(), offFreeSpacePtr, 4) // below the header size
	if _, err := OpenTablePage(p); !errors.Is(err, ErrNotTablePage) {
		t.Fatalf("OpenTablePage(corrupt header): err = %v, want ErrNotTablePage", err)
	}
}

func TestInsertGetDelete(t *testing.T) {
	_, tp := newTablePage(t)

	slot0, ok := tp.InsertTuple([]byte("first"))
	if !ok || slot0 != 0 {
		t.Fatalf("InsertTuple(first) = %d, %v; want 0, true", slot0, ok)
	}
	slot1, ok := tp.InsertTuple([]byte("second"))
	if !ok || slot1 != 1 {
		t.Fatalf("InsertTuple(second) = %d, %v; want 1, true", slot1, ok)
	}
	if tp.TupleCount() != 2 || tp.NumSlots() != 2 {
		t.Fatalf("tuples=%d slots=%d, want 2/2", tp.TupleCount(), tp.NumSlots())
	}

	got, ok := tp.GetTuple(0)
	if !ok || string(got) != "first" {
		t.Fatalf("GetTuple(0) = %q, %v; want first, true", got, ok)
	}
	if _, ok := tp.GetTuple(2); ok {
		t.Fatalf("GetTuple(2) should fail on an empty slot")
	}

	if !tp.DeleteTuple(0) {
		t.Fatalf("DeleteTuple(0) = false")
	}
	if tp.DeleteTuple(0) {
		t.Fatalf("DeleteTuple(0) twice should fail")
	}
	if _, ok := tp.GetTuple(0); ok {
		t.Fatalf("GetTuple(0) should fail after delete")
	}
	if tp.TupleCount() != 1 {
		t.Fatalf("TupleCount = %d, want 1", tp.TupleCount())
	}

	// Slots are append-only: the new record gets slot 2, the tombstone stays.
	slot2, ok := tp.InsertTuple([]byte("third"))
	if !ok || slot2 != 2 {
		t.Fatalf("InsertTuple(third) = %d, %v; want 2, true", slot2, ok)
	}
	if got, ok := tp.GetTuple(2); !ok || string(got) != "third" {
		t.Fatalf("GetTuple(2) = %q, %v; want third, true", got, ok)
	}
}

func TestInsertFillsPageThenRejects(t *testing.T) {
	_, tp := newTablePage(t)

	// Page layout: 20 header + n*8 slots + n*1000 records <= 4096 gives n = 4.
	inserted := 0
	for {
		if _, ok := tp.InsertTuple(record(1000, byte('A'+inserted))); !ok {
			break
		}
		inserted++
		if inserted > 10 {
			t.Fatalf("page accepted more than 10 records of 1000 bytes")
		}
	}
	if inserted != 4 {
		t.Fatalf("inserted %d records of 1000 bytes, want 4", inserted)
	}
	if tp.TupleCount() != 4 || tp.NumSlots() != 4 {
		t.Fatalf("tuples=%d slots=%d, want 4/4", tp.TupleCount(), tp.NumSlots())
	}
	for i := 0; i < inserted; i++ {
		got, ok := tp.GetTuple(uint32(i))
		if !ok || !bytes.Equal(got, record(1000, byte('A'+i))) {
			t.Fatalf("slot %d content was corrupted or lost", i)
		}
	}
}

func TestDeleteThenInsertCompactsPage(t *testing.T) {
	_, tp := newTablePage(t)

	// 5 records of 800 bytes: 20 + 5*8 + 4000 = 4060 <= 4096.
	for i := 0; i < 5; i++ {
		if _, ok := tp.InsertTuple(record(800, byte('A'+i))); !ok {
			t.Fatalf("insert #%d failed", i)
		}
	}
	if _, ok := tp.InsertTuple(record(1500, 'x')); ok {
		t.Fatalf("page should be full after five 800-byte records")
	}
	if got, want := tp.FreeSpace(), 36; got != want {
		t.Fatalf("FreeSpace = %d, want %d", got, want)
	}

	// Delete slots 1 and 3: 1600 bytes are free in total but fragmented.
	if !tp.DeleteTuple(1) || !tp.DeleteTuple(3) {
		t.Fatalf("delete failed")
	}
	if got := tp.FreeSpace(); got > 100 {
		t.Fatalf("contiguous FreeSpace = %d, expected a small fragmented gap", got)
	}
	if got := tp.TotalFreeSpace(); got < 1500 {
		t.Fatalf("TotalFreeSpace = %d, want >= 1500", got)
	}

	// 1500 bytes cannot fit in the 36-byte contiguous gap, so InsertTuple
	// must compact first.
	big := record(1500, 'Z')
	slot, ok := tp.InsertTuple(big)
	if !ok {
		t.Fatalf("InsertTuple(1500 bytes) failed after deletes; compaction did not happen")
	}
	if slot != 5 {
		t.Fatalf("new slot = %d, want 5", slot)
	}
	if tp.TupleCount() != 4 {
		t.Fatalf("TupleCount = %d, want 4", tp.TupleCount())
	}

	// Live records survived the repacking untouched.
	for _, i := range []int{0, 2, 4} {
		got, ok := tp.GetTuple(uint32(i))
		if !ok || !bytes.Equal(got, record(800, byte('A'+i))) {
			t.Fatalf("slot %d was corrupted by compaction", i)
		}
	}
	if got, ok := tp.GetTuple(5); !ok || !bytes.Equal(got, big) {
		t.Fatalf("slot 5 content mismatch after compaction")
	}
	if _, ok := tp.GetTuple(1); ok {
		t.Fatalf("deleted slot 1 came back to life after compaction")
	}
	if _, ok := tp.GetTuple(3); ok {
		t.Fatalf("deleted slot 3 came back to life after compaction")
	}
}

func TestCompactReclaimsTombstoneSpace(t *testing.T) {
	_, tp := newTablePage(t)
	for i := 0; i < 5; i++ {
		if _, ok := tp.InsertTuple(record(700, byte('a'+i))); !ok {
			t.Fatalf("insert #%d failed", i)
		}
	}
	before := tp.FreeSpace()
	totalBefore := tp.TotalFreeSpace()

	if !tp.DeleteTuple(0) || !tp.DeleteTuple(2) || !tp.DeleteTuple(4) {
		t.Fatalf("delete failed")
	}
	if tp.FreeSpace() != before {
		t.Fatalf("deleting should not change contiguous free space yet: %d vs %d", tp.FreeSpace(), before)
	}
	if tp.TotalFreeSpace() != totalBefore+3*700 {
		t.Fatalf("TotalFreeSpace = %d, want %d", tp.TotalFreeSpace(), totalBefore+3*700)
	}

	tp.Compact()
	if tp.FreeSpace() <= before {
		t.Fatalf("FreeSpace after Compact = %d, want > %d", tp.FreeSpace(), before)
	}
	if tp.TupleCount() != 2 || tp.NumSlots() != 5 {
		t.Fatalf("tuples=%d slots=%d, want 2/5", tp.TupleCount(), tp.NumSlots())
	}
	for _, i := range []int{1, 3} {
		got, ok := tp.GetTuple(uint32(i))
		if !ok || !bytes.Equal(got, record(700, byte('a'+i))) {
			t.Fatalf("slot %d corrupted by Compact", i)
		}
	}
}

func TestUpdateTupleInPlaceAndRejectGrowth(t *testing.T) {
	p, tp := newTablePage(t)
	slot, ok := tp.InsertTuple([]byte("hello world"))
	if !ok {
		t.Fatalf("InsertTuple failed")
	}

	if !tp.UpdateTuple(slot, []byte("hi")) {
		t.Fatalf("UpdateTuple with a shorter record should succeed in place")
	}
	got, ok := tp.GetTuple(slot)
	if !ok || string(got) != "hi" {
		t.Fatalf("GetTuple after shrink = %q, %v; want hi, true", got, ok)
	}

	if tp.UpdateTuple(slot, []byte("this record is longer than before")) {
		t.Fatalf("UpdateTuple with a longer record should be rejected in place")
	}
	got, ok = tp.GetTuple(slot)
	if !ok || string(got) != "hi" {
		t.Fatalf("rejected update must leave the old record intact, got %q", got)
	}

	if tp.UpdateTuple(99, []byte("x")) {
		t.Fatalf("UpdateTuple on a missing slot should fail")
	}
	// The page still parses as a table page after the shrink hole.
	if _, err := OpenTablePage(p); err != nil {
		t.Fatalf("OpenTablePage after update: %v", err)
	}
}

func TestRecordSizeBounds(t *testing.T) {
	_, tp := newTablePage(t)
	if _, ok := tp.InsertTuple(record(MaxRecordSize+1, 'x')); ok {
		t.Fatalf("record larger than MaxRecordSize should not fit")
	}
	if _, ok := tp.InsertTuple(record(MaxRecordSize, 'x')); !ok {
		t.Fatalf("record of exactly MaxRecordSize should fit")
	}
	if _, ok := tp.InsertTuple([]byte("one more")); ok {
		t.Fatalf("page should be full after a MaxRecordSize record")
	}
}
