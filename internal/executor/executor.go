// Package executor implements the pull-based (Volcano) execution model.
// Every operator is an Executor: Init resets it, and Next produces one tuple
// at a time until it reports ErrIteratorDone. Operators are composed into a
// pipeline tree whose root drives everything: the root calls Next on its
// child, which calls Next on its own child, and so on, so a tuple travels
// upward one step at a time and no operator ever materializes the whole
// input.
package executor

import (
	"errors"

	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/common"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/table"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/types"
)

// ErrIteratorDone is returned by Next when the operator has no more output.
// It is a sentinel: callers compare with errors.Is, and the next Init may
// restart the same operator.
var ErrIteratorDone = errors.New("executor: iterator done")

// Executor is one node of a query pipeline.
//
// Contract:
//   - Init must be called before the first Next; it may be called again to
//     restart the operator from scratch.
//   - Next returns (tuple, rid, nil) for the next output tuple. When the
//     input is exhausted it returns (zero, zero, ErrIteratorDone), and keeps
//     doing so until re-initialized. Every other error aborts the pipeline.
//   - The returned tuple may be reused by the operator after the call
//     returns, so a consumer that keeps it must copy it.
//   - rid is meaningful only for operators that know where rows live
//     (SeqScan); others return common.InvalidRID.
type Executor interface {
	// Schema describes the output tuples of this operator.
	Schema() *types.Schema
	Init() error
	Next() (types.Tuple, common.RID, error)
}

// ScanSource is what a scan operator needs from a stored table.
type ScanSource interface {
	Schema() *types.Schema
	Iter() *table.HeapIterator
}

// InsertTarget is what an insert operator writes into.
type InsertTarget interface {
	InsertTuple(types.Tuple) (common.RID, error)
}

// DeleteTarget is what a delete operator removes rows from.
type DeleteTarget interface {
	DeleteTuple(common.RID) error
}

// UpdateTarget is what an update operator rewrites rows in.
type UpdateTarget interface {
	UpdateTuple(common.RID, types.Tuple) (common.RID, error)
}

// collect drains child into a slice. Write operators (insert, delete,
// update) use it in one shot, because their output is a single count row
// produced after the whole child is consumed.
func collect(child Executor) ([]types.Tuple, []common.RID, error) {
	if err := child.Init(); err != nil {
		return nil, nil, err
	}
	var tuples []types.Tuple
	var rids []common.RID
	for {
		tuple, rid, err := child.Next()
		if errors.Is(err, ErrIteratorDone) {
			return tuples, rids, nil
		}
		if err != nil {
			return nil, nil, err
		}
		tuples = append(tuples, tuple)
		rids = append(rids, rid)
	}
}

// countRowSchema is the output schema shared by the insert, delete and
// update operators: one INT column holding how many rows were affected.
func countRowSchema(name string) *types.Schema {
	return types.NewSchema(types.Column{Name: name, Type: types.TypeInt})
}

// countTuple builds the single output row of a write operator.
func countTuple(name string, n int) types.Tuple {
	return types.NewTuple(types.IntValue(int64(n)))
}
