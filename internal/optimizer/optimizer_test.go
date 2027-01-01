package optimizer

import (
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"testing"

	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/buffer"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/catalog"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/common"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/executor"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/index"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/storage"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/types"
)

var optSchema = types.NewSchema(
	types.Column{Name: "id", Type: types.TypeInt},
	types.Column{Name: "name", Type: types.TypeVarchar},
	types.Column{Name: "active", Type: types.TypeBool},
)

type optEnv struct {
	dm    *storage.DiskManager
	bpm   *buffer.BufferPoolManager
	cat   *catalog.Catalog
	table *catalog.Table
}

// newIndexedEnv creates table t with rows 1..rows and a unique index idx_id
// on the id column.
func newIndexedEnv(t *testing.T, rows int) *optEnv {
	t.Helper()
	dm, err := storage.OpenDiskManager(filepath.Join(t.TempDir(), "opt.db"))
	if err != nil {
		t.Fatalf("OpenDiskManager: %v", err)
	}
	t.Cleanup(func() { _ = dm.Close() })
	bpm := buffer.NewBufferPoolManager(32, dm)
	cat, err := catalog.Open(bpm)
	if err != nil {
		t.Fatalf("catalog.Open: %v", err)
	}
	table, err := cat.CreateTable("t", optSchema)
	if err != nil {
		t.Fatalf("CreateTable: %v", err)
	}
	for i := 1; i <= rows; i++ {
		row := types.NewTuple(
			types.IntValue(int64(i)),
			types.VarcharValue(fmt.Sprintf("row-%03d", i)),
			types.BoolValue(i%2 == 0),
		)
		if _, err := table.InsertTuple(row); err != nil {
			t.Fatalf("InsertTuple(%d): %v", i, err)
		}
	}
	tree, err := index.CreateBPlusTree(bpm)
	if err != nil {
		t.Fatalf("CreateBPlusTree: %v", err)
	}
	if err := cat.CreateIndex("t", "idx_id", "id", tree.MetaPageID()); err != nil {
		t.Fatalf("CreateIndex: %v", err)
	}
	return &optEnv{dm: dm, bpm: bpm, cat: cat, table: table}
}

func colRef(i int) executor.ColumnRef {
	return executor.ColumnRef{Index: i}
}

func intConst(v int64) executor.Constant {
	return executor.Constant{Value: types.IntValue(v)}
}

func compare(op executor.CompareOp, left, right executor.Expression) executor.Comparison {
	return executor.Comparison{Op: op, Left: left, Right: right}
}

func predID(op executor.CompareOp, v int64) executor.Comparison {
	return compare(op, colRef(0), intConst(v))
}

func and(l, r executor.Expression) executor.And {
	return executor.And{Left: l, Right: r}
}

func seqFilter(table *catalog.Table, pred executor.Expression) *executor.FilterExec {
	return executor.NewFilter(executor.NewSeqScan(table), pred)
}

// collectIDs drains exec and returns the INT column 0 of every output row.
func collectIDs(t *testing.T, exec executor.Executor) []int64 {
	t.Helper()
	if err := exec.Init(); err != nil {
		t.Fatalf("Init: %v", err)
	}
	var out []int64
	for {
		tuple, _, err := exec.Next()
		if errors.Is(err, executor.ErrIteratorDone) {
			return out
		}
		if err != nil {
			t.Fatalf("Next: %v", err)
		}
		v, err := tuple.ValueAt(0)
		if err != nil {
			t.Fatalf("ValueAt(0): %v", err)
		}
		n, err := v.AsInt()
		if err != nil {
			t.Fatalf("AsInt: %v", err)
		}
		out = append(out, n)
	}
}

// collectRows drains exec and renders every output tuple as printable text.
func collectRows(t *testing.T, exec executor.Executor) []string {
	t.Helper()
	if err := exec.Init(); err != nil {
		t.Fatalf("Init: %v", err)
	}
	var out []string
	for {
		tuple, _, err := exec.Next()
		if errors.Is(err, executor.ErrIteratorDone) {
			return out
		}
		if err != nil {
			t.Fatalf("Next: %v", err)
		}
		parts := make([]string, 0, tuple.Len())
		for i := 0; i < tuple.Len(); i++ {
			v, _ := tuple.ValueAt(i)
			parts = append(parts, v.String())
		}
		out = append(out, strings.Join(parts, "|"))
	}
}

func sameIDs(a, b []int64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func indexScanOf(t *testing.T, plan executor.Executor) *executor.IndexScanExec {
	t.Helper()
	f, ok := plan.(*executor.FilterExec)
	if !ok {
		t.Fatalf("plan root = %T, want *executor.FilterExec", plan)
	}
	scan, ok := f.Child().(*executor.IndexScanExec)
	if !ok {
		t.Fatalf("filter child = %T, want *executor.IndexScanExec", f.Child())
	}
	return scan
}

func TestOptimizerSelectsIndexForEquality(t *testing.T) {
	env := newIndexedEnv(t, 100)
	plan := seqFilter(env.table, predID(executor.OpEqual, 42))

	res := OptimizeWithSteps(plan)
	if len(res.Steps) != 1 || res.Steps[0].Rule != RuleIndexSelection {
		t.Fatalf("steps = %+v, want one %s step", res.Steps, RuleIndexSelection)
	}
	if !strings.Contains(res.Steps[0].Detail, "idx_id") || !strings.Contains(res.Steps[0].Detail, "[42, 42]") {
		t.Fatalf("detail = %q, want index name and range [42, 42]", res.Steps[0].Detail)
	}
	scan := indexScanOf(t, res.Plan)
	if scan.IndexName() != "idx_id" || scan.Lower() != 42 || scan.Upper() != 42 {
		t.Fatalf("index scan = (%s, [%d, %d]), want (idx_id, [42, 42])", scan.IndexName(), scan.Lower(), scan.Upper())
	}
	if got := collectIDs(t, res.Plan); !sameIDs(got, []int64{42}) {
		t.Fatalf("optimized ids = %v, want [42]", got)
	}
	// The input plan must not be mutated by the rewrite.
	if _, ok := plan.Child().(*executor.SeqScanExec); !ok {
		t.Fatalf("original plan child changed to %T", plan.Child())
	}
}

func TestOptimizerIndexRangeRules(t *testing.T) {
	const rows = 100
	env := newIndexedEnv(t, rows)
	cases := []struct {
		name    string
		pred    executor.Expression
		wantIdx bool
		lo, hi  int64
	}{
		{"lt", predID(executor.OpLess, 5), true, math.MinInt64, 4},
		{"le", predID(executor.OpLessEqual, 5), true, math.MinInt64, 5},
		{"gt", predID(executor.OpGreater, 95), true, 96, math.MaxInt64},
		{"ge", predID(executor.OpGreaterEqual, 95), true, 95, math.MaxInt64},
		{"between", and(predID(executor.OpGreaterEqual, 3), predID(executor.OpLessEqual, 7)), true, 3, 7},
		{"open-between", and(predID(executor.OpGreater, 3), predID(executor.OpLess, 7)), true, 4, 6},
		{"reversed-le", compare(executor.OpLessEqual, intConst(5), colRef(0)), true, 5, math.MaxInt64},
		{"reversed-gt", compare(executor.OpGreater, intConst(10), colRef(0)), true, math.MinInt64, 9},
		{"eq-and-range", and(predID(executor.OpEqual, 5), predID(executor.OpGreaterEqual, 3)), true, 5, 5},
		{"contradiction", and(predID(executor.OpGreater, 10), predID(executor.OpLess, 5)), true, 1, 0},
		{"not-sargable-ne", predID(executor.OpNotEqual, 5), false, 0, 0},
		{"not-indexed-column", compare(executor.OpEqual, colRef(1), executor.Constant{Value: types.VarcharValue("row-005")}), false, 0, 0},
		{"negated", executor.Not{Inner: predID(executor.OpEqual, 5)}, false, 0, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			seqIDs := collectIDs(t, seqFilter(env.table, tc.pred))
			plan := seqFilter(env.table, tc.pred)
			res := OptimizeWithSteps(plan)
			if tc.wantIdx {
				if len(res.Steps) != 1 || res.Steps[0].Rule != RuleIndexSelection {
					t.Fatalf("steps = %+v, want one %s step", res.Steps, RuleIndexSelection)
				}
				scan := indexScanOf(t, res.Plan)
				if scan.IndexName() != "idx_id" || scan.Lower() != tc.lo || scan.Upper() != tc.hi {
					t.Fatalf("index scan = (%s, [%d, %d]), want (idx_id, [%d, %d])",
						scan.IndexName(), scan.Lower(), scan.Upper(), tc.lo, tc.hi)
				}
			} else {
				if len(res.Steps) != 0 {
					t.Fatalf("steps = %+v, want none for non-sargable predicate", res.Steps)
				}
				f, ok := res.Plan.(*executor.FilterExec)
				if !ok {
					t.Fatalf("plan root = %T, want *executor.FilterExec", res.Plan)
				}
				if _, ok := f.Child().(*executor.SeqScanExec); !ok {
					t.Fatalf("filter child = %T, want *executor.SeqScanExec", f.Child())
				}
			}
			gotIDs := collectIDs(t, res.Plan)
			if !sameIDs(gotIDs, seqIDs) {
				t.Fatalf("optimized ids = %v, seq ids = %v", gotIDs, seqIDs)
			}
			if tc.name == "contradiction" && len(gotIDs) != 0 {
				t.Fatalf("contradictory bounds returned %v, want no rows", gotIDs)
			}
			if tc.name == "between" && !sameIDs(gotIDs, []int64{3, 4, 5, 6, 7}) {
				t.Fatalf("between ids = %v, want 3..7", gotIDs)
			}
		})
	}
}

func TestOptimizerIgnoresNonIntConstant(t *testing.T) {
	env := newIndexedEnv(t, 5)
	plan := seqFilter(env.table, compare(executor.OpEqual, colRef(0), executor.Constant{Value: types.VarcharValue("5")}))
	res := OptimizeWithSteps(plan)
	if len(res.Steps) != 0 {
		t.Fatalf("steps = %+v, want none: a VARCHAR constant is not a key bound", res.Steps)
	}
	err := func() error {
		if err := res.Plan.Init(); err != nil {
			return err
		}
		_, _, err := res.Plan.Next()
		return err
	}()
	if err == nil || !strings.Contains(err.Error(), "cannot compare") {
		t.Fatalf("err = %v, want loud INT vs VARCHAR mismatch at runtime", err)
	}
}

func TestOptimizerPushesFilterThroughProject(t *testing.T) {
	env := newIndexedEnv(t, 100)
	proj, err := executor.NewProject(executor.NewSeqScan(env.table),
		types.Column{Name: "name", Type: types.TypeVarchar},
		types.Column{Name: "id", Type: types.TypeInt},
	)
	if err != nil {
		t.Fatalf("NewProject: %v", err)
	}
	// The predicate is written against the projection output: output column
	// 1 is id. Without pushdown it is evaluated only after projecting.
	plan := executor.NewFilter(proj, compare(executor.OpEqual, colRef(1), intConst(7)))
	wantRows := collectRows(t, plan)

	res := OptimizeWithSteps(plan)
	if len(res.Steps) != 2 ||
		res.Steps[0].Rule != RulePushdown ||
		res.Steps[1].Rule != RuleIndexSelection {
		t.Fatalf("steps = %+v, want [%s, %s]", res.Steps, RulePushdown, RuleIndexSelection)
	}
	root, ok := res.Plan.(*executor.ProjectExec)
	if !ok {
		t.Fatalf("plan root = %T, want *executor.ProjectExec", res.Plan)
	}
	filter, ok := root.Child().(*executor.FilterExec)
	if !ok {
		t.Fatalf("project child = %T, want *executor.FilterExec", root.Child())
	}
	scan, ok := filter.Child().(*executor.IndexScanExec)
	if !ok {
		t.Fatalf("filter child = %T, want *executor.IndexScanExec", filter.Child())
	}
	if scan.Lower() != 7 || scan.Upper() != 7 {
		t.Fatalf("index scan range = [%d, %d], want [7, 7]", scan.Lower(), scan.Upper())
	}
	gotRows := collectRows(t, res.Plan)
	if len(gotRows) != 1 || gotRows[0] != wantRows[0] {
		t.Fatalf("optimized rows = %v, want %v", gotRows, wantRows)
	}
	if gotRows[0] != "\"row-007\"|7" {
		t.Fatalf("row = %q, want \"row-007\"|7", gotRows[0])
	}

	// Optimizing an already optimized plan is a no-op.
	again := OptimizeWithSteps(res.Plan)
	if len(again.Steps) != 0 {
		t.Fatalf("second pass steps = %+v, want none", again.Steps)
	}
	if got := collectRows(t, again.Plan); len(got) != 1 || got[0] != gotRows[0] {
		t.Fatalf("second pass rows = %v, want %v", got, gotRows)
	}
}

// opaqueExpr is a custom expression the optimizer does not know how to
// rewrite; it must block predicate pushdown rather than be guessed at.
type opaqueExpr struct{}

func (opaqueExpr) Eval(types.Tuple) (types.Value, error) {
	return types.BoolValue(true), nil
}

func TestOptimizerLeavesOpaquePredicateAboveProject(t *testing.T) {
	env := newIndexedEnv(t, 10)
	proj, err := executor.NewProject(executor.NewSeqScan(env.table),
		types.Column{Name: "id", Type: types.TypeInt})
	if err != nil {
		t.Fatalf("NewProject: %v", err)
	}
	plan := executor.NewFilter(proj, opaqueExpr{})
	res := OptimizeWithSteps(plan)
	if len(res.Steps) != 0 {
		t.Fatalf("steps = %+v, want none", res.Steps)
	}
	root, ok := res.Plan.(*executor.FilterExec)
	if !ok {
		t.Fatalf("plan root = %T, want unchanged *executor.FilterExec", res.Plan)
	}
	if _, ok := root.Child().(*executor.ProjectExec); !ok {
		t.Fatalf("filter child = %T, want *executor.ProjectExec", root.Child())
	}
	if got := collectIDs(t, res.Plan); len(got) != 10 {
		t.Fatalf("rows = %d, want 10", len(got))
	}
}

func TestOptimizedLimitStopsIndexScanEarly(t *testing.T) {
	env := newIndexedEnv(t, 100)
	plan := executor.NewLimit(seqFilter(env.table, predID(executor.OpGreaterEqual, 10)), 5)
	res := OptimizeWithSteps(plan)
	if len(res.Steps) != 1 || res.Steps[0].Rule != RuleIndexSelection {
		t.Fatalf("steps = %+v, want one %s step", res.Steps, RuleIndexSelection)
	}
	limit, ok := res.Plan.(*executor.LimitExec)
	if !ok {
		t.Fatalf("plan root = %T, want *executor.LimitExec (limit must stay above the filter)", res.Plan)
	}
	filter, ok := limit.Child().(*executor.FilterExec)
	if !ok {
		t.Fatalf("limit child = %T, want *executor.FilterExec", limit.Child())
	}
	scan, ok := filter.Child().(*executor.IndexScanExec)
	if !ok || scan.Lower() != 10 || scan.Upper() != math.MaxInt64 {
		t.Fatalf("filter child = %T, want index scan [10, +inf]", filter.Child())
	}
	if got := collectIDs(t, res.Plan); !sameIDs(got, []int64{10, 11, 12, 13, 14}) {
		t.Fatalf("ids = %v, want 10..14", got)
	}
}

func countRows(t *testing.T, tbl *catalog.Table) int {
	t.Helper()
	n := 0
	if err := tbl.Scan(func(common.RID, types.Tuple) bool {
		n++
		return true
	}); err != nil {
		t.Fatalf("Scan: %v", err)
	}
	return n
}

func countIndexEntries(t *testing.T, tbl *catalog.Table, lo, hi int64) int {
	t.Helper()
	n := 0
	if err := tbl.ScanIndex("idx_id", lo, hi, func(common.RID) bool {
		n++
		return true
	}); err != nil {
		t.Fatalf("ScanIndex: %v", err)
	}
	return n
}

func TestOptimizedDeleteUsesIndexAndMaintainsIt(t *testing.T) {
	env := newIndexedEnv(t, 100)
	plan := executor.NewDelete(seqFilter(env.table, predID(executor.OpGreaterEqual, 50)), env.table)
	res := OptimizeWithSteps(plan)
	if len(res.Steps) != 1 || res.Steps[0].Rule != RuleIndexSelection {
		t.Fatalf("steps = %+v, want one %s step", res.Steps, RuleIndexSelection)
	}
	del, ok := res.Plan.(*executor.DeleteExec)
	if !ok {
		t.Fatalf("plan root = %T, want *executor.DeleteExec", res.Plan)
	}
	filter, ok := del.Child().(*executor.FilterExec)
	if !ok {
		t.Fatalf("delete child = %T, want *executor.FilterExec", del.Child())
	}
	scan, ok := filter.Child().(*executor.IndexScanExec)
	if !ok || scan.Lower() != 50 || scan.Upper() != math.MaxInt64 {
		t.Fatalf("filter child = %T, want index scan [50, +inf]", filter.Child())
	}
	if got := collectIDs(t, res.Plan); !sameIDs(got, []int64{51}) {
		t.Fatalf("rows_deleted = %v, want [51]", got)
	}
	if got := countRows(t, env.table); got != 49 {
		t.Fatalf("live heap rows = %d, want 49", got)
	}
	if got := countIndexEntries(t, env.table, 1, 100); got != 49 {
		t.Fatalf("index entries in [1,100] = %d, want 49", got)
	}
	if got := countIndexEntries(t, env.table, 50, 100); got != 0 {
		t.Fatalf("index entries in deleted range [50,100] = %d, want 0", got)
	}
	// The deleted key must be free again: the index no longer rejects it.
	_, err := env.table.InsertTuple(types.NewTuple(
		types.IntValue(50),
		types.VarcharValue("new-050"),
		types.BoolValue(true),
	))
	if err != nil {
		t.Fatalf("re-inserting deleted key 50: %v", err)
	}
	if got := countIndexEntries(t, env.table, 50, 50); got != 1 {
		t.Fatalf("index entries for key 50 = %d, want 1", got)
	}
	if got := countRows(t, env.table); got != 50 {
		t.Fatalf("live heap rows after re-insert = %d, want 50", got)
	}
}

func TestOptimizedUpdateUsesIndexAndRefreshesKeys(t *testing.T) {
	env := newIndexedEnv(t, 20)
	setter := func(tuple types.Tuple) (types.Tuple, error) {
		idVal, err := tuple.ValueAt(0)
		if err != nil {
			return types.Tuple{}, err
		}
		id, err := idVal.AsInt()
		if err != nil {
			return types.Tuple{}, err
		}
		if id < 5 {
			id += 100
		}
		name, _ := tuple.ValueAt(1)
		active, _ := tuple.ValueAt(2)
		return types.NewTuple(types.IntValue(id), name, active), nil
	}
	plan := executor.NewUpdate(seqFilter(env.table, predID(executor.OpLess, 5)), env.table, setter)
	res := OptimizeWithSteps(plan)
	if len(res.Steps) != 1 || res.Steps[0].Rule != RuleIndexSelection {
		t.Fatalf("steps = %+v, want one %s step", res.Steps, RuleIndexSelection)
	}
	upd, ok := res.Plan.(*executor.UpdateExec)
	if !ok {
		t.Fatalf("plan root = %T, want *executor.UpdateExec", res.Plan)
	}
	filter, ok := upd.Child().(*executor.FilterExec)
	if !ok {
		t.Fatalf("update child = %T, want *executor.FilterExec", upd.Child())
	}
	scan, ok := filter.Child().(*executor.IndexScanExec)
	if !ok || scan.Lower() != math.MinInt64 || scan.Upper() != 4 {
		t.Fatalf("filter child = %T, want index scan [-inf, 4]", filter.Child())
	}
	if got := collectIDs(t, res.Plan); !sameIDs(got, []int64{4}) {
		t.Fatalf("rows_updated = %v, want [4]", got)
	}
	if got := countRows(t, env.table); got != 20 {
		t.Fatalf("live heap rows = %d, want 20", got)
	}
	if got := countIndexEntries(t, env.table, 101, 104); got != 4 {
		t.Fatalf("index entries in new key range [101,104] = %d, want 4", got)
	}
	if got := countIndexEntries(t, env.table, 1, 4); got != 0 {
		t.Fatalf("index entries in old key range [1,4] = %d, want 0", got)
	}
	if got := countIndexEntries(t, env.table, 1, 200); got != 20 {
		t.Fatalf("total index entries = %d, want 20", got)
	}
}
