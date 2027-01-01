package optimizer

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/buffer"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/catalog"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/executor"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/index"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/storage"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/types"
)

// fetchCount counts page accesses served by the buffer pool so far. A hit
// and a miss both pin one page, so each is one page access.
func fetchCount(bpm *buffer.BufferPoolManager) int {
	s := bpm.Stats()
	return s.Hits + s.Misses
}

// runOptPlan drains exec and returns how many rows it produced.
func runOptPlan(t *testing.T, exec executor.Executor) int {
	t.Helper()
	if err := exec.Init(); err != nil {
		t.Fatalf("Init: %v", err)
	}
	n := 0
	for {
		_, _, err := exec.Next()
		if errors.Is(err, executor.ErrIteratorDone) {
			return n
		}
		if err != nil {
			t.Fatalf("Next: %v", err)
		}
		n++
	}
}

// TestMeasureOptimizedPointAndRangeCost compares real page accesses of the
// hand-built SeqScan plans with the plans produced by the optimizer over the
// same 5,000-row table.
func TestMeasureOptimizedPointAndRangeCost(t *testing.T) {
	dm, err := storage.OpenDiskManager(filepath.Join(t.TempDir(), "cost.db"))
	if err != nil {
		t.Fatalf("OpenDiskManager: %v", err)
	}
	defer dm.Close()
	bpm := buffer.NewBufferPoolManager(32, dm)
	cat, err := catalog.Open(bpm)
	if err != nil {
		t.Fatalf("catalog.Open: %v", err)
	}
	schema := types.NewSchema(
		types.Column{Name: "id", Type: types.TypeInt},
		types.Column{Name: "payload", Type: types.TypeVarchar},
	)
	tbl, err := cat.CreateTable("items", schema)
	if err != nil {
		t.Fatalf("CreateTable: %v", err)
	}
	payload := types.VarcharValue(strings.Repeat("p", 100))
	const rows = 5000
	for i := 0; i < rows; i++ {
		if _, err := tbl.InsertTuple(types.NewTuple(types.IntValue(int64(i)), payload)); err != nil {
			t.Fatalf("InsertTuple(%d): %v", i, err)
		}
	}
	tree, err := index.CreateBPlusTree(bpm)
	if err != nil {
		t.Fatalf("CreateBPlusTree: %v", err)
	}
	if err := cat.CreateIndex("items", "idx_id", "id", tree.MetaPageID()); err != nil {
		t.Fatalf("CreateIndex: %v", err)
	}
	// CreateIndex opened and wrote the tree through its own handle; this
	// handle only knows the root page from creation time, so reopen it to
	// read the current height. (A tree handle caches its root page id.)
	freshTree, err := index.OpenBPlusTree(bpm, tree.MetaPageID())
	if err != nil {
		t.Fatalf("reopen tree: %v", err)
	}
	height, err := freshTree.Height()
	if err != nil {
		t.Fatalf("Height: %v", err)
	}

	pointPred := compare(executor.OpEqual, colRef(0), intConst(2500))
	narrowPred := and(
		compare(executor.OpGreaterEqual, colRef(0), intConst(2500)),
		compare(executor.OpLess, colRef(0), intConst(2510)),
	)
	widePred := and(
		compare(executor.OpGreaterEqual, colRef(0), intConst(4000)),
		compare(executor.OpLess, colRef(0), intConst(4100)),
	)

	measure := func(plan executor.Executor) (int, int) {
		before := fetchCount(bpm)
		n := runOptPlan(t, plan)
		return n, fetchCount(bpm) - before
	}
	optimized := func(pred executor.Expression) executor.Executor {
		res := OptimizeWithSteps(executor.NewFilter(executor.NewSeqScan(tbl), pred))
		if len(res.Steps) != 1 || res.Steps[0].Rule != RuleIndexSelection {
			t.Fatalf("steps = %+v, want one %s step", res.Steps, RuleIndexSelection)
		}
		return res.Plan
	}

	seqPointRows, seqPointPages := measure(executor.NewFilter(executor.NewSeqScan(tbl), pointPred))
	idxPointRows, idxPointPages := measure(optimized(pointPred))
	seqNarrowRows, seqNarrowPages := measure(executor.NewFilter(executor.NewSeqScan(tbl), narrowPred))
	idxNarrowRows, idxNarrowPages := measure(optimized(narrowPred))
	seqWideRows, seqWidePages := measure(executor.NewFilter(executor.NewSeqScan(tbl), widePred))
	idxWideRows, idxWidePages := measure(optimized(widePred))

	if seqPointRows != 1 || idxPointRows != 1 {
		t.Fatalf("point rows: seq=%d opt=%d, want 1", seqPointRows, idxPointRows)
	}
	if seqNarrowRows != 10 || idxNarrowRows != 10 {
		t.Fatalf("narrow rows: seq=%d opt=%d, want 10", seqNarrowRows, idxNarrowRows)
	}
	if seqWideRows != 100 || idxWideRows != 100 {
		t.Fatalf("wide rows: seq=%d opt=%d, want 100", seqWideRows, idxWideRows)
	}
	t.Logf("MEASURED_COST rows=%d height=%d seq_point_pages=%d idx_point_pages=%d seq_range10_pages=%d idx_range10_pages=%d seq_range100_pages=%d idx_range100_pages=%d",
		rows, height, seqPointPages, idxPointPages, seqNarrowPages, idxNarrowPages, seqWidePages, idxWidePages)
	if idxPointPages*10 >= seqPointPages {
		t.Fatalf("index point scan accessed %d pages vs seq %d; expected >10x fewer", idxPointPages, seqPointPages)
	}
	if idxNarrowPages*5 >= seqNarrowPages {
		t.Fatalf("index range-10 scan accessed %d pages vs seq %d; expected >5x fewer", idxNarrowPages, seqNarrowPages)
	}
	// A range covering a large contiguous slice is where per-row RID fetch
	// loses ground: it is still cheaper here, but only by ~1.5x, not 10x.
	if idxWidePages >= seqWidePages {
		t.Fatalf("index range-100 scan accessed %d pages vs seq %d; expected fewer", idxWidePages, seqWidePages)
	}
}
