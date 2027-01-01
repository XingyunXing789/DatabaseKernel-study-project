// Package catalog stores database metadata: which tables exist, their
// schemas and the first page of each table heap. Page 0 of every database
// file is the catalog page, so opening a database is enough to find every
// table again after a restart.
package catalog

import (
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/buffer"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/common"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/index"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/table"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/types"
)

var (
	// ErrTableExists means CreateTable was called with a name already in use.
	ErrTableExists = errors.New("catalog: table already exists")
	// ErrTableNotFound means no table with the requested name is registered.
	ErrTableNotFound = errors.New("catalog: table not found")
	// ErrInvalidTableName means the table name is empty.
	ErrInvalidTableName = errors.New("catalog: table name must not be empty")
	// ErrInvalidSchema means a schema has no columns, an empty column name
	// or duplicate column names.
	ErrInvalidSchema = errors.New("catalog: invalid schema")
	// ErrCatalogFull means the table metadata no longer fits in page 0.
	// Dropping a table frees space again.
	ErrCatalogFull = errors.New("catalog: catalog page is full, drop a table first")
	// ErrCorruptCatalog means page 0 does not hold a valid catalog image.
	ErrCorruptCatalog = errors.New("catalog: corrupt catalog page")
)

// Catalog page layout (little-endian):
//
//	offset 0   magic       8 bytes "DBKCAT03"
//	offset 8   version     uint32 (3)
//	offset 12  numTables   uint32
//	offset 16  dataLen     uint32  bytes used by entries after the header
//	offset 20  reserved    uint32 (0)
//	offset 24  entries     concatenated, each:
//	             entryLen     uint32  payload length in bytes
//	             nameLen      uint32
//	             name         nameLen bytes (UTF-8)
//	             firstPageID  int32   first page of the table heap
//	             schemaLen    uint32
//	             schema       types.EncodeSchema output
//	             numIndexes   uint32
//	             indexes      concatenated, each:
//	               idxNameLen  uint32
//	               idxName     idxNameLen bytes (UTF-8)
//	               colNameLen  uint32
//	               colName     colNameLen bytes (UTF-8), an INT column
//	               metaPageID  int32   B+ tree meta page of the index
const (
	catalogPageID   = common.PageID(0)
	catalogMagic    = "DBKCAT03"
	catalogVersion  = 3
	catalogHeaderSz = 24
)

// Catalog is the in-memory index over page 0. Every mutation rewrites the
// whole catalog page; reads go through the in-memory map.
//
// Contract:
//   - Page 0 is the single source of truth. A table exists after a restart
//     if and only if its entry is on page 0.
//   - CreateTable and DropTable either both update memory and page 0, or
//     leave memory unchanged and return an error.
//   - A table's schema never changes after creation (no ALTER TABLE yet).
type Catalog struct {
	bpm     *buffer.BufferPoolManager
	order   []string
	entries map[string]*tableInfo
}

type tableInfo struct {
	name        string
	firstPageID common.PageID
	schema      *types.Schema
	indexes     []*indexInfo
}

// indexInfo is one registered index. column names the INT column whose
// values are the B+ tree keys, so both the optimizer and the write path
// know what the tree on disk means. tree caches the opened B+ tree; it is
// never encoded into the catalog page.
type indexInfo struct {
	name       string
	column     string
	metaPageID common.PageID
	tree       *index.BPlusTree
}

// Open loads the catalog of an existing database file, or formats page 0 of
// a brand-new file. A file that already has pages but whose page 0 does not
// carry the catalog magic is rejected with ErrCorruptCatalog.
func Open(bpm *buffer.BufferPoolManager) (*Catalog, error) {
	c := &Catalog{
		bpm:     bpm,
		entries: make(map[string]*tableInfo),
	}

	if bpm.NumPages() == 0 {
		guard, err := bpm.NewPageGuarded()
		if err != nil {
			return nil, err
		}
		if guard.PageID() != catalogPageID {
			_ = guard.Release()
			return nil, fmt.Errorf("%w: fresh database allocated page %d as catalog page", ErrCorruptCatalog, guard.PageID())
		}
		info := encodeCatalog(nil)
		// A fresh page is zeroed by NewPage, so only the header is copied.
		copy(guard.Page().Data(), info)
		guard.MarkDirty()
		if err := guard.Release(); err != nil {
			return nil, err
		}
		return c, nil
	}

	guard, err := bpm.FetchPageGuarded(catalogPageID)
	if err != nil {
		return nil, err
	}
	infos, decodeErr := decodeCatalog(guard.Page().Data())
	if err := guard.Release(); err != nil {
		return nil, err
	}
	if decodeErr != nil {
		return nil, decodeErr
	}
	for _, info := range infos {
		c.order = append(c.order, info.name)
		c.entries[info.name] = info
	}
	return c, nil
}

// CreateTable allocates a heap for the new table and records its name,
// schema and first page on the catalog page. On any failure nothing is
// registered and the catalog page is left untouched.
func (c *Catalog) CreateTable(name string, schema *types.Schema) (*Table, error) {
	if name == "" {
		return nil, ErrInvalidTableName
	}
	if err := validateSchema(schema); err != nil {
		return nil, err
	}
	if _, exists := c.entries[name]; exists {
		return nil, fmt.Errorf("%w: %q", ErrTableExists, name)
	}

	// Reserve space for the new entry before touching the heap, so a full
	// catalog does not leak an empty heap page.
	probe := make([]*tableInfo, 0, len(c.order)+1)
	for _, n := range c.order {
		probe = append(probe, c.entries[n])
	}
	probe = append(probe, &tableInfo{name: name, schema: schema})
	if _, err := encodeCatalogChecked(probe); err != nil {
		return nil, err
	}

	heap, err := table.CreateHeap(c.bpm)
	if err != nil {
		return nil, err
	}
	info := &tableInfo{name: name, firstPageID: heap.FirstPageID(), schema: schema}
	c.entries[name] = info
	c.order = append(c.order, name)
	if err := c.persist(); err != nil {
		delete(c.entries, name)
		c.order = c.order[:len(c.order)-1]
		return nil, err
	}
	return &Table{name: name, schema: schema, heap: heap, cat: c, info: info}, nil
}

// OpenTable returns a handle for a registered table. The heap is reopened
// from the first page id stored on the catalog page; index trees are opened
// lazily the first time a write or a scan needs them.
func (c *Catalog) OpenTable(name string) (*Table, error) {
	info, ok := c.entries[name]
	if !ok {
		return nil, fmt.Errorf("%w: %q", ErrTableNotFound, name)
	}
	return &Table{
		name:   info.name,
		schema: info.schema,
		heap:   table.OpenHeap(c.bpm, info.firstPageID),
		cat:    c,
		info:   info,
	}, nil
}

// DropTable removes a table from the catalog. Its heap pages are not
// reclaimed yet because the disk manager has no free-page list; they stay
// allocated until a database is rebuilt.
func (c *Catalog) DropTable(name string) error {
	info, ok := c.entries[name]
	if !ok {
		return fmt.Errorf("%w: %q", ErrTableNotFound, name)
	}
	idx := -1
	for i, n := range c.order {
		if n == name {
			idx = i
			break
		}
	}
	delete(c.entries, name)
	c.order = append(c.order[:idx], c.order[idx+1:]...)
	if err := c.persist(); err != nil {
		// Roll back memory so it still matches page 0.
		c.entries[name] = info
		c.order = append(c.order, "")
		copy(c.order[idx+1:], c.order[idx:])
		c.order[idx] = name
		return err
	}
	return nil
}

// ListTables returns the table names in creation order.
func (c *Catalog) ListTables() []string {
	out := make([]string, len(c.order))
	copy(out, c.order)
	return out
}

// HasTable reports whether name is registered.
func (c *Catalog) HasTable(name string) bool {
	_, ok := c.entries[name]
	return ok
}

func validateSchema(schema *types.Schema) error {
	if schema == nil || schema.ColumnCount() == 0 {
		return fmt.Errorf("%w: schema must have at least one column", ErrInvalidSchema)
	}
	seen := make(map[string]struct{}, schema.ColumnCount())
	for i := 0; i < schema.ColumnCount(); i++ {
		col := schema.ColumnAt(i)
		if col.Name == "" {
			return fmt.Errorf("%w: column %d has an empty name", ErrInvalidSchema, i)
		}
		if _, dup := seen[col.Name]; dup {
			return fmt.Errorf("%w: duplicate column %q", ErrInvalidSchema, col.Name)
		}
		seen[col.Name] = struct{}{}
	}
	return nil
}

// persist rewrites page 0 from memory.
func (c *Catalog) persist() error {
	infos := make([]*tableInfo, 0, len(c.order))
	for _, n := range c.order {
		infos = append(infos, c.entries[n])
	}
	image, err := encodeCatalogChecked(infos)
	if err != nil {
		return err
	}
	guard, err := c.bpm.FetchPageGuarded(catalogPageID)
	if err != nil {
		return err
	}
	copy(guard.Page().Data(), image)
	guard.MarkDirty()
	return guard.Release()
}

func encodeCatalogChecked(infos []*tableInfo) ([]byte, error) {
	image := encodeCatalog(infos)
	if len(image) > common.PageSize {
		return nil, fmt.Errorf("%w: %d tables need %d bytes, page holds %d",
			ErrCatalogFull, len(infos), len(image), common.PageSize)
	}
	return image, nil
}

// encodeCatalog builds the catalog image: a 24-byte header followed by the
// entries. The result is not clipped to one page; encodeCatalogChecked is
// what rejects an image that no longer fits.
func encodeCatalog(infos []*tableInfo) []byte {
	image := make([]byte, catalogHeaderSz, 256)
	copy(image[0:8], catalogMagic)
	binary.LittleEndian.PutUint32(image[8:12], catalogVersion)
	binary.LittleEndian.PutUint32(image[12:16], uint32(len(infos)))

	appendU32 := func(v uint32) {
		image = binary.LittleEndian.AppendUint32(image, v)
	}
	for _, info := range infos {
		name := []byte(info.name)
		var schemaBytes []byte
		if info.schema != nil {
			schemaBytes = types.EncodeSchema(info.schema)
		}
		payloadLen := 4 + len(name) + 4 + 4 + len(schemaBytes) + 4
		for _, idx := range info.indexes {
			payloadLen += 4 + len(idx.name) + 4 + len(idx.column) + 4
		}
		appendU32(uint32(payloadLen))
		appendU32(uint32(len(name)))
		image = append(image, name...)
		appendU32(uint32(int32(info.firstPageID)))
		appendU32(uint32(len(schemaBytes)))
		image = append(image, schemaBytes...)
		appendU32(uint32(len(info.indexes)))
		for _, idx := range info.indexes {
			appendU32(uint32(len(idx.name)))
			image = append(image, idx.name...)
			appendU32(uint32(len(idx.column)))
			image = append(image, idx.column...)
			appendU32(uint32(int32(idx.metaPageID)))
		}
	}
	binary.LittleEndian.PutUint32(image[16:20], uint32(len(image)-catalogHeaderSz))
	return image
}

func decodeCatalog(data []byte) ([]*tableInfo, error) {
	if len(data) != common.PageSize {
		return nil, fmt.Errorf("%w: page has %d bytes", ErrCorruptCatalog, len(data))
	}
	if string(data[0:8]) != catalogMagic {
		return nil, fmt.Errorf("%w: bad magic %q", ErrCorruptCatalog, string(data[0:8]))
	}
	if version := binary.LittleEndian.Uint32(data[8:12]); version != catalogVersion {
		return nil, fmt.Errorf("%w: unsupported version %d", ErrCorruptCatalog, version)
	}
	numTables := int(binary.LittleEndian.Uint32(data[12:16]))
	dataLen := int(binary.LittleEndian.Uint32(data[16:20]))
	if dataLen < 0 || catalogHeaderSz+dataLen > common.PageSize {
		return nil, fmt.Errorf("%w: dataLen %d out of range", ErrCorruptCatalog, dataLen)
	}
	end := catalogHeaderSz + dataLen
	pos := catalogHeaderSz
	infos := make([]*tableInfo, 0, numTables)
	seen := make(map[string]struct{}, numTables)
	for i := 0; i < numTables; i++ {
		if end-pos < 4 {
			return nil, fmt.Errorf("%w: entry %d length missing at offset %d", ErrCorruptCatalog, i, pos)
		}
		payloadLen := int(binary.LittleEndian.Uint32(data[pos : pos+4]))
		pos += 4
		if payloadLen < 0 || end-pos < payloadLen {
			return nil, fmt.Errorf("%w: entry %d payload length %d exceeds remaining %d bytes", ErrCorruptCatalog, i, payloadLen, end-pos)
		}
		payload := data[pos : pos+payloadLen]
		pos += payloadLen

		info, err := decodeEntry(payload)
		if err != nil {
			return nil, fmt.Errorf("%w: entry %d: %v", ErrCorruptCatalog, i, err)
		}
		if _, dup := seen[info.name]; dup {
			return nil, fmt.Errorf("%w: duplicate table name %q", ErrCorruptCatalog, info.name)
		}
		seen[info.name] = struct{}{}
		infos = append(infos, info)
	}
	if pos != end {
		return nil, fmt.Errorf("%w: %d unused bytes inside the catalog data area", ErrCorruptCatalog, end-pos)
	}
	return infos, nil
}

func decodeEntry(payload []byte) (*tableInfo, error) {
	pos := 0
	remaining := func(n int) bool { return n >= 0 && len(payload)-pos >= n }
	if !remaining(4) {
		return nil, errors.New("table name length missing")
	}
	nameLen := int(binary.LittleEndian.Uint32(payload[pos : pos+4]))
	pos += 4
	if nameLen <= 0 || !remaining(nameLen) {
		return nil, fmt.Errorf("table name length %d is invalid", nameLen)
	}
	name := string(payload[pos : pos+nameLen])
	pos += nameLen
	if !remaining(8) {
		return nil, fmt.Errorf("table %q: firstPageID/schemaLen missing", name)
	}
	firstPageID := common.PageID(int32(binary.LittleEndian.Uint32(payload[pos : pos+4])))
	pos += 4
	schemaLen := int(binary.LittleEndian.Uint32(payload[pos : pos+4]))
	pos += 4
	if schemaLen <= 0 || !remaining(schemaLen) {
		return nil, fmt.Errorf("table %q: schema length %d is invalid", name, schemaLen)
	}
	schema, err := types.DecodeSchema(payload[pos : pos+schemaLen])
	if err != nil {
		return nil, fmt.Errorf("table %q: %w", name, err)
	}
	pos += schemaLen
	if !remaining(4) {
		return nil, fmt.Errorf("table %q: index count missing", name)
	}
	numIndexes := int(binary.LittleEndian.Uint32(payload[pos : pos+4]))
	pos += 4
	var indexes []*indexInfo
	idxSeen := make(map[string]struct{}, numIndexes)
	colSeen := make(map[string]struct{}, numIndexes)
	for i := 0; i < numIndexes; i++ {
		idx, consumed, err := decodeIndexEntry(payload[pos:])
		if err != nil {
			return nil, fmt.Errorf("table %q index %d: %w", name, i, err)
		}
		if _, dup := idxSeen[idx.name]; dup {
			return nil, fmt.Errorf("table %q: duplicate index name %q", name, idx.name)
		}
		idxSeen[idx.name] = struct{}{}
		if _, dup := colSeen[idx.column]; dup {
			return nil, fmt.Errorf("table %q: column %q is indexed twice", name, idx.column)
		}
		colSeen[idx.column] = struct{}{}
		colIdx, ok := schema.IndexOf(idx.column)
		if !ok || schema.ColumnAt(colIdx).Type != types.TypeInt {
			return nil, fmt.Errorf("table %q: index %q references invalid column %q", name, idx.name, idx.column)
		}
		pos += consumed
		indexes = append(indexes, idx)
	}
	if pos != len(payload) {
		return nil, fmt.Errorf("table %q: %d trailing bytes in entry", name, len(payload)-pos)
	}
	if firstPageID == common.InvalidPageID || firstPageID < 0 {
		return nil, fmt.Errorf("table %q: invalid first page id %d", name, firstPageID)
	}
	return &tableInfo{name: name, firstPageID: firstPageID, schema: schema, indexes: indexes}, nil
}

// decodeIndexEntry parses one index entry: nameLen, name, colLen, column,
// metaPageID. It returns the entry and the number of bytes consumed so the
// caller can advance through a concatenated index section.
func decodeIndexEntry(payload []byte) (*indexInfo, int, error) {
	pos := 0
	remaining := func(n int) bool { return n >= 0 && len(payload)-pos >= n }
	if !remaining(4) {
		return nil, 0, errors.New("index name length missing")
	}
	nameLen := int(binary.LittleEndian.Uint32(payload[pos : pos+4]))
	pos += 4
	if nameLen <= 0 || !remaining(nameLen) {
		return nil, 0, fmt.Errorf("index name length %d is invalid", nameLen)
	}
	name := string(payload[pos : pos+nameLen])
	pos += nameLen
	if !remaining(4) {
		return nil, 0, fmt.Errorf("index %q: column name length missing", name)
	}
	colLen := int(binary.LittleEndian.Uint32(payload[pos : pos+4]))
	pos += 4
	if colLen <= 0 || !remaining(colLen) {
		return nil, 0, fmt.Errorf("index %q: column name length %d is invalid", name, colLen)
	}
	column := string(payload[pos : pos+colLen])
	pos += colLen
	if !remaining(4) {
		return nil, 0, fmt.Errorf("index %q: meta page id missing", name)
	}
	metaPageID := common.PageID(int32(binary.LittleEndian.Uint32(payload[pos : pos+4])))
	pos += 4
	if metaPageID == common.InvalidPageID || metaPageID < 0 {
		return nil, 0, fmt.Errorf("index %q: invalid meta page id %d", name, metaPageID)
	}
	return &indexInfo{name: name, column: column, metaPageID: metaPageID}, pos, nil
}
