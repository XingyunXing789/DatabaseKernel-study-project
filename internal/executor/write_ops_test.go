package executor

import (
	"errors"
	"testing"

	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/types"
)

func TestDeleteWithFilterRemovesMatchingRows(t *testing.T) {
	env := mustOpenEnv(t, 4)
	env.seed(t, row(1, "a", true), row(2, "b", false), row(3, "c", true), row(4, "d", true))

	scan := NewSeqScan(env.table)
	filter := NewFilter(scan,
		Comparison{Op: OpLess, Left: ColumnRef{Index: 0}, Right: Constant{Value: types.IntValue(3)}})
	del := NewDelete(filter, env.table)

	tuples, _ := drain(t, del)
	if len(tuples) != 1 || countAt(t, tuples[0]) != 2 {
		t.Fatalf("rows_deleted = %v, want 2", tuples)
	}

	tuples, _ = drain(t, NewSeqScan(env.table))
	if len(tuples) != 2 {
		t.Fatalf("after delete scan produced %d rows, want 2", len(tuples))
	}
	for _, tuple := range tuples {
		if got := intAt(t, tuple, "id"); got < 3 {
			t.Fatalf("row id=%d survived a delete of id<3", got)
		}
	}
}

func TestUpdateRewritesMatchingRows(t *testing.T) {
	env := mustOpenEnv(t, 4)
	env.seed(t, row(1, "a", true), row(2, "b", false), row(3, "c", true))

	// Double every id below 3.
	scan := NewSeqScan(env.table)
	filter := NewFilter(scan,
		Comparison{Op: OpLess, Left: ColumnRef{Index: 0}, Right: Constant{Value: types.IntValue(3)}})
	setter := func(tuple types.Tuple) (types.Tuple, error) {
		id, err := tuple.ValueAt(0)
		if err != nil {
			return types.Tuple{}, err
		}
		n, _ := id.AsInt()
		name, _ := tuple.ValueAt(1)
		active, _ := tuple.ValueAt(2)
		return types.NewTuple(types.IntValue(n*2), name, active), nil
	}
	upd := NewUpdate(filter, env.table, setter)

	tuples, _ := drain(t, upd)
	if len(tuples) != 1 || countAt(t, tuples[0]) != 2 {
		t.Fatalf("rows_updated = %v, want 2", tuples)
	}

	tuples, _ = drain(t, NewSeqScan(env.table))
	got := map[int64]bool{}
	for _, tuple := range tuples {
		got[intAt(t, tuple, "id")] = true
	}
	for _, want := range []int64{2, 4, 3} {
		if !got[want] {
			t.Fatalf("after update, ids are %v, missing %d", got, want)
		}
	}
}

func TestPredicateTypeMismatchIsAnError(t *testing.T) {
	env := mustOpenEnv(t, 4)
	env.seed(t, row(1, "a", true))

	// Comparing the INT column against a VARCHAR constant must fail loudly.
	filter := NewFilter(NewSeqScan(env.table),
		Comparison{Op: OpEqual, Left: ColumnRef{Index: 0}, Right: Constant{Value: types.VarcharValue("1")}})
	if err := filter.Init(); err != nil {
		t.Fatalf("Init: %v", err)
	}
	_, _, err := filter.Next()
	if err == nil || errors.Is(err, ErrIteratorDone) {
		t.Fatalf("Next = %v, want a type mismatch error", err)
	}
}

func TestPredicateMustProduceBool(t *testing.T) {
	env := mustOpenEnv(t, 4)
	env.seed(t, row(1, "a", true))

	// A filter over a non-BOOL expression (bare column) is a contract error.
	filter := NewFilter(NewSeqScan(env.table), ColumnRef{Index: 0})
	if err := filter.Init(); err != nil {
		t.Fatalf("Init: %v", err)
	}
	if _, _, err := filter.Next(); err == nil || errors.Is(err, ErrIteratorDone) {
		t.Fatalf("Next = %v, want a BOOL-type error", err)
	}
}

func TestValuesRejectsWrongArity(t *testing.T) {
	if _, err := NewValuesExec(testSchema, []types.Tuple{types.NewTuple(types.IntValue(1))}); err == nil {
		t.Fatalf("values row with 1 column must be rejected against a 3-column schema")
	}
}
