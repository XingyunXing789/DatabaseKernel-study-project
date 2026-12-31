package common

import "fmt"

// RID (record id) locates exactly one tuple: the page that stores it and
// the slot index inside that page's slot directory.
//
// A RID is stable until the tuple is deleted or moved to another page;
// updating a tuple in place keeps its RID.
type RID struct {
	PageID  PageID
	SlotNum uint32
}

// InvalidRID is a sentinel meaning "no tuple".
var InvalidRID = RID{PageID: InvalidPageID}

// IsValid reports whether the RID can refer to a tuple.
func (r RID) IsValid() bool {
	return r.PageID != InvalidPageID
}

// String renders the RID as "(page, slot)".
func (r RID) String() string {
	return fmt.Sprintf("(%d, %d)", r.PageID, r.SlotNum)
}
