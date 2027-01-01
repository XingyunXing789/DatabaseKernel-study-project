package catalog

import (
	"fmt"

	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/common"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/index"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/table"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/types"
)

// Table is the typed view of one table: the schema, the heap that holds
// encoded rows, and the indexes that mirror indexed INT columns. Callers
// work with types.Tuple; encoding, decoding and index maintenance happen
// here so no other layer has to know the row byte format.
//
// Contract:
//   - InsertTuple accepts only tuples that match the table schema, and each
//     indexed key must be unique across the table.
//   - Every write keeps the heap and all registered indexes in agreement:
//     a row inserted, deleted or updated through Table is visible through
//     every index immediately, and a rejected write leaves both unchanged
//     in the normal (no I/O error) case.
//   - GetTuple / Scan always return tuples decoded with that schema; a row
//     that does not decode is an error, never a silently skipped row.
//   - Indexes registered after OpenTable are picked up by the same handle,
//     because the handle shares the catalog's tableInfo entry.
type Table struct {
	name   string
	schema *types.Schema
	heap   *table.Heap
	cat    *Catalog
	info   *tableInfo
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

// IndexOn returns the name of the index whose key column is column, if any.
// The optimizer uses it to decide whether a predicate can drive an index.
func (t *Table) IndexOn(column string) (string, bool) {
	for _, idx := range t.info.indexes {
		if idx.column == column {
			return idx.name, true
		}
	}
	return "", false
}

// ScanIndex calls fn for every index entry whose key lies in [lo, hi], in
// ascending key order. fn receives only the RID; it runs with no page
// pinned, so it may call back into the table.
func (t *Table) ScanIndex(indexName string, lo, hi int64, fn func(rid common.RID) bool) error {
	for _, idx := range t.info.indexes {
		if idx.name == indexName {
			tree, err := t.cat.treeFor(idx)
			if err != nil {
				return err
			}
			return tree.Scan(lo, hi, func(_ int64, rid common.RID) bool { return fn(rid) })
		}
	}
	return fmt.Errorf("%w: %q on table %q", ErrIndexNotFound, indexName, t.name)
}

// indexKey extracts the key of the index's column from tuple and returns
// the opened tree together with it, so callers make one pass per index.
func (t *Table) indexKey(idx *indexInfo, tuple types.Tuple) (int64, *index.BPlusTree, error) {
	colIdx, ok := t.schema.IndexOf(idx.column)
	if !ok {
		return 0, nil, fmt.Errorf("table %q: index %q references missing column %q", t.name, idx.name, idx.column)
	}
	key, err := tupleIntKey(tuple, colIdx)
	if err != nil {
		return 0, nil, fmt.Errorf("table %q: index %q key: %w", t.name, idx.name, err)
	}
	tree, err := t.cat.treeFor(idx)
	if err != nil {
		return 0, nil, fmt.Errorf("table %q: index %q: %w", t.name, idx.name, err)
	}
	return key, tree, nil
}

// InsertTuple encodes and stores one row, then adds its key to every index.
// A key that already exists in an index fails with index.ErrDuplicateKey and
// leaves the heap untouched.
func (t *Table) InsertTuple(tuple types.Tuple) (common.RID, error) {
	raw, err := tuple.Encode(t.schema)
	if err != nil {
		return common.InvalidRID, err
	}

	type pendingKey struct {
		info *indexInfo
		tree *index.BPlusTree
		key  int64
	}
	pending := make([]pendingKey, 0, len(t.info.indexes))
	for _, idx := range t.info.indexes {
		key, tree, err := t.indexKey(idx, tuple)
		if err != nil {
			return common.InvalidRID, err
		}
		// Check uniqueness before writing the heap: a rejected insert
		// then costs no tombstone and no rollback.
		if _, found, err := tree.Get(key); err != nil {
			return common.InvalidRID, fmt.Errorf("table %q: index %q: %w", t.name, idx.name, err)
		} else if found {
			return common.InvalidRID, fmt.Errorf("table %q: index %q: %w (key %d)", t.name, idx.name, index.ErrDuplicateKey, key)
		}
		pending = append(pending, pendingKey{info: idx, tree: tree, key: key})
	}

	rid, err := t.heap.InsertTuple(raw)
	if err != nil {
		return common.InvalidRID, err
	}
	for i, p := range pending {
		if err := p.tree.Insert(p.key, rid); err != nil {
			for j := 0; j < i; j++ {
				_ = pending[j].tree.Delete(pending[j].key)
			}
			_ = t.heap.DeleteTuple(rid)
			return common.InvalidRID, fmt.Errorf("table %q: index %q: %w", t.name, p.info.name, err)
		}
	}
	return rid, nil
}

// GetTuple reads and decodes the row at rid.
func (t *Table) GetTuple(rid common.RID) (types.Tuple, error) {
	raw, err := t.heap.GetTuple(rid)
	if err != nil {
		return types.Tuple{}, err
	}
	return types.DecodeTuple(t.schema, raw)
}

// DeleteTuple removes the row at rid from every index first, then from the
// heap. Validating all index entries up front means a corrupt or lagging
// index is reported before anything is mutated.
func (t *Table) DeleteTuple(rid common.RID) error {
	raw, err := t.heap.GetTuple(rid)
	if err != nil {
		return err
	}
	oldTuple, err := types.DecodeTuple(t.schema, raw)
	if err != nil {
		return fmt.Errorf("table %q: undecodable row at %s: %w", t.name, rid, err)
	}

	type indexRef struct {
		info *indexInfo
		tree *index.BPlusTree
		key  int64
	}
	refs := make([]indexRef, 0, len(t.info.indexes))
	for _, idx := range t.info.indexes {
		key, tree, err := t.indexKey(idx, oldTuple)
		if err != nil {
			return err
		}
		stored, found, err := tree.Get(key)
		if err != nil {
			return fmt.Errorf("table %q: index %q: %w", t.name, idx.name, err)
		}
		if !found {
			return fmt.Errorf("table %q: index %q is missing key %d of row %s", t.name, idx.name, key, rid)
		}
		if stored != rid {
			return fmt.Errorf("table %q: index %q maps key %d to %s, expected %s", t.name, idx.name, key, stored, rid)
		}
		refs = append(refs, indexRef{info: idx, tree: tree, key: key})
	}

	for i, r := range refs {
		if err := r.tree.Delete(r.key); err != nil {
			for j := 0; j < i; j++ {
				_ = refs[j].tree.Insert(refs[j].key, rid)
			}
			return fmt.Errorf("table %q: index %q: %w", t.name, r.info.name, err)
		}
	}
	if err := t.heap.DeleteTuple(rid); err != nil {
		for _, r := range refs {
			_ = r.tree.Insert(r.key, rid)
		}
		return err
	}
	return nil
}

// UpdateTuple replaces the row at rid. The returned RID equals rid when the
// new row fit in place; otherwise the heap moved the row and the new RID is
// returned. Every index is refreshed afterwards: a changed key is removed
// and re-inserted, and an unchanged key gets its pointer updated when the
// heap moved the row to a new RID.
func (t *Table) UpdateTuple(rid common.RID, tuple types.Tuple) (common.RID, error) {
	raw, err := tuple.Encode(t.schema)
	if err != nil {
		return common.InvalidRID, err
	}
	oldRaw, err := t.heap.GetTuple(rid)
	if err != nil {
		return common.InvalidRID, err
	}
	oldTuple, err := types.DecodeTuple(t.schema, oldRaw)
	if err != nil {
		return common.InvalidRID, fmt.Errorf("table %q: undecodable row at %s: %w", t.name, rid, err)
	}

	type keyChange struct {
		info   *indexInfo
		tree   *index.BPlusTree
		oldKey int64
		newKey int64
	}
	changes := make([]keyChange, 0, len(t.info.indexes))
	for _, idx := range t.info.indexes {
		oldKey, tree, err := t.indexKey(idx, oldTuple)
		if err != nil {
			return common.InvalidRID, err
		}
		newKey, _, err := t.indexKey(idx, tuple)
		if err != nil {
			return common.InvalidRID, err
		}
		if newKey != oldKey {
			if _, found, err := tree.Get(newKey); err != nil {
				return common.InvalidRID, fmt.Errorf("table %q: index %q: %w", t.name, idx.name, err)
			} else if found {
				return common.InvalidRID, fmt.Errorf("table %q: index %q: %w (key %d)", t.name, idx.name, index.ErrDuplicateKey, newKey)
			}
		}
		changes = append(changes, keyChange{info: idx, tree: tree, oldKey: oldKey, newKey: newKey})
	}

	newRID, err := t.heap.UpdateTuple(rid, raw)
	if err != nil {
		return common.InvalidRID, err
	}
	for _, ch := range changes {
		if ch.newKey == ch.oldKey && newRID == rid {
			continue
		}
		if err := ch.tree.Delete(ch.oldKey); err != nil {
			return common.InvalidRID, fmt.Errorf("table %q: index %q: %w (heap updated, index may be stale)", t.name, ch.info.name, err)
		}
		if err := ch.tree.Insert(ch.newKey, newRID); err != nil {
			_ = ch.tree.Insert(ch.oldKey, rid)
			return common.InvalidRID, fmt.Errorf("table %q: index %q: %w (heap updated, index may be stale)", t.name, ch.info.name, err)
		}
	}
	return newRID, nil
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
