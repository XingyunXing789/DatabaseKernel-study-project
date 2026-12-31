// Package index implements a disk-backed B+ tree: fixed-size leaf and
// internal pages linked through the buffer pool, mapping int64 keys to
// table RIDs. Leaves form a doubly linked list so range scans read pages
// sequentially.
//
// Only the tree's meta page id is needed to reopen it: the meta page stores
// the current root page id, which changes when the root splits or collapses.
package index

import (
	"encoding/binary"

	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/common"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/storage"
)

// Page layout (little-endian):
//
//	0   pageType   1 byte: 1 = leaf, 2 = internal
//	4   numKeys    int32: number of entries stored in this page
//	8   link1      int32: leaf -> next leaf page id; internal -> leftmost child
//	12  link2      int32: leaf -> previous leaf page id; internal -> reserved
//	16  entry[0]
//	32  entry[1] ...
//
// Leaf entry (16 bytes):     key int64 | RID pageID int32 | RID slotNum uint32
// Internal entry (16 bytes): key int64 | child page id int32 | padding 4 bytes
//
// Semantics of an internal node with n keys:
//
//	children: c0 = leftmost, c1 = entry[0].child, ..., cn = entry[n-1].child
//	key[i] is the smallest key in the subtree of c(i+1), so
//	c0 holds keys < key[0], and c(i+1) holds keys in [key[i], key[i+1]).
const (
	pageTypeLeaf     byte = 1
	pageTypeInternal byte = 2

	nodeHeaderSize = 16
	entrySize      = 16

	// maxKeys is the capacity of one page (leaf entries or internal keys).
	maxKeys = (common.PageSize - nodeHeaderSize) / entrySize // 255
	// minKeys is the minimum for a non-root page. 127 means an internal
	// node has at least 128 children, which keeps the tree shallow.
	minKeys = maxKeys / 2 // 127

	offNodeType  = 0
	offNumKeys   = 4
	offNodeLink1 = 8
	offNodeLink2 = 12
)

// node is a typed view over a 4KB page. Like storage.TablePage it owns no
// memory: every setter writes straight into the page bytes, so the caller
// must mark the frame dirty through its PageGuard.
type node struct {
	page *storage.Page
}

func entryPos(i int) int { return nodeHeaderSize + i*entrySize }

func (n node) data() []byte { return n.page.Data() }

func (n node) typ() byte        { return n.data()[offNodeType] }
func (n node) setType(t byte)   { n.data()[offNodeType] = t }
func (n node) numKeys() int     { return int(readI32(n.data(), offNumKeys)) }
func (n node) setNumKeys(k int) { writeI32(n.data(), offNumKeys, int32(k)) }

// Leaf links.
func (n node) leafNext() common.PageID { return common.PageID(readI32(n.data(), offNodeLink1)) }
func (n node) leafPrev() common.PageID { return common.PageID(readI32(n.data(), offNodeLink2)) }
func (n node) setLeafNext(id common.PageID) {
	writeI32(n.data(), offNodeLink1, int32(id))
}
func (n node) setLeafPrev(id common.PageID) {
	writeI32(n.data(), offNodeLink2, int32(id))
}

// Internal leftmost child.
func (n node) leftmost() common.PageID { return common.PageID(readI32(n.data(), offNodeLink1)) }
func (n node) setLeftmost(id common.PageID) {
	writeI32(n.data(), offNodeLink1, int32(id))
}

// Leaf accessors.
func (n node) leafKey(i int) int64 {
	return int64(binary.LittleEndian.Uint64(n.data()[entryPos(i):]))
}

func (n node) leafRID(i int) common.RID {
	pos := entryPos(i)
	data := n.data()
	return common.RID{
		PageID:  common.PageID(readI32(data, pos+8)),
		SlotNum: binary.LittleEndian.Uint32(data[pos+12:]),
	}
}

func writeLeafAt(data []byte, i int, key int64, rid common.RID) {
	pos := entryPos(i)
	binary.LittleEndian.PutUint64(data[pos:], uint64(key))
	writeI32(data, pos+8, int32(rid.PageID))
	binary.LittleEndian.PutUint32(data[pos+12:], rid.SlotNum)
}

func (n node) leafInsertAt(i int, key int64, rid common.RID) {
	data := n.data()
	count := n.numKeys()
	copy(data[entryPos(i+1):entryPos(count+1)], data[entryPos(i):entryPos(count)])
	writeLeafAt(data, i, key, rid)
	n.setNumKeys(count + 1)
}

func (n node) leafRemoveAt(i int) {
	data := n.data()
	count := n.numKeys()
	copy(data[entryPos(i):entryPos(count-1)], data[entryPos(i+1):entryPos(count)])
	n.setNumKeys(count - 1)
}

// leafSearch returns the first index whose key is >= key, and whether that
// entry is an exact match.
func (n node) leafSearch(key int64) (int, bool) {
	lo, hi := 0, n.numKeys()
	for lo < hi {
		mid := (lo + hi) / 2
		if n.leafKey(mid) < key {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	if lo < n.numKeys() && n.leafKey(lo) == key {
		return lo, true
	}
	return lo, false
}

func (n node) leafEntries() ([]int64, []common.RID) {
	count := n.numKeys()
	keys := make([]int64, count)
	rids := make([]common.RID, count)
	for i := 0; i < count; i++ {
		keys[i] = n.leafKey(i)
		rids[i] = n.leafRID(i)
	}
	return keys, rids
}

func (n node) writeLeafEntries(keys []int64, rids []common.RID) {
	for i := range keys {
		writeLeafAt(n.data(), i, keys[i], rids[i])
	}
	n.setNumKeys(len(keys))
}

// Internal accessors.
func (n node) internalKey(i int) int64 {
	return int64(binary.LittleEndian.Uint64(n.data()[entryPos(i):]))
}

func (n node) internalChild(i int) common.PageID {
	return common.PageID(readI32(n.data(), entryPos(i)+8))
}

func writeInternalAt(data []byte, i int, key int64, child common.PageID) {
	pos := entryPos(i)
	binary.LittleEndian.PutUint64(data[pos:], uint64(key))
	writeI32(data, pos+8, int32(child))
	writeI32(data, pos+12, 0)
}

func (n node) internalInsertAt(i int, key int64, child common.PageID) {
	data := n.data()
	count := n.numKeys()
	copy(data[entryPos(i+1):entryPos(count+1)], data[entryPos(i):entryPos(count)])
	writeInternalAt(data, i, key, child)
	n.setNumKeys(count + 1)
}

func (n node) internalRemoveAt(i int) {
	data := n.data()
	count := n.numKeys()
	copy(data[entryPos(i):entryPos(count-1)], data[entryPos(i+1):entryPos(count)])
	n.setNumKeys(count - 1)
}

func (n node) setInternalKey(i int, key int64) {
	pos := entryPos(i)
	binary.LittleEndian.PutUint64(n.data()[pos:], uint64(key))
}

// childIndex returns which child to follow for key: the first i with
// key < key[i], or numKeys when key is >= every separator.
func (n node) childIndex(key int64) int {
	lo, hi := 0, n.numKeys()
	for lo < hi {
		mid := (lo + hi) / 2
		if key < n.internalKey(mid) {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	return lo
}

// childAt returns child i, where child 0 is the leftmost child.
func (n node) childAt(i int) common.PageID {
	if i == 0 {
		return n.leftmost()
	}
	return n.internalChild(i - 1)
}

func (n node) setChildAt(i int, id common.PageID) {
	if i == 0 {
		n.setLeftmost(id)
		return
	}
	writeInternalAt(n.data(), i-1, n.internalKey(i-1), id)
}

func (n node) internalEntries() ([]int64, []common.PageID) {
	count := n.numKeys()
	keys := make([]int64, count)
	children := make([]common.PageID, count+1)
	children[0] = n.leftmost()
	for i := 0; i < count; i++ {
		keys[i] = n.internalKey(i)
		children[i+1] = n.internalChild(i)
	}
	return keys, children
}

func (n node) writeInternalEntries(keys []int64, children []common.PageID) {
	n.setLeftmost(children[0])
	for i := range keys {
		writeInternalAt(n.data(), i, keys[i], children[i+1])
	}
	n.setNumKeys(len(keys))
}

// formatLeaf resets p into an empty leaf with no sibling links.
func formatLeaf(p *storage.Page) node {
	p.Reset()
	n := node{p}
	n.setType(pageTypeLeaf)
	n.setNumKeys(0)
	n.setLeafNext(common.InvalidPageID)
	n.setLeafPrev(common.InvalidPageID)
	return n
}

// formatInternal resets p into an empty internal page.
func formatInternal(p *storage.Page) node {
	p.Reset()
	n := node{p}
	n.setType(pageTypeInternal)
	n.setNumKeys(0)
	n.setLeftmost(common.InvalidPageID)
	return n
}

func readI32(data []byte, off int) int32 {
	return int32(binary.LittleEndian.Uint32(data[off:]))
}

func writeI32(data []byte, off int, v int32) {
	binary.LittleEndian.PutUint32(data[off:], uint32(v))
}

func insertKeyAt(s []int64, i int, v int64) []int64 {
	s = append(s, 0)
	copy(s[i+1:], s[i:])
	s[i] = v
	return s
}

func insertRIDAt(s []common.RID, i int, v common.RID) []common.RID {
	s = append(s, common.RID{})
	copy(s[i+1:], s[i:])
	s[i] = v
	return s
}

func insertPageAt(s []common.PageID, i int, v common.PageID) []common.PageID {
	s = append(s, 0)
	copy(s[i+1:], s[i:])
	s[i] = v
	return s
}
