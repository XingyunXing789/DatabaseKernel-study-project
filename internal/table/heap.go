// Package table implements the table heap: a singly linked chain of slotted
// pages that stores a table's records across as many pages as needed. The
// heap reaches pages only through the buffer pool, so pinning, eviction and
// dirty write-back stay in one place.
package table

import (
	"errors"
	"fmt"

	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/buffer"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/common"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/storage"
)

var (
	// ErrTupleNotFound means the RID points at no live record.
	ErrTupleNotFound = errors.New("table: tuple not found")
	// ErrRecordTooLarge means the record cannot fit in one table page.
	ErrRecordTooLarge = errors.New("table: record does not fit in a table page")
)

// Heap is the physical table: a chain of slotted pages starting at
// firstPageID. The catalog will remember firstPageID across restarts.
//
// Contract:
//   - Every live record is reachable through exactly one RID, and Scan
//     visits every live record exactly once.
//   - The heap never pins two pages at the same time, so it works even with
//     a one-frame buffer pool.
//   - Insert appends to the first page with room; if none has room, a new
//     page is allocated and linked at the end of the chain.
type Heap struct {
	bpm   *buffer.BufferPoolManager
	first common.PageID
}

// CreateHeap allocates the first page of a brand-new heap.
func CreateHeap(bpm *buffer.BufferPoolManager) (*Heap, error) {
	guard, err := bpm.NewPageGuarded()
	if err != nil {
		return nil, err
	}
	storage.FormatTablePage(guard.Page())
	guard.MarkDirty()
	first := guard.PageID()
	if err := guard.Release(); err != nil {
		return nil, err
	}
	return &Heap{bpm: bpm, first: first}, nil
}

// OpenHeap opens an existing heap whose first page id was stored elsewhere
// (in the catalog, once that exists).
func OpenHeap(bpm *buffer.BufferPoolManager, firstPageID common.PageID) *Heap {
	return &Heap{bpm: bpm, first: firstPageID}
}

// FirstPageID returns the page id that identifies this heap.
func (h *Heap) FirstPageID() common.PageID {
	return h.first
}

// InsertTuple stores record and returns its RID.
func (h *Heap) InsertTuple(record []byte) (common.RID, error) {
	if len(record) > storage.MaxRecordSize {
		return common.InvalidRID, fmt.Errorf("%w: %d bytes, max %d",
			ErrRecordTooLarge, len(record), storage.MaxRecordSize)
	}

	// Walk the chain from the first page looking for room.
	pageID := h.first
	for {
		guard, err := h.bpm.FetchPageGuarded(pageID)
		if err != nil {
			return common.InvalidRID, err
		}
		tp, err := storage.OpenTablePage(guard.Page())
		if err != nil {
			_ = guard.Release()
			return common.InvalidRID, err
		}
		if slot, ok := tp.InsertTuple(record); ok {
			guard.MarkDirty()
			if err := guard.Release(); err != nil {
				return common.InvalidRID, err
			}
			return common.RID{PageID: pageID, SlotNum: slot}, nil
		}
		next := tp.NextPageID()
		if err := guard.Release(); err != nil {
			return common.InvalidRID, err
		}
		if next == common.InvalidPageID {
			break
		}
		pageID = next
	}

	// Every existing page is full: allocate a new page, fill it, then link
	// it from the old last page. The two pages are never pinned together.
	newGuard, err := h.bpm.NewPageGuarded()
	if err != nil {
		return common.InvalidRID, err
	}
	newPage := storage.FormatTablePage(newGuard.Page())
	slot, ok := newPage.InsertTuple(record)
	if !ok {
		_ = newGuard.Release()
		return common.InvalidRID, fmt.Errorf("%w: %d bytes", ErrRecordTooLarge, len(record))
	}
	newGuard.MarkDirty()
	newPageID := newGuard.PageID()
	if err := newGuard.Release(); err != nil {
		return common.InvalidRID, err
	}

	lastGuard, err := h.bpm.FetchPageGuarded(pageID)
	if err != nil {
		return common.InvalidRID, err
	}
	lastPage, err := storage.OpenTablePage(lastGuard.Page())
	if err != nil {
		_ = lastGuard.Release()
		return common.InvalidRID, err
	}
	lastPage.SetNextPageID(newPageID)
	lastGuard.MarkDirty()
	if err := lastGuard.Release(); err != nil {
		return common.InvalidRID, err
	}
	return common.RID{PageID: newPageID, SlotNum: slot}, nil
}

// GetTuple returns a copy of the record at rid.
func (h *Heap) GetTuple(rid common.RID) ([]byte, error) {
	if !rid.IsValid() {
		return nil, fmt.Errorf("%w: %s", ErrTupleNotFound, rid)
	}
	guard, err := h.bpm.FetchPageGuarded(rid.PageID)
	if err != nil {
		return nil, err
	}
	tp, err := storage.OpenTablePage(guard.Page())
	if err != nil {
		_ = guard.Release()
		return nil, err
	}
	record, ok := tp.GetTuple(rid.SlotNum)
	if err := guard.Release(); err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrTupleNotFound, rid)
	}
	return record, nil
}

// DeleteTuple removes the record at rid. The slot becomes a tombstone and
// its space is reclaimed on the next compaction of that page.
func (h *Heap) DeleteTuple(rid common.RID) error {
	if !rid.IsValid() {
		return fmt.Errorf("%w: %s", ErrTupleNotFound, rid)
	}
	guard, err := h.bpm.FetchPageGuarded(rid.PageID)
	if err != nil {
		return err
	}
	tp, err := storage.OpenTablePage(guard.Page())
	if err != nil {
		_ = guard.Release()
		return err
	}
	if !tp.DeleteTuple(rid.SlotNum) {
		_ = guard.Release()
		return fmt.Errorf("%w: %s", ErrTupleNotFound, rid)
	}
	guard.MarkDirty()
	return guard.Release()
}

// UpdateTuple replaces the record at rid. If the new record is not longer
// than the old one it is overwritten in place and the RID is returned
// unchanged. Otherwise the new version is inserted first and the old one is
// deleted afterwards, and the new RID is returned; a failed insert therefore
// never loses the original record.
func (h *Heap) UpdateTuple(rid common.RID, record []byte) (common.RID, error) {
	if !rid.IsValid() {
		return common.InvalidRID, fmt.Errorf("%w: %s", ErrTupleNotFound, rid)
	}
	guard, err := h.bpm.FetchPageGuarded(rid.PageID)
	if err != nil {
		return common.InvalidRID, err
	}
	tp, err := storage.OpenTablePage(guard.Page())
	if err != nil {
		_ = guard.Release()
		return common.InvalidRID, err
	}
	if tp.UpdateTuple(rid.SlotNum, record) {
		guard.MarkDirty()
		if err := guard.Release(); err != nil {
			return common.InvalidRID, err
		}
		return rid, nil
	}
	_, live := tp.GetTuple(rid.SlotNum)
	if err := guard.Release(); err != nil {
		return common.InvalidRID, err
	}
	if !live {
		return common.InvalidRID, fmt.Errorf("%w: %s", ErrTupleNotFound, rid)
	}

	newRID, err := h.InsertTuple(record)
	if err != nil {
		return common.InvalidRID, err
	}
	if err := h.DeleteTuple(rid); err != nil {
		return common.InvalidRID, err
	}
	return newRID, nil
}

// Scan calls fn for every live record, in page-chain order and then slot
// order. Returning false from fn stops the scan early. Pages are released
// before fn runs, so fn may call back into the heap.
func (h *Heap) Scan(fn func(rid common.RID, record []byte) bool) error {
	type entry struct {
		slot   uint32
		record []byte
	}

	pageID := h.first
	for pageID != common.InvalidPageID {
		guard, err := h.bpm.FetchPageGuarded(pageID)
		if err != nil {
			return err
		}
		tp, err := storage.OpenTablePage(guard.Page())
		if err != nil {
			_ = guard.Release()
			return err
		}
		next := tp.NextPageID()
		numSlots := tp.NumSlots()

		entries := make([]entry, 0, tp.TupleCount())
		for slot := 0; slot < numSlots; slot++ {
			if record, ok := tp.GetTuple(uint32(slot)); ok {
				entries = append(entries, entry{slot: uint32(slot), record: record})
			}
		}
		if err := guard.Release(); err != nil {
			return err
		}

		for _, e := range entries {
			if !fn(common.RID{PageID: pageID, SlotNum: e.slot}, e.record) {
				return nil
			}
		}
		pageID = next
	}
	return nil
}
