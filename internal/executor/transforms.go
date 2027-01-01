package executor

import (
	"errors"
	"fmt"

	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/common"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/types"
)

// FilterExec passes through only the child tuples whose predicate evaluates
// to true. The predicate must produce a BOOL value.
type FilterExec struct {
	child     Executor
	predicate Expression
}

// NewFilter wraps child with predicate.
func NewFilter(child Executor, predicate Expression) *FilterExec {
	return &FilterExec{child: child, predicate: predicate}
}

// Schema implements Executor: filtering does not change the row shape.
func (f *FilterExec) Schema() *types.Schema { return f.child.Schema() }

// Child returns the operator this filter pulls from.
func (f *FilterExec) Child() Executor { return f.child }

// Predicate returns the filter condition evaluated for every child tuple.
func (f *FilterExec) Predicate() Expression { return f.predicate }

// Init implements Executor.
func (f *FilterExec) Init() error { return f.child.Init() }

// Next implements Executor.
func (f *FilterExec) Next() (types.Tuple, common.RID, error) {
	for {
		tuple, rid, err := f.child.Next()
		if errors.Is(err, ErrIteratorDone) {
			return types.Tuple{}, common.InvalidRID, ErrIteratorDone
		}
		if err != nil {
			return types.Tuple{}, common.InvalidRID, err
		}
		keep, err := f.predicate.Eval(tuple)
		if err != nil {
			return types.Tuple{}, common.InvalidRID, fmt.Errorf("filter predicate: %w", err)
		}
		b, err := keep.AsBool()
		if err != nil {
			return types.Tuple{}, common.InvalidRID, fmt.Errorf("filter predicate must be BOOL, got %s: %w", keep.Kind(), err)
		}
		if b {
			return tuple, rid, nil
		}
	}
}

// ProjectExec reshapes each child tuple by selecting columns. Columns may be
// reordered, duplicated or dropped; the output schema is given explicitly.
type ProjectExec struct {
	child  Executor
	index  []int // index[i] = child column index of output column i
	schema *types.Schema
}

// NewProject wraps child. columns are the output columns; each must name a
// child column (resolved through the child schema).
func NewProject(child Executor, columns ...types.Column) (*ProjectExec, error) {
	childSchema := child.Schema()
	index := make([]int, 0, len(columns))
	for _, col := range columns {
		i, ok := childSchema.IndexOf(col.Name)
		if !ok {
			return nil, fmt.Errorf("project: child has no column %q", col.Name)
		}
		index = append(index, i)
	}
	return &ProjectExec{
		child:  child,
		index:  index,
		schema: types.NewSchema(columns...),
	}, nil
}

// Schema implements Executor.
func (p *ProjectExec) Schema() *types.Schema { return p.schema }

// Child returns the operator this projection pulls from.
func (p *ProjectExec) Child() Executor { return p.child }

// Columns returns the output columns in output order.
func (p *ProjectExec) Columns() []types.Column { return p.schema.Columns() }

// Indexes returns a copy of the mapping from output column i to child column
// index. The optimizer uses it to rewrite predicates that reference the
// projection's output in terms of the projection's child.
func (p *ProjectExec) Indexes() []int { return append([]int(nil), p.index...) }

// Init implements Executor.
func (p *ProjectExec) Init() error { return p.child.Init() }

// Next implements Executor.
func (p *ProjectExec) Next() (types.Tuple, common.RID, error) {
	tuple, rid, err := p.child.Next()
	if err != nil {
		return types.Tuple{}, common.InvalidRID, err
	}
	values := make([]types.Value, 0, len(p.index))
	for _, i := range p.index {
		v, err := tuple.ValueAt(i)
		if err != nil {
			return types.Tuple{}, common.InvalidRID, err
		}
		values = append(values, v)
	}
	return types.NewTuple(values...), rid, nil
}

// LimitExec stops the child after n tuples.
type LimitExec struct {
	child   Executor
	n       int
	emitted int
	done    bool
}

// NewLimit wraps child so that at most n tuples are emitted per Init.
func NewLimit(child Executor, n int) *LimitExec {
	return &LimitExec{child: child, n: n}
}

// Schema implements Executor.
func (l *LimitExec) Schema() *types.Schema { return l.child.Schema() }

// Child returns the operator this limit pulls from.
func (l *LimitExec) Child() Executor { return l.child }

// Limit returns the maximum number of tuples emitted per Init.
func (l *LimitExec) Limit() int { return l.n }

// Init implements Executor.
func (l *LimitExec) Init() error {
	l.emitted = 0
	l.done = l.n <= 0
	return l.child.Init()
}

// Next implements Executor. Once the limit is reached the child is not
// asked for more tuples, so an expensive child stops doing work.
func (l *LimitExec) Next() (types.Tuple, common.RID, error) {
	if l.done || l.emitted >= l.n {
		l.done = true
		return types.Tuple{}, common.InvalidRID, ErrIteratorDone
	}
	tuple, rid, err := l.child.Next()
	if err != nil {
		return types.Tuple{}, common.InvalidRID, err
	}
	l.emitted++
	return tuple, rid, nil
}
