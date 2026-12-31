package catalog

import (
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/common"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/table"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/types"
)

// Table is the typed view of one table: the schema plus the heap that holds
// encoded rows. Callers work with types.Tuple; encoding and decoding happen
// here so no other layer has to know the row byte format.
//
// Contract:
//   - InsertTuple accepts only tuples that match the table schema.
//   - GetTuple / Scan always return tuples decoded with that schema; a row
//     that does not decode is an error, never a silently skipped row.
type Table struct {
	name   string
	schema *types.Schema
	heap   *table.Heap
}

// Name returns the table name.
func (t *Table) Name() string {
	return t.name
}

// Schema returns the table schema. The schema is immutable after creation,
// so the pointer can be shared safely.
func (t *Table) Schema() *types.Schema {
	return t.schema
}

// FirstPageID returns the first page of the underlying heap.
func (t *Table) FirstPageID() common.PageID {
	return t.heap.FirstPageID()
}

// Heap exposes the physical heap for tests and lower-level tools. Normal
// code should use the typed methods on Table.
func (t *Table) Heap() *table.Heap {
	return t.heap
}

// Iter returns a lazy iterator over the live rows. Records are still
// encoded; the consumer decodes them with the table schema. The executor's
// scan operator uses this to pull one row at a time.
func (t *Table) Iter() *table.HeapIterator {
	return t.heap.Iter()
}

// InsertTuple encodes and stores one row.
func (t *Table) InsertTuple(tuple types.Tuple) (common.RID, error) {
	raw, err := tuple.Encode(t.schema)
	if err != nil {
		return common.InvalidRID, err
	}
	return t.heap.InsertTuple(raw)
}

// GetTuple reads and decodes the row at rid.
func (t *Table) GetTuple(rid common.RID) (types.Tuple, error) {
	raw, err := t.heap.GetTuple(rid)
	if err != nil {
		return types.Tuple{}, err
	}
	return types.DecodeTuple(t.schema, raw)
}

// DeleteTuple removes the row at rid.
func (t *Table) DeleteTuple(rid common.RID) error {
	return t.heap.DeleteTuple(rid)
}

// UpdateTuple replaces the row at rid. The returned RID equals rid when the
// new row fit in place; otherwise the row moved and the new RID is returned.
func (t *Table) UpdateTuple(rid common.RID, tuple types.Tuple) (common.RID, error) {
	raw, err := tuple.Encode(t.schema)
	if err != nil {
		return common.InvalidRID, err
	}
	return t.heap.UpdateTuple(rid, raw)
}

// Scan calls fn for every live row. Returning false from fn stops the scan.
func (t *Table) Scan(fn func(rid common.RID, tuple types.Tuple) bool) error {
	var decodeErr error
	err := t.heap.Scan(func(rid common.RID, raw []byte) bool {
		tuple, err := types.DecodeTuple(t.schema, raw)
		if err != nil {
			decodeErr = err
			return false
		}
		return fn(rid, tuple)
	})
	if err != nil {
		return err
	}
	return decodeErr
}
