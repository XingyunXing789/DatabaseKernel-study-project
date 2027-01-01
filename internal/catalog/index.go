// Index metadata registration lives on the catalog page together with the
// table entries: after a restart, opening the catalog is enough to find both
// every table heap and every index tree.
package catalog

import (
	"errors"
	"fmt"
	"math"

	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/buffer"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/common"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/index"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/table"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/types"
)

var (
	// ErrIndexExists means CreateIndex was called with an index name that is
	// already registered for this table, or with a column that already has
	// an index.
	ErrIndexExists = errors.New("catalog: index already exists")
	// ErrIndexNotFound means no index with the requested name is registered
	// for this table.
	ErrIndexNotFound = errors.New("catalog: index not found")
	// ErrInvalidIndexName means the index name is empty.
	ErrInvalidIndexName = errors.New("catalog: index name must not be empty")
	// ErrInvalidIndexColumn means the column does not exist or is not INT.
	// The disk B+ tree maps int64 keys to RIDs, so only INT columns can be
	// indexed today.
	ErrInvalidIndexColumn = errors.New("catalog: index column must be an existing INT column")
)

// IndexEntry describes one registered index: its name, the INT column whose
// values are its keys, and the meta page of the B+ tree that stores it. The
// tree itself lives in package index; the catalog only remembers where to
// find it after a restart.
type IndexEntry struct {
	Name       string
	Column     string
	MetaPageID common.PageID
}

// CreateIndex builds and registers a unique index on an INT column.
//
// Contract:
//   - metaPageID must point at an empty B+ tree created by index.CreateBPlusTree.
//   - Rows already in the table are inserted into the tree, so the index is
//     immediately usable. If two rows share the same key, the build fails
//     with index.ErrDuplicateKey, the keys inserted so far are removed, and
//     nothing is registered.
//   - Only one index per column is allowed, and only INT columns can be
//     indexed because the tree key is int64.
//   - On any failure page 0 is left untouched.
func (c *Catalog) CreateIndex(tableName, indexName, columnName string, metaPageID common.PageID) error {
	if indexName == "" {
		return ErrInvalidIndexName
	}
	info, ok := c.entries[tableName]
	if !ok {
		return fmt.Errorf("%w: %q", ErrTableNotFound, tableName)
	}
	if metaPageID == common.InvalidPageID || metaPageID < 0 {
		return fmt.Errorf("%w: invalid meta page id %d", ErrCorruptCatalog, metaPageID)
	}
	colIdx, ok := info.schema.IndexOf(columnName)
	if !ok || info.schema.ColumnAt(colIdx).Type != types.TypeInt {
		return fmt.Errorf("%w: %q on table %q", ErrInvalidIndexColumn, columnName, tableName)
	}
	for _, idx := range info.indexes {
		if idx.name == indexName {
			return fmt.Errorf("%w: %q on table %q", ErrIndexExists, indexName, tableName)
		}
		if idx.column == columnName {
			return fmt.Errorf("%w: column %q on table %q already has index %q",
				ErrIndexExists, columnName, tableName, idx.name)
		}
	}

	// Reserve space for the new entry before touching the tree or memory,
	// so a full catalog page does not leave half-applied state behind.
	probe := c.probeWith(tableName, indexName, columnName, metaPageID)
	if _, err := encodeCatalogChecked(probe); err != nil {
		return err
	}

	tree, err := index.OpenBPlusTree(c.bpm, metaPageID)
	if err != nil {
		return err
	}
	built, err := buildIndexFromHeap(c.bpm, info, tree, colIdx)
	if err != nil {
		return err
	}
	// buildIndexFromHeap has already removed its own keys on failure; from
	// here on a failure removes the keys it did insert.
	entry := &indexInfo{name: indexName, column: columnName, metaPageID: metaPageID, tree: tree}
	info.indexes = append(info.indexes, entry)
	if err := c.persist(); err != nil {
		info.indexes = info.indexes[:len(info.indexes)-1]
		removeIndexKeys(tree, built)
		return err
	}
	return nil
}

// buildIndexFromHeap populates an empty tree from every live row of the
// table and returns the keys it inserted. On failure it removes exactly
// those keys and returns the error, so the caller can retry or drop the tree.
func buildIndexFromHeap(bpm *buffer.BufferPoolManager, info *tableInfo, tree *index.BPlusTree, colIdx int) ([]int64, error) {
	nonEmpty, err := treeHasKeys(tree)
	if err != nil {
		return nil, err
	}
	if nonEmpty {
		return nil, fmt.Errorf("catalog: cannot build index on table %q: B+ tree is not empty", info.name)
	}

	heap := table.OpenHeap(bpm, info.firstPageID)
	var keys []int64
	var buildErr error
	if err := heap.Scan(func(rid common.RID, raw []byte) bool {
		tuple, err := types.DecodeTuple(info.schema, raw)
		if err != nil {
			buildErr = fmt.Errorf("catalog: index build on table %q hit undecodable row at %s: %w", info.name, rid, err)
			return false
		}
		key, err := tupleIntKey(tuple, colIdx)
		if err != nil {
			buildErr = fmt.Errorf("catalog: index build on table %q row %s: %w", info.name, rid, err)
			return false
		}
		if err := tree.Insert(key, rid); err != nil {
			buildErr = fmt.Errorf("catalog: cannot build unique index on table %q (duplicate key %d?): %w", info.name, key, err)
			return false
		}
		keys = append(keys, key)
		return true
	}); err != nil {
		removeIndexKeys(tree, keys)
		return nil, err
	}
	if buildErr != nil {
		removeIndexKeys(tree, keys)
		return nil, buildErr
	}
	return keys, nil
}

// treeHasKeys reports whether the tree already holds at least one key.
func treeHasKeys(tree *index.BPlusTree) (bool, error) {
	found := false
	err := tree.Scan(math.MinInt64, math.MaxInt64, func(int64, common.RID) bool {
		found = true
		return false
	})
	if err != nil {
		return false, err
	}
	return found, nil
}

// removeIndexKeys deletes keys from a tree during rollback. Errors are
// ignored because the caller is already reporting the original failure and
// the tree will be discarded or reused only after a clean rebuild.
func removeIndexKeys(tree *index.BPlusTree, keys []int64) {
	for _, key := range keys {
		_ = tree.Delete(key)
	}
}

// tupleIntKey reads the INT key stored in column colIdx of tuple.
func tupleIntKey(tuple types.Tuple, colIdx int) (int64, error) {
	v, err := tuple.ValueAt(colIdx)
	if err != nil {
		return 0, err
	}
	n, err := v.AsInt()
	if err != nil {
		return 0, fmt.Errorf("key column is not INT: %w", err)
	}
	return n, nil
}

// probeWith builds a probe copy of the catalog where the named table has one
// extra index appended. The probed table gets its own clone so the real
// catalog entry is never mutated before the capacity check passes.
func (c *Catalog) probeWith(tableName, indexName, columnName string, metaPageID common.PageID) []*tableInfo {
	probe := make([]*tableInfo, 0, len(c.order))
	for _, n := range c.order {
		info := c.entries[n]
		if n == tableName {
			clone := *info
			clone.indexes = append(append([]*indexInfo(nil), info.indexes...),
				&indexInfo{name: indexName, column: columnName, metaPageID: metaPageID})
			probe = append(probe, &clone)
			continue
		}
		probe = append(probe, info)
	}
	return probe
}

// OpenIndex returns the meta page id of the named index on the table.
func (c *Catalog) OpenIndex(tableName, indexName string) (common.PageID, error) {
	info, ok := c.entries[tableName]
	if !ok {
		return common.InvalidPageID, fmt.Errorf("%w: %q", ErrTableNotFound, tableName)
	}
	for _, idx := range info.indexes {
		if idx.name == indexName {
			return idx.metaPageID, nil
		}
	}
	return common.InvalidPageID, fmt.Errorf("%w: %q on table %q", ErrIndexNotFound, indexName, tableName)
}

// ListIndexes returns the indexes of a table in creation order.
func (c *Catalog) ListIndexes(tableName string) ([]IndexEntry, error) {
	info, ok := c.entries[tableName]
	if !ok {
		return nil, fmt.Errorf("%w: %q", ErrTableNotFound, tableName)
	}
	out := make([]IndexEntry, 0, len(info.indexes))
	for _, idx := range info.indexes {
		out = append(out, IndexEntry{Name: idx.name, Column: idx.column, MetaPageID: idx.metaPageID})
	}
	return out, nil
}

// DropIndex removes an index registration. The B+ tree pages are not
// reclaimed yet because the disk manager has no free-page list. Writes stop
// maintaining the index as soon as the entry is gone.
func (c *Catalog) DropIndex(tableName, indexName string) error {
	info, ok := c.entries[tableName]
	if !ok {
		return fmt.Errorf("%w: %q", ErrTableNotFound, tableName)
	}
	pos := -1
	for i, idx := range info.indexes {
		if idx.name == indexName {
			pos = i
			break
		}
	}
	if pos < 0 {
		return fmt.Errorf("%w: %q on table %q", ErrIndexNotFound, indexName, tableName)
	}
	removed := info.indexes[pos]
	info.indexes = append(info.indexes[:pos], info.indexes[pos+1:]...)
	if err := c.persist(); err != nil {
		// Roll back memory so it still matches page 0.
		info.indexes = append(info.indexes, nil)
		copy(info.indexes[pos+1:], info.indexes[pos:])
		info.indexes[pos] = removed
		return err
	}
	return nil
}

// treeFor returns the opened B+ tree of idx, opening it from its meta page
// on first use and caching the handle. The tree object only holds the meta
// page id and the root page id, both of which live on disk, so a cached
// handle never goes stale across writes.
func (c *Catalog) treeFor(idx *indexInfo) (*index.BPlusTree, error) {
	if idx.tree != nil {
		return idx.tree, nil
	}
	tree, err := index.OpenBPlusTree(c.bpm, idx.metaPageID)
	if err != nil {
		return nil, err
	}
	idx.tree = tree
	return tree, nil
}
