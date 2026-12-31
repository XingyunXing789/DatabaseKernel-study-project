// Index metadata registration lives on the catalog page together with the
// table entries: after a restart, opening the catalog is enough to find both
// every table heap and every index tree.
package catalog

import (
	"errors"
	"fmt"

	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/common"
)

var (
	// ErrIndexExists means CreateIndex was called with an index name that is
	// already registered for this table.
	ErrIndexExists = errors.New("catalog: index already exists")
	// ErrIndexNotFound means no index with the requested name is registered
	// for this table.
	ErrIndexNotFound = errors.New("catalog: index not found")
	// ErrInvalidIndexName means the index name is empty.
	ErrInvalidIndexName = errors.New("catalog: index name must not be empty")
)

// IndexEntry describes one registered index: its name and the meta page of
// the B+ tree that implements it. The tree itself lives in package index;
// the catalog only remembers where to find it after a restart.
type IndexEntry struct {
	Name       string
	MetaPageID common.PageID
}

// CreateIndex records an index on the given table. metaPageID is the B+ tree
// meta page; the tree must already exist on disk. On any failure nothing is
// registered and page 0 is left untouched.
func (c *Catalog) CreateIndex(tableName, indexName string, metaPageID common.PageID) error {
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
	for _, idx := range info.indexes {
		if idx.name == indexName {
			return fmt.Errorf("%w: %q on table %q", ErrIndexExists, indexName, tableName)
		}
	}

	// Reserve space for the new entry before mutating memory, so a full
	// catalog page does not leave half-applied state behind.
	probe := c.probeWith(tableName, indexName, metaPageID)
	if _, err := encodeCatalogChecked(probe); err != nil {
		return err
	}

	info.indexes = append(info.indexes, &indexInfo{name: indexName, metaPageID: metaPageID})
	if err := c.persist(); err != nil {
		info.indexes = info.indexes[:len(info.indexes)-1]
		return err
	}
	return nil
}

// probeWith builds a probe copy of the catalog where the named table has one
// extra index appended. The probed table gets its own clone so the real
// catalog entry is never mutated before the capacity check passes.
func (c *Catalog) probeWith(tableName, indexName string, metaPageID common.PageID) []*tableInfo {
	probe := make([]*tableInfo, 0, len(c.order))
	for _, n := range c.order {
		info := c.entries[n]
		if n == tableName {
			clone := *info
			clone.indexes = append(append([]*indexInfo(nil), info.indexes...),
				&indexInfo{name: indexName, metaPageID: metaPageID})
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
		out = append(out, IndexEntry{Name: idx.name, MetaPageID: idx.metaPageID})
	}
	return out, nil
}

// DropIndex removes an index registration. The B+ tree pages are not
// reclaimed yet because the disk manager has no free-page list.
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
