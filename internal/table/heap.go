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
// firstPageID. The catalog remembers firstPageID across restarts.
//
// Contract:
//   - Every live record is reachable through exactly one RID, and Scan
//     visits every live record exactly once.
//   - The heap never pins two pages at the same time, so it works even with
//     a one-frame buffer pool.
//   - Insert appends to a page that has room; if none has room, a new page is
//     allocated and linked at the end of the chain.
//
// Insert cost:
//
//	Without deletes every page before tail is full, so an insert looks only
//	at tail (O(1) page visits). Deleting a tuple records its page in
//	freePages; later inserts try those pages first before touching tail.
//	Only OpenHeap has to walk the chain once, to rebuild the hints.
type Heap struct {
	bpm   *buffer.BufferPoolManager
	first common.PageID

	// tail is the last page of the chain; new pages are linked after it.
	tail common.PageID
	// tailKnown is false right after OpenHeap until the chain is walked once.
	tailKnown bool
	// freePages are pages that lost a tuple to Delete and may have room
	// again. It is a plain FIFO slice so behaviour is deterministic.
	freePages []common.PageID

	// insertPageVisits counts pages examined by InsertTuple. Tests use it to
	// prove that an append touches one page instead of walking the chain.
	insertPageVisits int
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
	return &Heap{
		bpm:       bpm,
		first:     first,
		tail:      first,
		tailKnown: true,
	}, nil
}

// OpenHeap opens an existing heap whose first page id was stored elsewhere
// (in the catalog). The tail and free-page hints are rebuilt lazily on the
// first insert, because pages may have holes left before the restart.
func OpenHeap(bpm *buffer.BufferPoolManager, firstPageID common.PageID) *Heap {
	return &Heap{bpm: bpm, first: firstPageID}
}

// FirstPageID returns the page id that identifies this heap.
func (h *Heap) FirstPageID() common.PageID {
	return h.first
}

// InsertPageVisits returns how many pages InsertTuple has examined so far.
func (h *Heap) InsertPageVisits() int {
	return h.insertPageVisits
}

// InsertTuple stores record and returns its RID.
func (h *Heap) InsertTuple(record []byte) (common.RID, error) {
	if len(record) > storage.MaxRecordSize {
		return common.InvalidRID, fmt.Errorf("%w: %d bytes, max %d",
			ErrRecordTooLarge, len(record), storage.MaxRecordSize)
	}
	if !h.tailKnown {
		if err := h.rebuildHints(); err != nil {
			return common.InvalidRID, err
		}
	}

	// 1. Pages that lost tuples to Delete may have room again. Try them
	//    first so the heap reuses existing space before growing the file.
	for len(h.freePages) > 0 {
		pageID := h.freePages[0]
		guard, err := h.bpm.FetchPageGuarded(pageID)
		if err != nil {
			return common.InvalidRID, err
		}
		h.insertPageVisits++
		tp, err := storage.OpenTablePage(guard.Page())
		if err != nil {
			_ = guard.Release()
			return common.InvalidRID, err
		}
		if slot, ok := tp.InsertTuple(record); ok {
			h.freePages = h.freePages[1:]
			guard.MarkDirty()
			if err := guard.Release(); err != nil {
				return common.InvalidRID, err
			}
			return common.RID{PageID: pageID, SlotNum: slot}, nil
		}
		// The record does not fit even after compaction: the page is full
		// for this record, so stop treating it as a free-page hint.
		h.freePages = h.freePages[1:]
		if err := guard.Release(); err != nil {
			return common.InvalidRID, err
		}
	}

	// 2. Append at the tail: every page before tail is known to be full.
	tail := h.tail
	guard, err := h.bpm.FetchPageGuarded(tail)
	if err != nil {
		return common.InvalidRID, err
	}
	h.insertPageVisits++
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
		return common.RID{PageID: tail, SlotNum: slot}, nil
	}
	// Release the tail before allocating, so only one page is pinned at a time.
	if err := guard.Release(); err != nil {
		return common.InvalidRID, err
	}

	// 3. Tail is full: allocate a new page, fill it, then link it after the
	//    old tail. The two pages are never pinned together.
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

	lastGuard, err := h.bpm.FetchPageGuarded(tail)
	if err != nil {
		return common.InvalidRID, err
	}
	h.insertPageVisits++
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
	h.tail = newPageID
	return common.RID{PageID: newPageID, SlotNum: slot}, nil
}

// rebuildHints walks the chain once after OpenHeap: it finds the tail page
// and collects every page that has reusable space (deleted tuples or plain
// free space), so later inserts do not have to scan the chain again.
func (h *Heap) rebuildHints() error {
	pageID := h.first
	for {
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
		// A new tuple needs at least one data byte plus an 8-byte slot entry.
		if tp.TotalFreeSpace() >= 9 {
			h.addFreePage(pageID)
		}
		if err := guard.Release(); err != nil {
			return err
		}
		if next == common.InvalidPageID {
			h.tail = pageID
			h.tailKnown = true
			return nil
		}
		pageID = next
	}
}

func (h *Heap) addFreePage(pageID common.PageID) {
	for _, id := range h.freePages {
		if id == pageID {
			return
		}
	}
	h.freePages = append(h.freePages, pageID)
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
// its space is reclaimed on the next compaction of that page. The page is
// remembered as a free-page hint so a later insert can reuse the hole.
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
	if err := guard.Release(); err != nil {
		return err
	}
	h.addFreePage(rid.PageID)
	return nil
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

// HeapIterator walks a heap lazily: every Next call returns at most one
// record and pins at most one page at a time. This is what makes the
// pull-based (Volcano) execution model possible: an operator asks the scan
// for the next record only when its parent asks it.
//
// Contract:
//   - Next returns (rid, record, true, nil) for each live record, in
//     page-chain order and then slot order, and (InvalidRID, nil, false,
//     nil) once exhausted. After exhaustion every call returns false again.
//   - Records are copied out of the page before it is released, so the
//     caller may keep or modify the byte slice safely.
//   - Deleting the record the iterator is currently visiting does not break
//     the iteration: slots never shift, deletion only turns a slot into a
//     tombstone.
type HeapIterator struct {
	h       *Heap
	pageID  common.PageID // next page to load
	curPage common.PageID // page the buffered entries came from
	entries []iterEntry
	pos     int
	done    bool
}

type iterEntry struct {
	slot   uint32
	record []byte
}

// Iter returns a fresh iterator positioned before the first live record.
func (h *Heap) Iter() *HeapIterator {
	return &HeapIterator{h: h, pageID: h.first}
}

// Next advances the iterator. See HeapIterator for the contract.
func (it *HeapIterator) Next() (common.RID, []byte, bool, error) {
	if it.done {
		return common.InvalidRID, nil, false, nil
	}
	for it.pos >= len(it.entries) {
		if it.pageID == common.InvalidPageID {
			it.done = true
			return common.InvalidRID, nil, false, nil
		}
		guard, err := it.h.bpm.FetchPageGuarded(it.pageID)
		if err != nil {
			return common.InvalidRID, nil, false, err
		}
		tp, err := storage.OpenTablePage(guard.Page())
		if err != nil {
			_ = guard.Release()
			return common.InvalidRID, nil, false, err
		}
		next := tp.NextPageID()
		numSlots := tp.NumSlots()
		it.entries = it.entries[:0]
		for slot := 0; slot < numSlots; slot++ {
			if record, ok := tp.GetTuple(uint32(slot)); ok {
				it.entries = append(it.entries, iterEntry{
					slot:   uint32(slot),
					record: append([]byte(nil), record...),
				})
			}
		}
		if err := guard.Release(); err != nil {
			return common.InvalidRID, nil, false, err
		}
		it.curPage = it.pageID
		it.pageID = next
		it.pos = 0
	}
	e := it.entries[it.pos]
	it.pos++
	return common.RID{PageID: it.curPage, SlotNum: e.slot}, e.record, true, nil
}

// Scan calls fn for every live record, in page-chain order and then slot
// order. Returning false from fn stops the scan early. Pages are released
// before fn runs, so fn may call back into the heap. For pull-based
// consumers (the executor) prefer Iter instead.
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
