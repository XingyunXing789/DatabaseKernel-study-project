package index

import (
	"errors"
	"fmt"

	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/buffer"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/common"
)

var (
	// ErrDuplicateKey means Insert was called with a key already in the tree.
	ErrDuplicateKey = errors.New("index: duplicate key")
	// ErrKeyNotFound means Delete was called with a key not in the tree.
	ErrKeyNotFound = errors.New("index: key not found")
	// ErrInvalidRID means Insert was called with common.InvalidRID.
	ErrInvalidRID = errors.New("index: invalid RID")
	// ErrCorruptPage means a page reached through the tree is not a valid
	// leaf or internal node.
	ErrCorruptPage = errors.New("index: corrupt index page")
	// ErrCorruptMeta means the meta page is missing or damaged.
	ErrCorruptMeta = errors.New("index: corrupt meta page")
)

// Meta page layout (little-endian):
//
//	offset 0  magic       8 bytes "DBKIDX01"
//	offset 8  version     int32 (1)
//	offset 12 rootPageID  int32
const (
	metaMagic   = "DBKIDX01"
	metaVersion = 1
	metaOffVer  = 8
	metaOffRoot = 12
)

// BPlusTree is a disk-backed B+ tree mapping unique int64 keys to RIDs.
//
// Contract:
//   - Keys are unique; Insert of an existing key fails with ErrDuplicateKey.
//   - Every non-root page holds at least minKeys entries, except the root,
//     which may hold zero (an empty leaf) or as few keys as one split left.
//   - All leaves are on the same level, linked left-to-right; Scan visits
//     keys in ascending order and holds at most one pin at a time.
//   - The root page id lives on the meta page, so OpenBPlusTree with the
//     meta page id restores the exact tree after a restart.
//   - A handle caches the current root page id in memory, so one tree should
//     have one live writer handle (the catalog keeps the only handle for
//     each of its trees). A handle opened before another writer split the
//     root still points at the old root; reopen it to see the new root.
//   - Operations pin the pages on the root-to-leaf path (and a sibling while
//     rebalancing), so the buffer pool needs roughly 2*height+3 frames.
type BPlusTree struct {
	bpm        *buffer.BufferPoolManager
	metaPageID common.PageID
	rootID     common.PageID
}

// CreateBPlusTree allocates a meta page and an empty root leaf. The meta
// page id is the handle that identifies the tree forever after.
func CreateBPlusTree(bpm *buffer.BufferPoolManager) (*BPlusTree, error) {
	metaGuard, err := bpm.NewPageGuarded()
	if err != nil {
		return nil, err
	}
	rootGuard, err := bpm.NewPageGuarded()
	if err != nil {
		_ = metaGuard.Release()
		return nil, err
	}
	formatLeaf(rootGuard.Page())
	rootGuard.MarkDirty()
	rootID := rootGuard.PageID()
	if err := rootGuard.Release(); err != nil {
		_ = metaGuard.Release()
		return nil, err
	}

	data := metaGuard.Page().Data()
	copy(data[0:8], metaMagic)
	writeI32(data, metaOffVer, metaVersion)
	writeI32(data, metaOffRoot, int32(rootID))
	metaGuard.MarkDirty()
	metaID := metaGuard.PageID()
	if err := metaGuard.Release(); err != nil {
		return nil, err
	}
	return &BPlusTree{bpm: bpm, metaPageID: metaID, rootID: rootID}, nil
}

// OpenBPlusTree reopens a tree from its meta page and validates the root.
func OpenBPlusTree(bpm *buffer.BufferPoolManager, metaPageID common.PageID) (*BPlusTree, error) {
	guard, err := bpm.FetchPageGuarded(metaPageID)
	if err != nil {
		return nil, err
	}
	data := guard.Page().Data()
	if string(data[0:8]) != metaMagic {
		_ = guard.Release()
		return nil, fmt.Errorf("%w: page %d has bad magic %q", ErrCorruptMeta, metaPageID, string(data[0:8]))
	}
	if v := readI32(data, metaOffVer); v != metaVersion {
		_ = guard.Release()
		return nil, fmt.Errorf("%w: unsupported version %d", ErrCorruptMeta, v)
	}
	rootID := common.PageID(readI32(data, metaOffRoot))
	if err := guard.Release(); err != nil {
		return nil, err
	}
	if rootID == common.InvalidPageID || rootID == metaPageID {
		return nil, fmt.Errorf("%w: invalid root page %d", ErrCorruptMeta, rootID)
	}
	t := &BPlusTree{bpm: bpm, metaPageID: metaPageID, rootID: rootID}
	_, rootGuard, err := t.fetchNode(rootID)
	if err != nil {
		return nil, err
	}
	if err := rootGuard.Release(); err != nil {
		return nil, err
	}
	return t, nil
}

// MetaPageID returns the page that stores the tree's metadata.
func (t *BPlusTree) MetaPageID() common.PageID {
	return t.metaPageID
}

// RootPageID returns the current root page id.
func (t *BPlusTree) RootPageID() common.PageID {
	return t.rootID
}

// Height returns the number of levels from the root to the leaves.
func (t *BPlusTree) Height() (int, error) {
	height := 1
	pageID := t.rootID
	for {
		n, guard, err := t.fetchNode(pageID)
		if err != nil {
			return 0, err
		}
		isLeaf := n.typ() == pageTypeLeaf
		next := n.leftmost()
		if err := guard.Release(); err != nil {
			return 0, err
		}
		if isLeaf {
			return height, nil
		}
		pageID = next
		height++
	}
}

// fetchNode pins pageID and checks that it looks like a leaf or internal
// node. On error nothing stays pinned.
func (t *BPlusTree) fetchNode(pageID common.PageID) (node, *buffer.PageGuard, error) {
	guard, err := t.bpm.FetchPageGuarded(pageID)
	if err != nil {
		return node{}, nil, err
	}
	n := node{guard.Page()}
	if typ := n.typ(); typ != pageTypeLeaf && typ != pageTypeInternal {
		_ = guard.Release()
		return node{}, nil, fmt.Errorf("%w: page %d has type %d", ErrCorruptPage, pageID, typ)
	}
	if nk := n.numKeys(); nk < 0 || nk > maxKeys {
		_ = guard.Release()
		return node{}, nil, fmt.Errorf("%w: page %d holds %d keys (max %d)", ErrCorruptPage, pageID, nk, maxKeys)
	}
	return n, guard, nil
}

func (t *BPlusTree) setRoot(newRoot common.PageID) error {
	guard, err := t.bpm.FetchPageGuarded(t.metaPageID)
	if err != nil {
		return err
	}
	writeI32(guard.Page().Data(), metaOffRoot, int32(newRoot))
	guard.MarkDirty()
	if err := guard.Release(); err != nil {
		return err
	}
	t.rootID = newRoot
	return nil
}

// Get returns the RID stored under key. The boolean is false when the key is
// absent. Get holds at most one pin at a time.
func (t *BPlusTree) Get(key int64) (common.RID, bool, error) {
	pageID := t.rootID
	for {
		n, guard, err := t.fetchNode(pageID)
		if err != nil {
			return common.InvalidRID, false, err
		}
		if n.typ() == pageTypeLeaf {
			i, found := n.leafSearch(key)
			if !found {
				return common.InvalidRID, false, guard.Release()
			}
			rid := n.leafRID(i)
			if err := guard.Release(); err != nil {
				return common.InvalidRID, false, err
			}
			return rid, true, nil
		}
		child := n.childAt(n.childIndex(key))
		if err := guard.Release(); err != nil {
			return common.InvalidRID, false, err
		}
		pageID = child
	}
}

// Insert adds key -> rid. It fails with ErrDuplicateKey when key exists.
//
// Insert descends recursively keeping the path pinned. A leaf that overflows
// splits in half; the separator key and the new right page travel back up
// and are inserted into the parent, which may split in turn. When the root
// splits, a new internal root is allocated and written to the meta page.
func (t *BPlusTree) Insert(key int64, rid common.RID) error {
	if !rid.IsValid() {
		return ErrInvalidRID
	}
	sep, right, split, err := t.insertInto(t.rootID, key, rid)
	if err != nil {
		return err
	}
	if !split {
		return nil
	}
	newRootGuard, err := t.bpm.NewPageGuarded()
	if err != nil {
		return err
	}
	n := formatInternal(newRootGuard.Page())
	n.setLeftmost(t.rootID)
	n.internalInsertAt(0, sep, right)
	newRootGuard.MarkDirty()
	newRootID := newRootGuard.PageID()
	if err := newRootGuard.Release(); err != nil {
		return err
	}
	return t.setRoot(newRootID)
}

func (t *BPlusTree) insertInto(pageID common.PageID, key int64, rid common.RID) (sep int64, right common.PageID, split bool, err error) {
	n, guard, err := t.fetchNode(pageID)
	if err != nil {
		return 0, common.InvalidPageID, false, err
	}
	defer func() { _ = guard.Release() }()

	if n.typ() == pageTypeLeaf {
		i, found := n.leafSearch(key)
		if found {
			return 0, common.InvalidPageID, false, fmt.Errorf("%w: key %d", ErrDuplicateKey, key)
		}
		if n.numKeys() < maxKeys {
			n.leafInsertAt(i, key, rid)
			guard.MarkDirty()
			return 0, common.InvalidPageID, false, nil
		}

		// Leaf is full: split 256 entries into two halves of 128.
		keys, rids := n.leafEntries()
		keys = insertKeyAt(keys, i, key)
		rids = insertRIDAt(rids, i, rid)
		mid := len(keys) / 2

		newGuard, err := t.bpm.NewPageGuarded()
		if err != nil {
			return 0, common.InvalidPageID, false, err
		}
		rightNode := formatLeaf(newGuard.Page())
		rightID := newGuard.PageID()

		n.writeLeafEntries(keys[:mid], rids[:mid])
		rightNode.writeLeafEntries(keys[mid:], rids[mid:])

		// Splice the new leaf into the leaf list: left <-> right <-> oldNext.
		oldNext := n.leafNext()
		rightNode.setLeafPrev(pageID)
		rightNode.setLeafNext(oldNext)
		n.setLeafNext(rightID)
		guard.MarkDirty()
		newGuard.MarkDirty()
		if oldNext != common.InvalidPageID {
			nextNode, nextGuard, err := t.fetchNode(oldNext)
			if err != nil {
				_ = newGuard.Release()
				return 0, common.InvalidPageID, false, err
			}
			if nextNode.typ() != pageTypeLeaf {
				_ = nextGuard.Release()
				_ = newGuard.Release()
				return 0, common.InvalidPageID, false, fmt.Errorf("%w: leaf %d links to non-leaf %d", ErrCorruptPage, pageID, oldNext)
			}
			nextNode.setLeafPrev(rightID)
			nextGuard.MarkDirty()
			if err := nextGuard.Release(); err != nil {
				_ = newGuard.Release()
				return 0, common.InvalidPageID, false, err
			}
		}
		if err := newGuard.Release(); err != nil {
			return 0, common.InvalidPageID, false, err
		}
		// The smallest key of the right leaf becomes the separator.
		return keys[mid], rightID, true, nil
	}

	// Internal node: follow the child that covers key.
	ci := n.childIndex(key)
	childID := n.childAt(ci)
	childSep, childRight, childSplit, err := t.insertInto(childID, key, rid)
	if err != nil || !childSplit {
		return 0, common.InvalidPageID, false, err
	}

	if n.numKeys() < maxKeys {
		n.internalInsertAt(ci, childSep, childRight)
		guard.MarkDirty()
		return 0, common.InvalidPageID, false, nil
	}

	// Internal node is full: 256 keys and 257 children. The middle key moves
	// up to the parent; the two halves keep 128 and 127 keys.
	keys, children := n.internalEntries()
	keys = insertKeyAt(keys, ci, childSep)
	children = insertPageAt(children, ci+1, childRight)
	mid := len(keys) / 2
	promoted := keys[mid]

	newGuard, err := t.bpm.NewPageGuarded()
	if err != nil {
		return 0, common.InvalidPageID, false, err
	}
	rightNode := formatInternal(newGuard.Page())
	rightID := newGuard.PageID()

	n.writeInternalEntries(keys[:mid], children[:mid+1])
	rightNode.writeInternalEntries(keys[mid+1:], children[mid+1:])
	guard.MarkDirty()
	newGuard.MarkDirty()
	if err := newGuard.Release(); err != nil {
		return 0, common.InvalidPageID, false, err
	}
	return promoted, rightID, true, nil
}

// Delete removes key. It fails with ErrKeyNotFound when key is absent.
//
// A leaf that drops below minKeys borrows an entry from a sibling when the
// sibling can spare one, otherwise the two pages merge. The parent loses a
// separator in the merge case and may underflow in turn, all the way up to
// the root. A root internal node left with zero keys collapses into its only
// child; an empty root leaf is allowed.
func (t *BPlusTree) Delete(key int64) error {
	if _, err := t.deleteFrom(t.rootID, key); err != nil {
		return err
	}
	// Check the root unconditionally: the root is exempt from the minimum
	// fill, so deleteFrom does not flag it as underflowing, yet merging its
	// last two children leaves an internal root with zero keys.
	for {
		n, guard, err := t.fetchNode(t.rootID)
		if err != nil {
			return err
		}
		if n.typ() != pageTypeInternal || n.numKeys() > 0 {
			return guard.Release()
		}
		child := n.leftmost()
		if err := guard.Release(); err != nil {
			return err
		}
		if err := t.setRoot(child); err != nil {
			return err
		}
	}
}

func (t *BPlusTree) deleteFrom(pageID common.PageID, key int64) (bool, error) {
	n, guard, err := t.fetchNode(pageID)
	if err != nil {
		return false, err
	}
	defer func() { _ = guard.Release() }()

	if n.typ() == pageTypeLeaf {
		i, found := n.leafSearch(key)
		if !found {
			return false, fmt.Errorf("%w: key %d", ErrKeyNotFound, key)
		}
		n.leafRemoveAt(i)
		guard.MarkDirty()
		if pageID == t.rootID {
			return false, nil
		}
		return n.numKeys() < minKeys, nil
	}

	ci := n.childIndex(key)
	childID := n.childAt(ci)
	under, err := t.deleteFrom(childID, key)
	if err != nil || !under {
		return false, err
	}

	child, childGuard, err := t.fetchNode(childID)
	if err != nil {
		return false, err
	}
	if err := t.rebalanceChild(n, guard, ci, childID, child, childGuard); err != nil {
		_ = childGuard.Release()
		return false, err
	}
	if err := childGuard.Release(); err != nil {
		return false, err
	}
	guard.MarkDirty()
	return pageID != t.rootID && n.numKeys() < minKeys, nil
}

// rebalanceChild fixes a child at index ci that dropped below minKeys.
// childPageID is the child's own page id; the child page does not store it,
// and merging a leaf with its right sibling needs it for the prev pointer.
func (t *BPlusTree) rebalanceChild(parent node, parentGuard *buffer.PageGuard, ci int, childPageID common.PageID, child node, childGuard *buffer.PageGuard) error {
	if child.typ() == pageTypeLeaf {
		return t.rebalanceLeaf(parent, parentGuard, ci, childPageID, child, childGuard)
	}
	return t.rebalanceInternal(parent, parentGuard, ci, child, childGuard)
}

// rebalanceLeaf borrows from a sibling, or merges with one, for the leaf
// childPageID at index ci.
func (t *BPlusTree) rebalanceLeaf(parent node, parentGuard *buffer.PageGuard, ci int, childPageID common.PageID, child node, childGuard *buffer.PageGuard) error {
	if ci > 0 {
		leftID := parent.childAt(ci - 1)
		left, leftGuard, err := t.fetchNode(leftID)
		if err != nil {
			return err
		}
		defer func() { _ = leftGuard.Release() }()
		if left.typ() != pageTypeLeaf {
			return fmt.Errorf("%w: leaf sibling %d is not a leaf", ErrCorruptPage, leftID)
		}

		if left.numKeys() > minKeys {
			// Borrow from the left: its last entry moves to the front of
			// child, and the separator becomes that moved key.
			k, r := left.leafKey(left.numKeys()-1), left.leafRID(left.numKeys()-1)
			left.leafRemoveAt(left.numKeys() - 1)
			child.leafInsertAt(0, k, r)
			parent.setInternalKey(ci-1, k)
			leftGuard.MarkDirty()
			childGuard.MarkDirty()
			parentGuard.MarkDirty()
			return leftGuard.Release()
		}

		// Merge child into the left sibling: append every entry, unlink child.
		for j := 0; j < child.numKeys(); j++ {
			left.leafInsertAt(left.numKeys(), child.leafKey(j), child.leafRID(j))
		}
		nextID := child.leafNext()
		left.setLeafNext(nextID)
		if nextID != common.InvalidPageID {
			next, nextGuard, err := t.fetchNode(nextID)
			if err != nil {
				return err
			}
			if next.typ() != pageTypeLeaf {
				_ = nextGuard.Release()
				return fmt.Errorf("%w: leaf %d links to non-leaf %d", ErrCorruptPage, leftID, nextID)
			}
			next.setLeafPrev(leftID)
			nextGuard.MarkDirty()
			if err := nextGuard.Release(); err != nil {
				return err
			}
		}
		parent.internalRemoveAt(ci - 1)
		leftGuard.MarkDirty()
		parentGuard.MarkDirty()
		return leftGuard.Release()
	}

	// ci == 0: only a right sibling exists.
	rightID := parent.childAt(1)
	right, rightGuard, err := t.fetchNode(rightID)
	if err != nil {
		return err
	}
	defer func() { _ = rightGuard.Release() }()
	if right.typ() != pageTypeLeaf {
		return fmt.Errorf("%w: leaf sibling %d is not a leaf", ErrCorruptPage, rightID)
	}

	if right.numKeys() > minKeys {
		// Borrow from the right: its first entry moves to the back of child;
		// the separator becomes the new first key of the right leaf.
		k, r := right.leafKey(0), right.leafRID(0)
		right.leafRemoveAt(0)
		child.leafInsertAt(child.numKeys(), k, r)
		parent.setInternalKey(0, right.leafKey(0))
		rightGuard.MarkDirty()
		childGuard.MarkDirty()
		parentGuard.MarkDirty()
		return rightGuard.Release()
	}

	// Merge the right sibling into child.
	for j := 0; j < right.numKeys(); j++ {
		child.leafInsertAt(child.numKeys(), right.leafKey(j), right.leafRID(j))
	}
	nextID := right.leafNext()
	child.setLeafNext(nextID)
	if nextID != common.InvalidPageID {
		next, nextGuard, err := t.fetchNode(nextID)
		if err != nil {
			return err
		}
		if next.typ() != pageTypeLeaf {
			_ = nextGuard.Release()
			return fmt.Errorf("%w: leaf %d links to non-leaf %d", ErrCorruptPage, rightID, nextID)
		}
		next.setLeafPrev(childPageID)
		nextGuard.MarkDirty()
		if err := nextGuard.Release(); err != nil {
			return err
		}
	}
	parent.internalRemoveAt(0)
	rightGuard.MarkDirty()
	childGuard.MarkDirty()
	parentGuard.MarkDirty()
	return rightGuard.Release()
}

func (t *BPlusTree) rebalanceInternal(parent node, parentGuard *buffer.PageGuard, ci int, child node, childGuard *buffer.PageGuard) error {
	if ci > 0 {
		leftID := parent.childAt(ci - 1)
		left, leftGuard, err := t.fetchNode(leftID)
		if err != nil {
			return err
		}
		defer func() { _ = leftGuard.Release() }()
		if left.typ() != pageTypeInternal {
			return fmt.Errorf("%w: internal sibling %d is not internal", ErrCorruptPage, leftID)
		}

		if left.numKeys() > minKeys {
			// Rotate: the parent separator moves down into child, the left
			// sibling's last key moves up as the new separator, and its last
			// child becomes the child's new leftmost.
			idx := left.numKeys() - 1
			leftKey, leftChild := left.internalKey(idx), left.internalChild(idx)
			sep := parent.internalKey(ci - 1)
			left.internalRemoveAt(idx)
			oldLeftmost := child.leftmost()
			child.internalInsertAt(0, sep, oldLeftmost)
			child.setLeftmost(leftChild)
			parent.setInternalKey(ci-1, leftKey)
			leftGuard.MarkDirty()
			childGuard.MarkDirty()
			parentGuard.MarkDirty()
			return leftGuard.Release()
		}

		// Merge child into left: separator moves down, then all child entries.
		sep := parent.internalKey(ci - 1)
		left.internalInsertAt(left.numKeys(), sep, child.leftmost())
		for j := 0; j < child.numKeys(); j++ {
			left.internalInsertAt(left.numKeys(), child.internalKey(j), child.internalChild(j))
		}
		parent.internalRemoveAt(ci - 1)
		leftGuard.MarkDirty()
		parentGuard.MarkDirty()
		return leftGuard.Release()
	}

	// ci == 0: only a right sibling exists.
	rightID := parent.childAt(1)
	right, rightGuard, err := t.fetchNode(rightID)
	if err != nil {
		return err
	}
	defer func() { _ = rightGuard.Release() }()
	if right.typ() != pageTypeInternal {
		return fmt.Errorf("%w: internal sibling %d is not internal", ErrCorruptPage, rightID)
	}

	if right.numKeys() > minKeys {
		// Rotate: parent separator goes down as child's last entry with the
		// right sibling's leftmost child; right's first key moves up.
		sep := parent.internalKey(0)
		rightLeftmost := right.leftmost()
		rightKey, rightChild := right.internalKey(0), right.internalChild(0)
		right.setLeftmost(rightChild)
		right.internalRemoveAt(0)
		child.internalInsertAt(child.numKeys(), sep, rightLeftmost)
		parent.setInternalKey(0, rightKey)
		rightGuard.MarkDirty()
		childGuard.MarkDirty()
		parentGuard.MarkDirty()
		return rightGuard.Release()
	}

	// Merge the right sibling into child: separator then all right entries.
	sep := parent.internalKey(0)
	child.internalInsertAt(child.numKeys(), sep, right.leftmost())
	for j := 0; j < right.numKeys(); j++ {
		child.internalInsertAt(child.numKeys(), right.internalKey(j), right.internalChild(j))
	}
	parent.internalRemoveAt(0)
	rightGuard.MarkDirty()
	childGuard.MarkDirty()
	parentGuard.MarkDirty()
	return rightGuard.Release()
}

// Scan calls fn for every key in [start, end] in ascending order. Returning
// false from fn stops the scan. fn runs with no page pinned, so it may call
// back into the tree.
func (t *BPlusTree) Scan(start, end int64, fn func(key int64, rid common.RID) bool) error {
	if start > end {
		return nil
	}
	type kv struct {
		key int64
		rid common.RID
	}

	// Descend to the leaf that may hold start, pinning one page at a time.
	pageID := t.rootID
	for {
		n, guard, err := t.fetchNode(pageID)
		if err != nil {
			return err
		}
		if n.typ() == pageTypeLeaf {
			if err := guard.Release(); err != nil {
				return err
			}
			break
		}
		child := n.childAt(n.childIndex(start))
		if err := guard.Release(); err != nil {
			return err
		}
		pageID = child
	}

	// Walk leaves left to right using the leaf links.
	leafID := pageID
	for leafID != common.InvalidPageID {
		n, guard, err := t.fetchNode(leafID)
		if err != nil {
			return err
		}
		if n.typ() != pageTypeLeaf {
			_ = guard.Release()
			return fmt.Errorf("%w: leaf link reaches non-leaf page %d", ErrCorruptPage, leafID)
		}
		first, _ := n.leafSearch(start)
		batch := make([]kv, 0, n.numKeys())
		done := false
		for j := first; j < n.numKeys(); j++ {
			k := n.leafKey(j)
			if k > end {
				done = true
				break
			}
			batch = append(batch, kv{key: k, rid: n.leafRID(j)})
		}
		next := n.leafNext()
		if err := guard.Release(); err != nil {
			return err
		}
		for _, e := range batch {
			if !fn(e.key, e.rid) {
				return nil
			}
		}
		if done {
			return nil
		}
		leafID = next
	}
	return nil
}
