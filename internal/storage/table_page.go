package storage

import (
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/common"
)

// Slotted table page layout (all integers little-endian, 4 bytes unless noted):
//
//	offset 0   nextPageID   page that continues this table's page chain (-1 = none)
//	offset 4   numSlots     number of slot directory entries ever appended
//	offset 8   tupleCount   number of live (non-deleted) tuples
//	offset 12  freeSpacePtr start of the tuple data area; free space lies between
//	                        the end of the slot directory and freeSpacePtr
//	offset 16  reserved     kept at zero for now
//	offset 20  slot[0]      {offset, size}: 8 bytes, grows upward from offset 20
//	offset 28  slot[1]      ...
//	...        free space
//	...        tuple bytes  grow downward from the end of the page
//
// A deleted tuple keeps its slot and is marked by size == -1 (a tombstone).
// Its bytes are reclaimed when Compact repacks the data area.
const (
	tablePageHeaderSize = 20
	tableSlotSize       = 8

	offNextPageID   = 0
	offNumSlots     = 4
	offTupleCount   = 8
	offFreeSpacePtr = 12
	offReserved     = 16

	// deletedSlot marks a slot whose tuple was deleted.
	deletedSlot = -1
)

// MaxRecordSize is the largest record that fits in an empty table page:
// the header, one slot entry and the record itself must fit in one page.
const MaxRecordSize = common.PageSize - tablePageHeaderSize - tableSlotSize

// ErrNotTablePage means a page was passed to OpenTablePage without ever
// having been formatted by FormatTablePage (for example an all-zero page).
var ErrNotTablePage = errors.New("storage: page is not a formatted table page")

// TablePage interprets a 4KB Page as a slotted page holding variable-length
// tuples. The Page owns the bytes; TablePage is a stateless view over them,
// so changes are visible in the buffer pool frame and are persisted when the
// caller marks that frame dirty.
//
// Contract:
//   - Every live tuple owns exactly one slot; the slot records where its
//     bytes start and how long they are.
//   - Tuples never overlap and always lie inside [tablePageHeaderSize, PageSize).
//   - numSlots never shrinks, so a slot index is a stable identity inside
//     the page; a deleted slot stays reserved as a tombstone.
//   - tupleCount always equals the number of slots whose size is not -1.
type TablePage struct {
	page *Page
}

// FormatTablePage turns p into an empty table page: all bytes are zeroed and
// the header is initialized. The page must not hold data yet.
func FormatTablePage(p *Page) *TablePage {
	p.Reset()
	data := p.Data()
	writeI32(data, offNextPageID, int32(common.InvalidPageID))
	writeI32(data, offFreeSpacePtr, int32(common.PageSize))
	return &TablePage{page: p}
}

// OpenTablePage wraps a page that was formatted earlier and checks that its
// header is internally consistent. It returns ErrNotTablePage for a page
// that was never formatted (such as a freshly zeroed page).
func OpenTablePage(p *Page) (*TablePage, error) {
	data := p.Data()
	next := common.PageID(readI32(data, offNextPageID))
	numSlots := int(readI32(data, offNumSlots))
	tupleCount := int(readI32(data, offTupleCount))
	freePtr := int(readI32(data, offFreeSpacePtr))

	headerOK := freePtr >= tablePageHeaderSize && freePtr <= common.PageSize
	slotsOK := numSlots >= 0 && tablePageHeaderSize+numSlots*tableSlotSize <= freePtr
	countOK := tupleCount >= 0 && tupleCount <= numSlots
	nextOK := next == common.InvalidPageID || next >= 0
	if !headerOK || !slotsOK || !countOK || !nextOK {
		return nil, fmt.Errorf("%w: next=%d slots=%d tuples=%d freePtr=%d",
			ErrNotTablePage, next, numSlots, tupleCount, freePtr)
	}
	return &TablePage{page: p}, nil
}

// NextPageID returns the page that continues the page chain.
func (tp *TablePage) NextPageID() common.PageID {
	return common.PageID(readI32(tp.page.Data(), offNextPageID))
}

// SetNextPageID links this page to the next page in the chain.
func (tp *TablePage) SetNextPageID(id common.PageID) {
	writeI32(tp.page.Data(), offNextPageID, int32(id))
}

// NumSlots returns how many slots the directory holds, including tombstones.
func (tp *TablePage) NumSlots() int {
	return int(readI32(tp.page.Data(), offNumSlots))
}

// TupleCount returns how many live tuples the page holds.
func (tp *TablePage) TupleCount() int {
	return int(readI32(tp.page.Data(), offTupleCount))
}

// FreeSpace returns the number of contiguous free bytes between the slot
// directory and the tuple data area. A new slot entry is not included.
func (tp *TablePage) FreeSpace() int {
	data := tp.page.Data()
	numSlots := int(readI32(data, offNumSlots))
	return int(readI32(data, offFreeSpacePtr)) - (tablePageHeaderSize + numSlots*tableSlotSize)
}

// TotalFreeSpace returns all reusable space, including bytes held by
// tombstones. This is how much space Compact can make contiguous.
func (tp *TablePage) TotalFreeSpace() int {
	data := tp.page.Data()
	numSlots := int(readI32(data, offNumSlots))
	live := 0
	for i := 0; i < numSlots; i++ {
		_, size := readSlot(data, i)
		if size > 0 {
			live += int(size)
		}
	}
	return common.PageSize - tablePageHeaderSize - numSlots*tableSlotSize - live
}

// InsertTuple appends a record at the next slot index and returns that slot.
// If the contiguous free space is too small it compacts the page first; it
// returns false only when the record cannot fit even in a compacted page.
func (tp *TablePage) InsertTuple(record []byte) (uint32, bool) {
	data := tp.page.Data()
	if len(record) > MaxRecordSize {
		return 0, false
	}

	numSlots := int(readI32(data, offNumSlots))
	freePtr := int(readI32(data, offFreeSpacePtr))
	needed := len(record) + tableSlotSize // record bytes plus the new slot entry
	if freePtr-(tablePageHeaderSize+numSlots*tableSlotSize) < needed {
		tp.Compact()
		numSlots = int(readI32(data, offNumSlots))
		freePtr = int(readI32(data, offFreeSpacePtr))
		if freePtr-(tablePageHeaderSize+numSlots*tableSlotSize) < needed {
			return 0, false
		}
	}

	offset := freePtr - len(record)
	copy(data[offset:freePtr], record)
	writeSlot(data, numSlots, int32(offset), int32(len(record)))
	writeI32(data, offNumSlots, int32(numSlots+1))
	writeI32(data, offTupleCount, readI32(data, offTupleCount)+1)
	writeI32(data, offFreeSpacePtr, int32(offset))
	return uint32(numSlots), true
}

// GetTuple returns a copy of the record stored in slotNum. It returns false
// when the slot is out of range, was deleted, or its bounds are corrupted.
func (tp *TablePage) GetTuple(slotNum uint32) ([]byte, bool) {
	data := tp.page.Data()
	numSlots := int(readI32(data, offNumSlots))
	if int(slotNum) >= numSlots {
		return nil, false
	}
	offset, size := readSlot(data, int(slotNum))
	if size < 0 || offset < 0 || int(offset)+int(size) > common.PageSize {
		return nil, false
	}
	out := make([]byte, size)
	copy(out, data[offset:offset+size])
	return out, true
}

// UpdateTuple overwrites the record in slotNum in place when the new record
// is not longer than the old one. It returns false for a missing slot or
// when the record grew; the caller must then delete and re-insert the tuple.
func (tp *TablePage) UpdateTuple(slotNum uint32, record []byte) bool {
	data := tp.page.Data()
	numSlots := int(readI32(data, offNumSlots))
	if int(slotNum) >= numSlots {
		return false
	}
	offset, size := readSlot(data, int(slotNum))
	if size < 0 {
		return false
	}
	if len(record) > int(size) {
		return false
	}
	copy(data[offset:offset+int32(len(record))], record)
	writeSlot(data, int(slotNum), offset, int32(len(record)))
	return true
}

// DeleteTuple marks slotNum as a tombstone. The bytes stay in the page until
// the next Compact. It returns false if the slot is out of range or already
// deleted.
func (tp *TablePage) DeleteTuple(slotNum uint32) bool {
	data := tp.page.Data()
	numSlots := int(readI32(data, offNumSlots))
	if int(slotNum) >= numSlots {
		return false
	}
	_, size := readSlot(data, int(slotNum))
	if size < 0 {
		return false
	}
	writeSlot(data, int(slotNum), deletedSlot, deletedSlot)
	writeI32(data, offTupleCount, readI32(data, offTupleCount)-1)
	return true
}

// Compact repacks all live tuples towards the end of the page, removes the
// holes left by tombstones and updates every slot offset. Deleted slots stay
// as tombstones. Tuple contents and slot indices are preserved.
func (tp *TablePage) Compact() {
	data := tp.page.Data()
	numSlots := int(readI32(data, offNumSlots))

	tmp := make([]byte, common.PageSize)
	copy(tmp[:tablePageHeaderSize], data[:tablePageHeaderSize])
	cursor := common.PageSize
	for i := 0; i < numSlots; i++ {
		offset, size := readSlot(data, i)
		if size < 0 {
			writeSlot(tmp, i, deletedSlot, deletedSlot)
			continue
		}
		cursor -= int(size)
		copy(tmp[cursor:cursor+int(size)], data[offset:offset+size])
		writeSlot(tmp, i, int32(cursor), size)
	}
	writeI32(tmp, offFreeSpacePtr, int32(cursor))
	copy(data, tmp)
}

func readI32(data []byte, off int) int32 {
	return int32(binary.LittleEndian.Uint32(data[off:]))
}

func writeI32(data []byte, off int, v int32) {
	binary.LittleEndian.PutUint32(data[off:], uint32(v))
}

func slotPos(slot int) int {
	return tablePageHeaderSize + slot*tableSlotSize
}

func readSlot(data []byte, slot int) (offset, size int32) {
	pos := slotPos(slot)
	return readI32(data, pos), readI32(data, pos+4)
}

func writeSlot(data []byte, slot int, offset, size int32) {
	pos := slotPos(slot)
	writeI32(data, pos, offset)
	writeI32(data, pos+4, size)
}
