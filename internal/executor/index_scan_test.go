package executor

import (
	"errors"
	"testing"

	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/common"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/table"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/types"
)

// fakeIndexSource is a hand-written IndexSource for testing the scan
// contract without a disk table.
type fakeIndexSource struct {
	schema  *types.Schema
	entries map[string][]common.RID
	rows    map[common.RID]int64
	scanned int
	fetched int
}

func (f *fakeIndexSource) Schema() *types.Schema { return f.schema }

func (f *fakeIndexSource) IndexOn(column string) (string, bool) {
	if _, ok := f.entries[column]; ok {
		return column, true
	}
	return "", false
}

func (f *fakeIndexSource) ScanIndex(indexName string, lo, hi int64, fn func(common.RID) bool) error {
	f.scanned++
	for _, rid := range f.entries[indexName] {
		if !fn(rid) {
			break
		}
	}
	return nil
}

func (f *fakeIndexSource) GetTuple(rid common.RID) (types.Tuple, error) {
	f.fetched++
	id, ok := f.rows[rid]
	if !ok {
		return types.Tuple{}, table.ErrTupleNotFound
	}
	return types.NewTuple(types.IntValue(id)), nil
}

func newFakeIndexSource() *fakeIndexSource {
	return &fakeIndexSource{
		schema: types.NewSchema(types.Column{Name: "id", Type: types.TypeInt}),
		entries: map[string][]common.RID{
			"idx_id": {{PageID: 1, SlotNum: 0}, {PageID: 1, SlotNum: 1}, {PageID: 1, SlotNum: 2}},
			"idx_5":  {{PageID: 2, SlotNum: 0}, {PageID: 2, SlotNum: 1}, {PageID: 2, SlotNum: 2}, {PageID: 2, SlotNum: 3}, {PageID: 2, SlotNum: 4}},
		},
		rows: map[common.RID]int64{
			{PageID: 1, SlotNum: 0}: 10,
			{PageID: 1, SlotNum: 2}: 30,
			{PageID: 2, SlotNum: 0}: 50,
			{PageID: 2, SlotNum: 1}: 51,
			{PageID: 2, SlotNum: 2}: 52,
			{PageID: 2, SlotNum: 3}: 53,
			{PageID: 2, SlotNum: 4}: 54,
		},
	}
}

func TestIndexScanSkipsStaleRIDAndReturnsRID(t *testing.T) {
	src := newFakeIndexSource()
	scan := NewIndexScan(src, "idx_id", 0, 100)
	if err := scan.Init(); err != nil {
		t.Fatalf("Init: %v", err)
	}
	var got []int64
	var rids []common.RID
	for {
		tuple, rid, err := scan.Next()
		if errors.Is(err, ErrIteratorDone) {
			break
		}
		if err != nil {
			t.Fatalf("Next: %v", err)
		}
		v, _ := tuple.ValueAt(0)
		n, _ := v.AsInt()
		got = append(got, n)
		rids = append(rids, rid)
	}
	// Slot 1 has no row: the stale index entry is skipped, not returned.
	if len(got) != 2 || got[0] != 10 || got[1] != 30 {
		t.Fatalf("ids = %v, want [10 30]", got)
	}
	if rids[0] != (common.RID{PageID: 1, SlotNum: 0}) || rids[1] != (common.RID{PageID: 1, SlotNum: 2}) {
		t.Fatalf("rids = %v, want the index RIDs in order", rids)
	}
	if src.scanned != 1 || src.fetched != 3 {
		t.Fatalf("scanned=%d fetched=%d, want 1 and 3", src.scanned, src.fetched)
	}
	// Init restarts the same scan from the first key.
	if err := scan.Init(); err != nil {
		t.Fatalf("second Init: %v", err)
	}
	if _, _, err := scan.Next(); err != nil {
		t.Fatalf("Next after re-Init: %v", err)
	}
	if src.scanned != 2 {
		t.Fatalf("scanned after re-Init = %d, want 2", src.scanned)
	}
}

func TestIndexScanEmptyRangeDoesNotTouchTheIndex(t *testing.T) {
	src := newFakeIndexSource()
	scan := NewIndexScan(src, "idx_id", 10, 9) // lower > upper
	if err := scan.Init(); err != nil {
		t.Fatalf("Init: %v", err)
	}
	if _, _, err := scan.Next(); !errors.Is(err, ErrIteratorDone) {
		t.Fatalf("Next err = %v, want ErrIteratorDone", err)
	}
	if src.scanned != 0 || src.fetched != 0 {
		t.Fatalf("scanned=%d fetched=%d, want 0 and 0 for an empty range", src.scanned, src.fetched)
	}
}

func TestIndexScanFetchesRowsLazilyUnderLimit(t *testing.T) {
	src := newFakeIndexSource()
	scan := NewIndexScan(src, "idx_5", 50, 54)
	limit := NewLimit(scan, 2)
	if err := limit.Init(); err != nil {
		t.Fatalf("Init: %v", err)
	}
	for i := 0; i < 2; i++ {
		tuple, _, err := limit.Next()
		if err != nil {
			t.Fatalf("Next(%d): %v", i, err)
		}
		v, _ := tuple.ValueAt(0)
		if n, _ := v.AsInt(); n != int64(50+i) {
			t.Fatalf("row %d = %d, want %d", i, n, 50+i)
		}
	}
	// The index range yielded 5 RIDs, but only 2 rows were fetched from the
	// heap because the limit stopped pulling.
	if src.fetched != 2 {
		t.Fatalf("fetched = %d rows, want 2", src.fetched)
	}
	if _, _, err := limit.Next(); !errors.Is(err, ErrIteratorDone) {
		t.Fatalf("Next past limit err = %v, want ErrIteratorDone", err)
	}
	if src.fetched != 2 {
		t.Fatalf("fetched after the limit = %d, want still 2", src.fetched)
	}
}
