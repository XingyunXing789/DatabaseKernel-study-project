package table

import (
	"bytes"
	"errors"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/buffer"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/common"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/storage"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/types"
)

type heapEnv struct {
	path string
	dm   *storage.DiskManager
	bpm  *buffer.BufferPoolManager
	heap *Heap
}

func newHeapEnv(t *testing.T, poolSize int) *heapEnv {
	t.Helper()
	path := filepath.Join(t.TempDir(), "heap.db")
	dm, err := storage.OpenDiskManager(path)
	if err != nil {
		t.Fatalf("OpenDiskManager: %v", err)
	}
	bpm := buffer.NewBufferPoolManager(poolSize, dm)
	heap, err := CreateHeap(bpm)
	if err != nil {
		_ = dm.Close()
		t.Fatalf("CreateHeap: %v", err)
	}
	env := &heapEnv{path: path, dm: dm, bpm: bpm, heap: heap}
	t.Cleanup(func() { _ = dm.Close() })
	return env
}

func encodeInt(i int) []byte {
	return []byte(fmt.Sprintf("record-%04d-%s", i, bytes.Repeat([]byte("x"), 950)))
}

func TestInsertGetAndScan(t *testing.T) {
	env := newHeapEnv(t, 8)

	rids := make([]common.RID, 0, 10)
	for i := 0; i < 10; i++ {
		rid, err := env.heap.InsertTuple([]byte(fmt.Sprintf("row-%d", i)))
		if err != nil {
			t.Fatalf("InsertTuple(%d): %v", i, err)
		}
		if rid.PageID != env.heap.FirstPageID() {
			t.Fatalf("row %d landed on page %d, want first page %d", i, rid.PageID, env.heap.FirstPageID())
		}
		if rid.SlotNum != uint32(i) {
			t.Fatalf("row %d got slot %d, want %d", i, rid.SlotNum, i)
		}
		rids = append(rids, rid)
	}

	for i, rid := range rids {
		got, err := env.heap.GetTuple(rid)
		if err != nil {
			t.Fatalf("GetTuple(%s): %v", rid, err)
		}
		if want := fmt.Sprintf("row-%d", i); string(got) != want {
			t.Fatalf("GetTuple(%s) = %q, want %q", rid, got, want)
		}
	}

	seen := 0
	err := env.heap.Scan(func(rid common.RID, record []byte) bool {
		want := fmt.Sprintf("row-%d", seen)
		if string(record) != want {
			t.Fatalf("scan item %d = %q, want %q", seen, record, want)
		}
		if rid != rids[seen] {
			t.Fatalf("scan item %d has rid %s, want %s", seen, rid, rids[seen])
		}
		seen++
		return true
	})
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if seen != 10 {
		t.Fatalf("scan visited %d records, want 10", seen)
	}
}

func TestHeapSpansMultiplePagesAndStaysOrdered(t *testing.T) {
	env := newHeapEnv(t, 4)

	// ~970 bytes per record: 4 records fill a page (20 + 32 + 3880 = 3932).
	const total = 20
	rids := make([]common.RID, 0, total)
	records := make([][]byte, 0, total)
	for i := 0; i < total; i++ {
		rec := encodeInt(i)
		rid, err := env.heap.InsertTuple(rec)
		if err != nil {
			t.Fatalf("InsertTuple(%d): %v", i, err)
		}
		rids = append(rids, rid)
		records = append(records, rec)
	}

	pages := map[common.PageID]bool{}
	for _, rid := range rids {
		pages[rid.PageID] = true
	}
	if len(pages) < 5 {
		t.Fatalf("records occupy %d pages, want at least 5", len(pages))
	}
	if len(pages) > 6 {
		t.Fatalf("records occupy %d pages, want at most 6", len(pages))
	}
	if env.dm.NumPages() != len(pages) {
		t.Fatalf("disk has %d pages, want %d (one page per used page id)", env.dm.NumPages(), len(pages))
	}

	seen := 0
	err := env.heap.Scan(func(rid common.RID, record []byte) bool {
		if rid != rids[seen] {
			t.Fatalf("scan item %d rid = %s, want %s", seen, rid, rids[seen])
		}
		if !bytes.Equal(record, records[seen]) {
			t.Fatalf("scan item %d content mismatch", seen)
		}
		seen++
		return true
	})
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if seen != total {
		t.Fatalf("scan visited %d records, want %d", seen, total)
	}

	// Every RID must still resolve directly, across all pages.
	for i, rid := range rids {
		got, err := env.heap.GetTuple(rid)
		if err != nil {
			t.Fatalf("GetTuple(%s): %v", rid, err)
		}
		if !bytes.Equal(got, records[i]) {
			t.Fatalf("GetTuple(%s) content mismatch", rid)
		}
	}
}

func TestDeleteAndUpdate(t *testing.T) {
	env := newHeapEnv(t, 8)
	rids := make([]common.RID, 0, 5)
	for i := 0; i < 5; i++ {
		rid, err := env.heap.InsertTuple([]byte(fmt.Sprintf("value-%d", i)))
		if err != nil {
			t.Fatalf("InsertTuple: %v", err)
		}
		rids = append(rids, rid)
	}

	if err := env.heap.DeleteTuple(rids[2]); err != nil {
		t.Fatalf("DeleteTuple: %v", err)
	}
	if _, err := env.heap.GetTuple(rids[2]); !errors.Is(err, ErrTupleNotFound) {
		t.Fatalf("GetTuple after delete: err = %v, want ErrTupleNotFound", err)
	}
	if err := env.heap.DeleteTuple(rids[2]); !errors.Is(err, ErrTupleNotFound) {
		t.Fatalf("second DeleteTuple: err = %v, want ErrTupleNotFound", err)
	}

	// Shrinking update stays in place and keeps the RID.
	sameRID, err := env.heap.UpdateTuple(rids[1], []byte("v1"))
	if err != nil {
		t.Fatalf("UpdateTuple(shrink): %v", err)
	}
	if sameRID != rids[1] {
		t.Fatalf("in-place update changed RID from %s to %s", rids[1], sameRID)
	}
	if got, _ := env.heap.GetTuple(rids[1]); string(got) != "v1" {
		t.Fatalf("GetTuple after shrink update = %q, want v1", got)
	}

	// Growing update moves the record and returns a new RID.
	grown := bytes.Repeat([]byte("G"), 900)
	movedRID, err := env.heap.UpdateTuple(rids[1], grown)
	if err != nil {
		t.Fatalf("UpdateTuple(grow): %v", err)
	}
	if movedRID == rids[1] {
		t.Fatalf("growing update should move the record to a new slot, kept %s", movedRID)
	}
	if _, err := env.heap.GetTuple(rids[1]); !errors.Is(err, ErrTupleNotFound) {
		t.Fatalf("old RID after move: err = %v, want ErrTupleNotFound", err)
	}
	if got, err := env.heap.GetTuple(movedRID); err != nil || !bytes.Equal(got, grown) {
		t.Fatalf("GetTuple(new RID) = %d bytes, err=%v; want the grown record", len(got), err)
	}

	// Live records: 0, 1 (moved), 3, 4 = 4 records.
	seen := 0
	if err := env.heap.Scan(func(common.RID, []byte) bool { seen++; return true }); err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if seen != 4 {
		t.Fatalf("scan visited %d records, want 4", seen)
	}

	if _, err := env.heap.UpdateTuple(rids[2], []byte("ghost")); !errors.Is(err, ErrTupleNotFound) {
		t.Fatalf("UpdateTuple on deleted RID: err = %v, want ErrTupleNotFound", err)
	}
}

func TestHeapSurvivesReopen(t *testing.T) {
	env := newHeapEnv(t, 4)

	const total = 12
	want := make(map[common.RID][]byte, total)
	for i := 0; i < total; i++ {
		rec := encodeInt(i)
		rid, err := env.heap.InsertTuple(rec)
		if err != nil {
			t.Fatalf("InsertTuple(%d): %v", i, err)
		}
		want[rid] = rec
	}
	// Delete two records so tombstones are exercised across a restart.
	var deleted []common.RID
	for rid := range want {
		deleted = append(deleted, rid)
		if len(deleted) == 2 {
			break
		}
	}
	for _, rid := range deleted {
		if err := env.heap.DeleteTuple(rid); err != nil {
			t.Fatalf("DeleteTuple(%s): %v", rid, err)
		}
		delete(want, rid)
	}

	if err := env.bpm.FlushAllPages(); err != nil {
		t.Fatalf("FlushAllPages: %v", err)
	}
	firstPageID := env.heap.FirstPageID()
	if err := env.dm.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Reopen from disk with a fresh disk manager and buffer pool.
	dm2, err := storage.OpenDiskManager(env.path)
	if err != nil {
		t.Fatalf("reopen OpenDiskManager: %v", err)
	}
	defer dm2.Close()
	bpm2 := buffer.NewBufferPoolManager(4, dm2)
	heap2 := OpenHeap(bpm2, firstPageID)

	got := map[common.RID][]byte{}
	if err := heap2.Scan(func(rid common.RID, record []byte) bool {
		got[rid] = append([]byte(nil), record...)
		return true
	}); err != nil {
		t.Fatalf("Scan after reopen: %v", err)
	}
	if len(got) != len(want) {
		t.Fatalf("after reopen %d records, want %d", len(got), len(want))
	}
	for rid, wantRec := range want {
		if !bytes.Equal(got[rid], wantRec) {
			t.Fatalf("record %s differs after reopen", rid)
		}
	}
	for _, rid := range deleted {
		if _, err := heap2.GetTuple(rid); !errors.Is(err, ErrTupleNotFound) {
			t.Fatalf("deleted record %s exists after reopen: err=%v", rid, err)
		}
	}

	// The reopened heap is still usable for inserts.
	if _, err := heap2.InsertTuple([]byte("after-reopen")); err != nil {
		t.Fatalf("InsertTuple after reopen: %v", err)
	}
}

func TestInsertRejectsOversizedRecordWithoutAllocating(t *testing.T) {
	env := newHeapEnv(t, 4)
	before := env.dm.NumPages()

	_, err := env.heap.InsertTuple(bytes.Repeat([]byte("x"), storage.MaxRecordSize+1))
	if !errors.Is(err, ErrRecordTooLarge) {
		t.Fatalf("InsertTuple(oversized): err = %v, want ErrRecordTooLarge", err)
	}
	if env.dm.NumPages() != before {
		t.Fatalf("disk grew from %d to %d pages on a rejected insert", before, env.dm.NumPages())
	}
}

// A one-frame buffer pool would deadlock if the heap pinned two pages at
// once; this test proves the pin discipline holds across page growth.
func TestHeapWorksWithOneFramePool(t *testing.T) {
	env := newHeapEnv(t, 1)

	const total = 10
	for i := 0; i < total; i++ {
		if _, err := env.heap.InsertTuple(encodeInt(i)); err != nil {
			t.Fatalf("InsertTuple(%d): %v", i, err)
		}
	}
	seen := 0
	if err := env.heap.Scan(func(common.RID, []byte) bool { seen++; return true }); err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if seen != total {
		t.Fatalf("scan visited %d records, want %d", seen, total)
	}
	stats := env.bpm.Stats()
	if stats.Evictions == 0 || stats.WriteBacks == 0 {
		t.Fatalf("expected eviction and write-back with a one-frame pool, got %+v", stats)
	}
}

func TestScanStopsEarly(t *testing.T) {
	env := newHeapEnv(t, 4)
	for i := 0; i < 10; i++ {
		if _, err := env.heap.InsertTuple([]byte(fmt.Sprintf("row-%d", i))); err != nil {
			t.Fatalf("InsertTuple: %v", err)
		}
	}
	seen := 0
	if err := env.heap.Scan(func(common.RID, []byte) bool {
		seen++
		return seen < 3
	}); err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if seen != 3 {
		t.Fatalf("early stop visited %d records, want 3", seen)
	}
}

// End-to-end check across the row layer and the page layer: a typed tuple is
// encoded, stored as page bytes, and decoded back after a scan.
func TestHeapStoresEncodedTuples(t *testing.T) {
	env := newHeapEnv(t, 4)
	schema := types.NewSchema(
		types.Column{Name: "id", Type: types.TypeInt},
		types.Column{Name: "name", Type: types.TypeVarchar},
		types.Column{Name: "active", Type: types.TypeBool},
	)
	rows := []types.Tuple{
		types.NewTuple(types.IntValue(1), types.VarcharValue("alice"), types.BoolValue(true)),
		types.NewTuple(types.IntValue(2), types.VarcharValue("bob"), types.BoolValue(false)),
		types.NewTuple(types.IntValue(3), types.VarcharValue("carol"), types.BoolValue(true)),
	}
	for i, row := range rows {
		raw, err := row.Encode(schema)
		if err != nil {
			t.Fatalf("Encode row %d: %v", i, err)
		}
		if _, err := env.heap.InsertTuple(raw); err != nil {
			t.Fatalf("InsertTuple row %d: %v", i, err)
		}
	}

	var decoded []types.Tuple
	if err := env.heap.Scan(func(_ common.RID, record []byte) bool {
		row, err := types.DecodeTuple(schema, record)
		if err != nil {
			t.Fatalf("DecodeTuple: %v", err)
		}
		decoded = append(decoded, row)
		return true
	}); err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if len(decoded) != len(rows) {
		t.Fatalf("decoded %d rows, want %d", len(decoded), len(rows))
	}
	for i := range rows {
		for c := 0; c < rows[i].Len(); c++ {
			want, _ := rows[i].ValueAt(c)
			got, _ := decoded[i].ValueAt(c)
			if !got.Equal(want) {
				t.Fatalf("row %d column %d = %s, want %s", i, c, got, want)
			}
		}
	}
}

// Appending without deletes must not walk the page chain: every insert
// examines only the tail page (and, when the tail is full, the newly linked
// page) instead of scanning from the first page.
func TestAppendInsertDoesNotWalkChain(t *testing.T) {
	env := newHeapEnv(t, 8)
	const rows = 200
	record := make([]byte, 1000)
	for i := 0; i < rows; i++ {
		record[0] = byte(i)
		if _, err := env.heap.InsertTuple(record); err != nil {
			t.Fatalf("InsertTuple(%d): %v", i, err)
		}
	}
	// 200 rows of 1000 bytes need about 50 pages; a chain walk per insert
	// would examine roughly 200*25 = 5000 pages.
	if got := env.heap.InsertPageVisits(); got > 2*rows {
		t.Fatalf("inserts examined %d pages for %d rows, want <= %d", got, rows, 2*rows)
	}
	seen := 0
	if err := env.heap.Scan(func(common.RID, []byte) bool { seen++; return true }); err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if seen != rows {
		t.Fatalf("scan saw %d rows, want %d", seen, rows)
	}
}

// Deleting a tuple records its page as a free-page hint, so the next insert
// reuses the hole on the first page instead of growing the heap.
func TestInsertReusesHoleLeftByDelete(t *testing.T) {
	env := newHeapEnv(t, 4)
	record := make([]byte, 1000)
	// Four records fill the first page; the next four fill the second page.
	rids := make([]common.RID, 8)
	for i := range rids {
		rid, err := env.heap.InsertTuple(record)
		if err != nil {
			t.Fatalf("InsertTuple(%d): %v", i, err)
		}
		rids[i] = rid
	}
	firstPage := env.heap.FirstPageID()
	if rids[0].PageID != firstPage {
		t.Fatalf("row 0 on page %d, want first page %d", rids[0].PageID, firstPage)
	}
	if err := env.heap.DeleteTuple(rids[0]); err != nil {
		t.Fatalf("DeleteTuple: %v", err)
	}

	before := env.heap.InsertPageVisits()
	reused, err := env.heap.InsertTuple([]byte("reused-hole"))
	if err != nil {
		t.Fatalf("InsertTuple after delete: %v", err)
	}
	if reused.PageID != firstPage {
		t.Fatalf("new row landed on page %d, want the hole on page %d", reused.PageID, firstPage)
	}
	if got := env.heap.InsertPageVisits() - before; got != 1 {
		t.Fatalf("insert after delete examined %d pages, want 1", got)
	}
	got, err := env.heap.GetTuple(reused)
	if err != nil || string(got) != "reused-hole" {
		t.Fatalf("GetTuple(reused) = %q, %v", got, err)
	}
}

// After a restart the in-memory hints are gone. OpenHeap rebuilds them once
// from the page chain: it rediscovers the tail and pages with holes, so the
// first insert still reuses a deleted slot on an earlier page.
func TestOpenHeapRebuildsHintsAfterReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "reopen.db")
	dm, err := storage.OpenDiskManager(path)
	if err != nil {
		t.Fatalf("OpenDiskManager: %v", err)
	}
	bpm := buffer.NewBufferPoolManager(8, dm)
	heap, err := CreateHeap(bpm)
	if err != nil {
		t.Fatalf("CreateHeap: %v", err)
	}
	firstPage := heap.FirstPageID()
	record := make([]byte, 1000)
	rids := make([]common.RID, 12)
	for i := range rids {
		rid, err := heap.InsertTuple(record)
		if err != nil {
			t.Fatalf("InsertTuple(%d): %v", i, err)
		}
		rids[i] = rid
	}
	// Delete one row from the first page, leaving a hole there.
	if err := heap.DeleteTuple(rids[0]); err != nil {
		t.Fatalf("DeleteTuple: %v", err)
	}
	if err := bpm.FlushAllPages(); err != nil {
		t.Fatalf("FlushAllPages: %v", err)
	}
	if err := dm.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	dm2, err := storage.OpenDiskManager(path)
	if err != nil {
		t.Fatalf("reopen DiskManager: %v", err)
	}
	defer dm2.Close()
	bpm2 := buffer.NewBufferPoolManager(8, dm2)
	reopened := OpenHeap(bpm2, firstPage)

	reused, err := reopened.InsertTuple([]byte("after-reopen"))
	if err != nil {
		t.Fatalf("InsertTuple after reopen: %v", err)
	}
	if reused.PageID != firstPage {
		t.Fatalf("row after reopen landed on page %d, want hole on page %d", reused.PageID, firstPage)
	}
	if _, err := reopened.InsertTuple([]byte("second")); err != nil {
		t.Fatalf("second InsertTuple: %v", err)
	}

	seen := 0
	if err := reopened.Scan(func(common.RID, []byte) bool { seen++; return true }); err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if seen != 13 {
		t.Fatalf("scan saw %d rows, want 13 (12 - 1 deleted + 2 inserted)", seen)
	}
}
