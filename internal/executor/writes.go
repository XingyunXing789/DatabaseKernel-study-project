package executor

import (
	"errors"

	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/common"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/types"
)

// InsertExec drains its child and inserts every tuple into target. Its own
// output is one row: the number of rows inserted.
//
// Contract:
//   - The first Next consumes the whole child, writes all rows, then returns
//     the count row; the second Next returns ErrIteratorDone.
//   - If any insert fails, the rows already inserted stay inserted (no
//     rollback yet; that arrives with P7 transactions).
type InsertExec struct {
	child  Executor
	target InsertTarget
	schema *types.Schema
	done   bool
}

// NewInsert drains child into target.
func NewInsert(child Executor, target InsertTarget) *InsertExec {
	return &InsertExec{
		child:  child,
		target: target,
		schema: countRowSchema("rows_inserted"),
	}
}

// Schema implements Executor.
func (i *InsertExec) Schema() *types.Schema { return i.schema }

// Child returns the operator this insert drains.
func (i *InsertExec) Child() Executor { return i.child }

// Target returns the table this insert writes into.
func (i *InsertExec) Target() InsertTarget { return i.target }

// Init implements Executor.
func (i *InsertExec) Init() error {
	i.done = false
	return i.child.Init()
}

// Next implements Executor.
func (i *InsertExec) Next() (types.Tuple, common.RID, error) {
	if i.done {
		return types.Tuple{}, common.InvalidRID, ErrIteratorDone
	}
	i.done = true
	tuples, _, err := collect(i.child)
	if err != nil {
		return types.Tuple{}, common.InvalidRID, err
	}
	for _, tuple := range tuples {
		if _, err := i.target.InsertTuple(tuple); err != nil {
			return types.Tuple{}, common.InvalidRID, err
		}
	}
	return countTuple("rows_inserted", len(tuples)), common.InvalidRID, nil
}

// DeleteExec drains its child and deletes every row whose RID the child
// reports. Only scan-backed children carry RIDs; feeding it a child without
// RIDs fails per row with "tuple not found".
type DeleteExec struct {
	child  Executor
	target DeleteTarget
	schema *types.Schema
	done   bool
}

// NewDelete deletes every child row from target.
func NewDelete(child Executor, target DeleteTarget) *DeleteExec {
	return &DeleteExec{
		child:  child,
		target: target,
		schema: countRowSchema("rows_deleted"),
	}
}

// Schema implements Executor.
func (d *DeleteExec) Schema() *types.Schema { return d.schema }

// Child returns the operator this delete drains.
func (d *DeleteExec) Child() Executor { return d.child }

// Target returns the table this delete removes rows from.
func (d *DeleteExec) Target() DeleteTarget { return d.target }

// Init implements Executor.
func (d *DeleteExec) Init() error {
	d.done = false
	return d.child.Init()
}

// Next implements Executor.
func (d *DeleteExec) Next() (types.Tuple, common.RID, error) {
	if d.done {
		return types.Tuple{}, common.InvalidRID, ErrIteratorDone
	}
	d.done = true
	_, rids, err := collect(d.child)
	if err != nil {
		return types.Tuple{}, common.InvalidRID, err
	}
	deleted := 0
	for _, rid := range rids {
		if err := d.target.DeleteTuple(rid); err != nil {
			return types.Tuple{}, common.InvalidRID, err
		}
		deleted++
	}
	return countTuple("rows_deleted", deleted), common.InvalidRID, nil
}

// UpdateFunc rewrites one row. It must return a tuple matching the table
// schema.
type UpdateFunc func(types.Tuple) (types.Tuple, error)

// UpdateExec drains its child and rewrites every row through setter. Rows
// that grow beyond their slot are moved to a new RID automatically by the
// heap.
type UpdateExec struct {
	child  Executor
	target UpdateTarget
	setter UpdateFunc
	schema *types.Schema
	done   bool
}

// NewUpdate rewrites every child row with setter.
func NewUpdate(child Executor, target UpdateTarget, setter UpdateFunc) *UpdateExec {
	return &UpdateExec{
		child:  child,
		target: target,
		setter: setter,
		schema: countRowSchema("rows_updated"),
	}
}

// Schema implements Executor.
func (u *UpdateExec) Schema() *types.Schema { return u.schema }

// Child returns the operator this update drains.
func (u *UpdateExec) Child() Executor { return u.child }

// Target returns the table this update rewrites rows in.
func (u *UpdateExec) Target() UpdateTarget { return u.target }

// Setter returns the row rewriting function.
func (u *UpdateExec) Setter() UpdateFunc { return u.setter }

// Init implements Executor.
func (u *UpdateExec) Init() error {
	u.done = false
	return u.child.Init()
}

// Next implements Executor.
func (u *UpdateExec) Next() (types.Tuple, common.RID, error) {
	if u.done {
		return types.Tuple{}, common.InvalidRID, ErrIteratorDone
	}
	u.done = true
	tuples, rids, err := collect(u.child)
	if err != nil {
		return types.Tuple{}, common.InvalidRID, err
	}
	updated := 0
	for i, tuple := range tuples {
		newTuple, err := u.setter(tuple)
		if err != nil {
			return types.Tuple{}, common.InvalidRID, err
		}
		if newTuple.Len() != u.child.Schema().ColumnCount() {
			return types.Tuple{}, common.InvalidRID, errors.New("update: setter changed the row width")
		}
		if _, err := u.target.UpdateTuple(rids[i], newTuple); err != nil {
			return types.Tuple{}, common.InvalidRID, err
		}
		updated++
	}
	return countTuple("rows_updated", updated), common.InvalidRID, nil
}
