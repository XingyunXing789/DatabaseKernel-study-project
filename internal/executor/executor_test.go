package executor

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/buffer"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/catalog"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/common"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/storage"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/types"
)

// testSchema is (id INT, name VARCHAR, active BOOL).
var testSchema = types.NewSchema(
	types.Column{Name: "id", Type: types.TypeInt},
	types.Column{Name: "name", Type: types.TypeVarchar},
	types.Column{Name: "active", Type: types.TypeBool},
)

func row(id int64, name string, active bool) types.Tuple {
	return types.NewTuple(types.IntValue(id), types.VarcharValue(name), types.BoolValue(active))
}

type testEnv struct {
	dm      *storage.DiskManager
	bpm     *buffer.BufferPoolManager
	catalog *catalog.Catalog
	table   *catalog.Table
}

func mustOpenEnv(t *testing.T, poolSize int) *testEnv {
	t.Helper()
	dm, err := storage.OpenDiskManager(filepath.Join(t.TempDir(), "exec.db"))
	if err != nil {
		t.Fatalf("OpenDiskManager: %v", err)
	}
	t.Cleanup(func() { _ = dm.Close() })
	bpm := buffer.NewBufferPoolManager(poolSize, dm)
	cat, err := catalog.Open(bpm)
	if err != nil {
		t.Fatalf("catalog.Open: %v", err)
	}
	table, err := cat.CreateTable("t", testSchema)
	if err != nil {
		t.Fatalf("CreateTable: %v", err)
	}
	return &testEnv{dm: dm, bpm: bpm, catalog: cat, table: table}
}

// seed inserts rows directly through the table handle.
func (env *testEnv) seed(t *testing.T, rows ...types.Tuple) {
	t.Helper()
	for i, r := range rows {
		if _, err := env.table.InsertTuple(r); err != nil {
			t.Fatalf("seed row %d: %v", i, err)
		}
	}
}

// drain runs a pipeline to exhaustion and returns all output tuples.
func drain(t *testing.T, exec Executor) ([]types.Tuple, []common.RID) {
	t.Helper()
	if err := exec.Init(); err != nil {
		t.Fatalf("Init: %v", err)
	}
	var tuples []types.Tuple
	var rids []common.RID
	for {
		tuple, rid, err := exec.Next()
		if errors.Is(err, ErrIteratorDone) {
			return tuples, rids
		}
		if err != nil {
			t.Fatalf("Next: %v", err)
		}
		tuples = append(tuples, tuple)
		rids = append(rids, rid)
	}
}

func intAt(t *testing.T, tuple types.Tuple, col string) int64 {
	t.Helper()
	i, ok := testSchema.IndexOf(col)
	if !ok {
		t.Fatalf("no column %q", col)
	}
	v, err := tuple.ValueAt(i)
	if err != nil {
		t.Fatalf("ValueAt(%d): %v", i, err)
	}
	got, err := v.AsInt()
	if err != nil {
		t.Fatalf("column %q: %v", col, err)
	}
	return got
}

// countAt reads the single INT column of a write operator's count row.
func countAt(t *testing.T, tuple types.Tuple) int64 {
	t.Helper()
	if tuple.Len() != 1 {
		t.Fatalf("count row has %d values, want 1", tuple.Len())
	}
	v, err := tuple.ValueAt(0)
	if err != nil {
		t.Fatalf("ValueAt(0): %v", err)
	}
	got, err := v.AsInt()
	if err != nil {
		t.Fatalf("count value: %v", err)
	}
	return got
}

func TestSeqScanReturnsRowsAndRIDs(t *testing.T) {
	env := mustOpenEnv(t, 4)
	env.seed(t, row(1, "a", true), row(2, "b", false), row(3, "c", true))

	scan := NewSeqScan(env.table)
	tuples, rids := drain(t, scan)
	if len(tuples) != 3 {
		t.Fatalf("scan produced %d rows, want 3", len(tuples))
	}
	for i, want := range []int64{1, 2, 3} {
		if got := intAt(t, tuples[i], "id"); got != want {
			t.Fatalf("row %d id = %d, want %d", i, got, want)
		}
	}
	for i, rid := range rids {
		if !rid.IsValid() {
			t.Fatalf("row %d has invalid RID", i)
		}
	}
}

// One frame is enough for a full scan: the iterator holds a single pin at a
// time, so even the smallest possible buffer pool can stream the table.
func TestSeqScanWorksWithOneFramePool(t *testing.T) {
	env := mustOpenEnv(t, 1)
	env.seed(t, row(1, "a", true), row(2, "b", false), row(3, "c", true), row(4, "d", true))

	tuples, _ := drain(t, NewSeqScan(env.table))
	if len(tuples) != 4 {
		t.Fatalf("scan produced %d rows, want 4", len(tuples))
	}
}

func TestFilterPassesOnlyMatchingRows(t *testing.T) {
	env := mustOpenEnv(t, 4)
	env.seed(t, row(1, "a", true), row(2, "b", false), row(3, "c", true), row(5, "e", true))

	filter := NewFilter(NewSeqScan(env.table),
		Comparison{Op: OpGreaterEqual, Left: ColumnRef{Index: 0}, Right: Constant{Value: types.IntValue(3)}})
	tuples, _ := drain(t, filter)
	if len(tuples) != 2 {
		t.Fatalf("filter produced %d rows, want 2", len(tuples))
	}
	for _, want := range []int64{3, 5} {
		found := false
		for _, tuple := range tuples {
			if intAt(t, tuple, "id") == want {
				found = true
			}
		}
		if !found {
			t.Fatalf("filter lost row id=%d", want)
		}
	}
}

func TestProjectSelectsAndReordersColumns(t *testing.T) {
	env := mustOpenEnv(t, 4)
	env.seed(t, row(1, "a", true))

	proj, err := NewProject(NewSeqScan(env.table),
		types.Column{Name: "name", Type: types.TypeVarchar},
		types.Column{Name: "id", Type: types.TypeInt},
	)
	if err != nil {
		t.Fatalf("NewProject: %v", err)
	}
	tuples, _ := drain(t, proj)
	if len(tuples) != 1 {
		t.Fatalf("project produced %d rows, want 1", len(tuples))
	}
	tuple := tuples[0]
	if tuple.Len() != 2 {
		t.Fatalf("projected row has %d values, want 2", tuple.Len())
	}
	v0, _ := tuple.ValueAt(0)
	v1, _ := tuple.ValueAt(1)
	if s, _ := v0.AsVarchar(); s != "a" {
		t.Fatalf("first projected value = %q, want %q", s, "a")
	}
	if got, _ := v1.AsInt(); got != 1 {
		t.Fatalf("second projected value = %d, want 1", got)
	}
	if _, err := NewProject(NewSeqScan(env.table), types.Column{Name: "missing", Type: types.TypeInt}); err == nil {
		t.Fatalf("project on unknown column must fail")
	}
}

func TestLimitStopsChildEarly(t *testing.T) {
	env := mustOpenEnv(t, 4)
	env.seed(t, row(1, "a", true), row(2, "b", true), row(3, "c", true))

	lim := NewLimit(NewSeqScan(env.table), 2)
	tuples, _ := drain(t, lim)
	if len(tuples) != 2 {
		t.Fatalf("limit produced %d rows, want 2", len(tuples))
	}
	// Restarting the operator must give two rows again.
	tuples, _ = drain(t, lim)
	if len(tuples) != 2 {
		t.Fatalf("limit after restart produced %d rows, want 2", len(tuples))
	}
}

// The full read pipeline: scan -> filter -> project -> limit.
func TestNestedPipelineEndToEnd(t *testing.T) {
	env := mustOpenEnv(t, 4)
	env.seed(t,
		row(1, "a", true),
		row(2, "b", false),
		row(3, "c", true),
		row(4, "d", true),
		row(5, "e", false),
	)

	scan := NewSeqScan(env.table)
	filter := NewFilter(scan, And{
		Left:  Comparison{Op: OpGreater, Left: ColumnRef{Index: 0}, Right: Constant{Value: types.IntValue(1)}},
		Right: Not{Inner: Comparison{Op: OpEqual, Left: ColumnRef{Index: 2}, Right: Constant{Value: types.BoolValue(false)}}},
	})
	proj, err := NewProject(filter, types.Column{Name: "id", Type: types.TypeInt})
	if err != nil {
		t.Fatalf("NewProject: %v", err)
	}
	lim := NewLimit(proj, 2)

	tuples, _ := drain(t, lim)
	if len(tuples) != 2 {
		t.Fatalf("pipeline produced %d rows, want 2", len(tuples))
	}
	if got := intAt(t, tuples[0], "id"); got != 3 {
		t.Fatalf("first output id = %d, want 3", got)
	}
	if got := intAt(t, tuples[1], "id"); got != 4 {
		t.Fatalf("second output id = %d, want 4", got)
	}
}

func TestValuesInsertPipelinePersists(t *testing.T) {
	env := mustOpenEnv(t, 4)

	values, err := NewValuesExec(testSchema, []types.Tuple{
		row(1, "a", true), row(2, "b", false), row(3, "c", true),
	})
	if err != nil {
		t.Fatalf("NewValuesExec: %v", err)
	}
	ins := NewInsert(values, env.table)

	tuples, _ := drain(t, ins)
	if len(tuples) != 1 {
		t.Fatalf("insert produced %d rows, want 1", len(tuples))
	}
	if got := countAt(t, tuples[0]); got != 3 {
		t.Fatalf("rows_inserted = %d, want 3", got)
	}
	// A second Next without re-Init reports done: the write happened once.
	if _, _, err := ins.Next(); !errors.Is(err, ErrIteratorDone) {
		t.Fatalf("second Next after one pass = %v, want ErrIteratorDone", err)
	}

	// Persistence: reopen the whole database and scan.
	if err := env.bpm.FlushAllPages(); err != nil {
		t.Fatalf("FlushAllPages: %v", err)
	}
	path := env.dm.Path()
	if err := env.dm.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	dm3, err := storage.OpenDiskManager(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer dm3.Close()
	bpm3 := buffer.NewBufferPoolManager(4, dm3)
	cat3, err := catalog.Open(bpm3)
	if err != nil {
		t.Fatalf("reopen catalog: %v", err)
	}
	table3, err := cat3.OpenTable("t")
	if err != nil {
		t.Fatalf("OpenTable: %v", err)
	}
	tuples, _ = drain(t, NewSeqScan(table3))
	if len(tuples) != 3 {
		t.Fatalf("after reopen scan produced %d rows, want 3", len(tuples))
	}
}
