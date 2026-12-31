package index

import (
	"errors"
	"math"
	"math/rand"
	"path/filepath"
	"reflect"
	"sort"
	"testing"

	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/buffer"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/common"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/storage"
)

type treeEnv struct {
	path string
	dm   *storage.DiskManager
	bpm  *buffer.BufferPoolManager
	tree *BPlusTree
}

func newTreeEnv(t *testing.T, poolSize int) *treeEnv {
	t.Helper()
	path := filepath.Join(t.TempDir(), "index.db")
	dm, err := storage.OpenDiskManager(path)
	if err != nil {
		t.Fatalf("OpenDiskManager: %v", err)
	}
	bpm := buffer.NewBufferPoolManager(poolSize, dm)
	tree, err := CreateBPlusTree(bpm)
	if err != nil {
		_ = dm.Close()
		t.Fatalf("CreateBPlusTree: %v", err)
	}
	t.Cleanup(func() { _ = dm.Close() })
	return &treeEnv{path: path, dm: dm, bpm: bpm, tree: tree}
}

// reopen flushes, closes the file and reopens the tree through its meta page.
func (e *treeEnv) reopen(t *testing.T, poolSize int) *treeEnv {
	t.Helper()
	if err := e.bpm.FlushAllPages(); err != nil {
		t.Fatalf("FlushAllPages: %v", err)
	}
	if err := e.dm.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	dm, err := storage.OpenDiskManager(e.path)
	if err != nil {
		t.Fatalf("reopen DiskManager: %v", err)
	}
	bpm := buffer.NewBufferPoolManager(poolSize, dm)
	tree, err := OpenBPlusTree(bpm, e.tree.MetaPageID())
	if err != nil {
		_ = dm.Close()
		t.Fatalf("OpenBPlusTree: %v", err)
	}
	t.Cleanup(func() { _ = dm.Close() })
	return &treeEnv{path: e.path, dm: dm, bpm: bpm, tree: tree}
}

func ridFor(i int) common.RID {
	return common.RID{PageID: common.PageID(1000 + i/7), SlotNum: uint32(i % 7)}
}

// checkLeafLinks walks the leaf level from the leftmost leaf using next
// pointers and verifies: all leaves are on the same level, keys are strictly
// ascending inside and across leaves, prev pointers are consistent, and the
// number of entries matches wantCount.
func checkLeafLinks(t *testing.T, tree *BPlusTree, wantCount int) {
	t.Helper()
	pageID := tree.rootID
	n, guard, err := tree.fetchNode(pageID)
	if err != nil {
		t.Fatalf("fetchNode(root): %v", err)
	}
	for n.typ() == pageTypeInternal {
		next := n.leftmost()
		if err := guard.Release(); err != nil {
			t.Fatalf("release: %v", err)
		}
		pageID = next
		n, guard, err = tree.fetchNode(pageID)
		if err != nil {
			t.Fatalf("fetchNode(%d): %v", pageID, err)
		}
	}

	prevLeaf := common.InvalidPageID
	count := 0
	var lastKey int64
	haveLast := false
	for {
		if got := n.leafPrev(); got != prevLeaf {
			_ = guard.Release()
			t.Fatalf("leaf %d prev = %d, want %d", pageID, got, prevLeaf)
		}
		for i := 0; i < n.numKeys(); i++ {
			k := n.leafKey(i)
			if haveLast && k <= lastKey {
				_ = guard.Release()
				t.Fatalf("leaf %d key[%d]=%d not greater than previous key %d", pageID, i, k, lastKey)
			}
			lastKey, haveLast = k, true
		}
		count += n.numKeys()
		next := n.leafNext()
		if err := guard.Release(); err != nil {
			t.Fatalf("release: %v", err)
		}
		if next == common.InvalidPageID {
			break
		}
		prevLeaf = pageID
		pageID = next
		n, guard, err = tree.fetchNode(pageID)
		if err != nil {
			t.Fatalf("fetchNode(%d): %v", pageID, err)
		}
		if n.typ() != pageTypeLeaf {
			_ = guard.Release()
			t.Fatalf("leaf link reached non-leaf page %d", pageID)
		}
	}
	if count != wantCount {
		t.Fatalf("leaf chain holds %d entries, want %d", count, wantCount)
	}
}

// checkAgainstOracle compares Get for every key in [0,total) and a full
// ordered Scan with the oracle map.
func checkAgainstOracle(t *testing.T, tree *BPlusTree, oracle map[int64]common.RID, total int) {
	t.Helper()
	for key := int64(0); key < int64(total); key++ {
		rid, ok, err := tree.Get(key)
		if err != nil {
			t.Fatalf("Get(%d): %v", key, err)
		}
		want, exists := oracle[key]
		if ok != exists {
			t.Fatalf("Get(%d) present = %v, want %v", key, ok, exists)
		}
		if exists && rid != want {
			t.Fatalf("Get(%d) = %v, want %v", key, rid, want)
		}
	}

	var keys []int64
	err := tree.Scan(math.MinInt64, math.MaxInt64, func(key int64, rid common.RID) bool {
		want, exists := oracle[key]
		if !exists || want != rid {
			t.Fatalf("scan saw %d -> %v, oracle has %v (exists=%v)", key, rid, want, exists)
		}
		if len(keys) > 0 && key <= keys[len(keys)-1] {
			t.Fatalf("scan out of order: %d after %d", key, keys[len(keys)-1])
		}
		keys = append(keys, key)
		return true
	})
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	expected := make([]int64, 0, len(oracle))
	for k := range oracle {
		expected = append(expected, k)
	}
	sort.Slice(expected, func(i, j int) bool { return expected[i] < expected[j] })
	if !reflect.DeepEqual(keys, expected) {
		t.Fatalf("scan returned %d keys, oracle has %d (sorted slice differs)", len(keys), len(expected))
	}
	checkLeafLinks(t, tree, len(oracle))
}

func TestBPlusTreeInsertGetAndRangeScan(t *testing.T) {
	env := newTreeEnv(t, 8)
	keys := []int64{50, 10, 90, 30, 70, 20, 80, 40, 60, 0}
	for i, k := range keys {
		if err := env.tree.Insert(k, ridFor(i)); err != nil {
			t.Fatalf("Insert(%d): %v", k, err)
		}
	}
	for i, k := range keys {
		rid, ok, err := env.tree.Get(k)
		if err != nil || !ok {
			t.Fatalf("Get(%d) = %v, %v, %v; want present", k, rid, ok, err)
		}
		if rid != ridFor(i) {
			t.Fatalf("Get(%d) = %v, want %v", k, rid, ridFor(i))
		}
	}
	if _, ok, err := env.tree.Get(55); err != nil || ok {
		t.Fatalf("Get(55) = ok:%v err:%v, want absent", ok, err)
	}

	var got []int64
	err := env.tree.Scan(25, 75, func(key int64, _ common.RID) bool {
		got = append(got, key)
		return true
	})
	if err != nil {
		t.Fatalf("Scan(25,75): %v", err)
	}
	want := []int64{30, 40, 50, 60, 70}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Scan(25,75) = %v, want %v", got, want)
	}

	// Early stop.
	count := 0
	if err := env.tree.Scan(0, 100, func(int64, common.RID) bool { count++; return count < 3 }); err != nil {
		t.Fatalf("Scan with early stop: %v", err)
	}
	if count != 3 {
		t.Fatalf("early stop visited %d keys, want 3", count)
	}
	// Empty range.
	if err := env.tree.Scan(10, 5, func(int64, common.RID) bool {
		t.Fatalf("empty range must not call fn")
		return true
	}); err != nil {
		t.Fatalf("Scan(10,5): %v", err)
	}
	// Range that hits nothing.
	if err := env.tree.Scan(1000, 2000, func(int64, common.RID) bool {
		t.Fatalf("out-of-range scan must not call fn")
		return true
	}); err != nil {
		t.Fatalf("Scan(1000,2000): %v", err)
	}
}

func TestBPlusTreeInsertErrors(t *testing.T) {
	env := newTreeEnv(t, 8)
	if err := env.tree.Insert(1, common.InvalidRID); !errors.Is(err, ErrInvalidRID) {
		t.Fatalf("Insert with InvalidRID err = %v, want ErrInvalidRID", err)
	}
	if err := env.tree.Insert(1, ridFor(1)); err != nil {
		t.Fatalf("Insert(1): %v", err)
	}
	if err := env.tree.Insert(1, ridFor(2)); !errors.Is(err, ErrDuplicateKey) {
		t.Fatalf("duplicate Insert err = %v, want ErrDuplicateKey", err)
	}
	if err := env.tree.Delete(99); !errors.Is(err, ErrKeyNotFound) {
		t.Fatalf("Delete(99) err = %v, want ErrKeyNotFound", err)
	}
	if err := env.tree.Delete(1); err != nil {
		t.Fatalf("Delete(1): %v", err)
	}
	if err := env.tree.Delete(1); !errors.Is(err, ErrKeyNotFound) {
		t.Fatalf("second Delete(1) err = %v, want ErrKeyNotFound", err)
	}
}

// Randomized differential test: 3000 unique keys inserted in random order,
// half deleted, the tree reopened from disk, more deletes and re-inserts.
// After every stage the tree must agree with a Go map oracle.
func TestBPlusTreeRandomizedAgainstMapOracle(t *testing.T) {
	env := newTreeEnv(t, 16)
	rng := rand.New(rand.NewSource(42))
	const total = 3000
	oracle := make(map[int64]common.RID, total)

	for _, k := range rng.Perm(total) {
		key := int64(k)
		rid := ridFor(k)
		if err := env.tree.Insert(key, rid); err != nil {
			t.Fatalf("Insert(%d): %v", key, err)
		}
		oracle[key] = rid
	}
	checkAgainstOracle(t, env.tree, oracle, total)
	height, err := env.tree.Height()
	if err != nil {
		t.Fatalf("Height: %v", err)
	}
	if height < 2 || height > 4 {
		t.Fatalf("height with %d keys = %d, want between 2 and 4", total, height)
	}

	// Delete half of the keys in random order.
	for _, k := range rng.Perm(total)[:total/2] {
		key := int64(k)
		if err := env.tree.Delete(key); err != nil {
			t.Fatalf("Delete(%d): %v", key, err)
		}
		delete(oracle, key)
		if _, ok, err := env.tree.Get(key); err != nil || ok {
			t.Fatalf("Get(%d) after delete = ok:%v err:%v, want absent", key, ok, err)
		}
	}
	checkAgainstOracle(t, env.tree, oracle, total)

	// Reopen from disk: only the meta page id is carried over.
	env2 := env.reopen(t, 16)
	checkAgainstOracle(t, env2.tree, oracle, total)
	if got := env2.tree.RootPageID(); got != env.tree.RootPageID() {
		t.Fatalf("root after reopen = %d, want %d", got, env.tree.RootPageID())
	}

	// Delete 1000 more and re-insert 800 of the deleted ones.
	for _, k := range rng.Perm(total)[total/2 : total/2+1000] {
		key := int64(k)
		if _, live := oracle[key]; !live {
			continue
		}
		if err := env2.tree.Delete(key); err != nil {
			t.Fatalf("Delete(%d) after reopen: %v", key, err)
		}
		delete(oracle, key)
	}
	deleted := make([]int64, 0, 800)
	for k := int64(0); k < total && len(deleted) < 800; k++ {
		if _, ok := oracle[k]; !ok {
			deleted = append(deleted, k)
		}
	}
	for i, key := range deleted {
		rid := common.RID{PageID: 9000 + common.PageID(i), SlotNum: uint32(i)}
		if err := env2.tree.Insert(key, rid); err != nil {
			t.Fatalf("re-Insert(%d): %v", key, err)
		}
		oracle[key] = rid
	}
	checkAgainstOracle(t, env2.tree, oracle, total)
}

// Sequential inserts stress right-edge splits; deleting almost everything
// stresses borrow + merge all the way up and finally root collapse.
func TestBPlusTreeDeleteAlmostEverythingCollapsesRoot(t *testing.T) {
	env := newTreeEnv(t, 8)
	const total = 2000
	for k := 0; k < total; k++ {
		if err := env.tree.Insert(int64(k), ridFor(k)); err != nil {
			t.Fatalf("Insert(%d): %v", k, err)
		}
	}
	height, err := env.tree.Height()
	if err != nil {
		t.Fatalf("Height: %v", err)
	}
	if height < 2 {
		t.Fatalf("height with %d sequential keys = %d, want at least 2", total, height)
	}

	// Keep every 700th key: 0, 700, 1400.
	for k := 0; k < total; k++ {
		if k%700 == 0 {
			continue
		}
		if err := env.tree.Delete(int64(k)); err != nil {
			t.Fatalf("Delete(%d): %v", k, err)
		}
	}
	// Reopen from disk before checking, so the collapsed root is verified
	// on disk and not only in memory.
	env2 := env.reopen(t, 8)

	height, err = env2.tree.Height()
	if err != nil {
		t.Fatalf("Height after deletes: %v", err)
	}
	if height != 1 {
		t.Fatalf("height after deleting all but 3 keys = %d, want 1 (root collapsed to a leaf)", height)
	}
	var got []int64
	if err := env2.tree.Scan(math.MinInt64, math.MaxInt64, func(key int64, _ common.RID) bool {
		got = append(got, key)
		return true
	}); err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if want := []int64{0, 700, 1400}; !reflect.DeepEqual(got, want) {
		t.Fatalf("remaining keys = %v, want %v", got, want)
	}
	checkLeafLinks(t, env2.tree, 3)

	// Delete the rest; the tree becomes an empty leaf and still accepts inserts.
	for _, k := range got {
		if err := env2.tree.Delete(k); err != nil {
			t.Fatalf("Delete(%d): %v", k, err)
		}
	}
	if err := env2.tree.Scan(math.MinInt64, math.MaxInt64, func(int64, common.RID) bool {
		t.Fatalf("empty tree must not yield keys")
		return true
	}); err != nil {
		t.Fatalf("Scan on empty tree: %v", err)
	}
	for k := int64(500); k < 520; k++ {
		if err := env2.tree.Insert(k, ridFor(int(k))); err != nil {
			t.Fatalf("Insert(%d) into emptied tree: %v", k, err)
		}
	}
	checkLeafLinks(t, env2.tree, 20)
}

// A pool of 6 frames is enough because operations pin the root-to-leaf path
// plus at most one sibling and one fresh page.
func TestBPlusTreeWorksWithSmallPool(t *testing.T) {
	env := newTreeEnv(t, 6)
	rng := rand.New(rand.NewSource(7))
	const total = 1500
	oracle := make(map[int64]common.RID, total)
	for _, k := range rng.Perm(total) {
		if err := env.tree.Insert(int64(k), ridFor(k)); err != nil {
			t.Fatalf("Insert(%d) with pool 6: %v", k, err)
		}
		oracle[int64(k)] = ridFor(k)
	}
	for _, k := range rng.Perm(total)[:700] {
		if err := env.tree.Delete(int64(k)); err != nil {
			t.Fatalf("Delete(%d) with pool 6: %v", k, err)
		}
		delete(oracle, int64(k))
	}
	checkAgainstOracle(t, env.tree, oracle, total)
}

func TestBPlusTreeRejectsCorruptMetaPage(t *testing.T) {
	env := newTreeEnv(t, 4)
	// A freshly allocated page is all zeros: no magic.
	guard, err := env.bpm.NewPageGuarded()
	if err != nil {
		t.Fatalf("NewPageGuarded: %v", err)
	}
	zeroPage := guard.PageID()
	if err := guard.Release(); err != nil {
		t.Fatalf("release: %v", err)
	}
	if _, err := OpenBPlusTree(env.bpm, zeroPage); !errors.Is(err, ErrCorruptMeta) {
		t.Fatalf("OpenBPlusTree(zero page) err = %v, want ErrCorruptMeta", err)
	}
	// A leaf page is not a meta page either.
	if err := env.tree.Insert(1, ridFor(1)); err != nil {
		t.Fatalf("Insert: %v", err)
	}
	if _, err := OpenBPlusTree(env.bpm, env.tree.RootPageID()); !errors.Is(err, ErrCorruptMeta) {
		t.Fatalf("OpenBPlusTree(leaf page) err = %v, want ErrCorruptMeta", err)
	}
}

// A three-level tree is needed before internal nodes have internal children
// that can underflow. 40,000 sequential keys fill leaves to half, which is
// enough to push the tree to height 3; deleting most of them in random order
// then exercises internal borrow, internal merge (both left and right
// siblings) and repeated root collapses.
func TestBPlusTreeInternalNodesRebalance(t *testing.T) {
	env := newTreeEnv(t, 8)
	const total = 40000
	oracle := make(map[int64]common.RID, total)
	for k := 0; k < total; k++ {
		if err := env.tree.Insert(int64(k), ridFor(k)); err != nil {
			t.Fatalf("Insert(%d): %v", k, err)
		}
		oracle[int64(k)] = ridFor(k)
	}
	height, err := env.tree.Height()
	if err != nil {
		t.Fatalf("Height: %v", err)
	}
	if height < 3 {
		t.Fatalf("height with %d sequential keys = %d, want at least 3 to test internal rebalancing", total, height)
	}
	checkLeafLinks(t, env.tree, total)

	// Delete 30,000 random keys, keeping 10,000.
	rng := rand.New(rand.NewSource(99))
	for _, k := range rng.Perm(total)[:30000] {
		key := int64(k)
		if err := env.tree.Delete(key); err != nil {
			t.Fatalf("Delete(%d): %v", key, err)
		}
		delete(oracle, key)
	}
	var got []int64
	if err := env.tree.Scan(math.MinInt64, math.MaxInt64, func(key int64, rid common.RID) bool {
		if want, exists := oracle[key]; !exists || want != rid {
			t.Fatalf("scan saw %d -> %v, oracle has %v (exists=%v)", key, rid, want, exists)
		}
		got = append(got, key)
		return true
	}); err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if len(got) != len(oracle) {
		t.Fatalf("scan sees %d keys, oracle has %d", len(got), len(oracle))
	}
	checkLeafLinks(t, env.tree, len(oracle))

	// Delete everything except multiples of 500: 80 keys remain, the tree
	// must collapse to a single leaf, also after reopening from disk.
	for k := int64(0); k < total; k++ {
		if k%500 == 0 {
			continue
		}
		if _, live := oracle[k]; !live {
			continue
		}
		if err := env.tree.Delete(k); err != nil {
			t.Fatalf("Delete(%d): %v", k, err)
		}
		delete(oracle, k)
	}
	env2 := env.reopen(t, 8)
	height, err = env2.tree.Height()
	if err != nil {
		t.Fatalf("Height after mass delete: %v", err)
	}
	if height != 1 {
		t.Fatalf("height after deleting all but %d keys = %d, want 1", len(oracle), height)
	}
	checkAgainstOracle(t, env2.tree, oracle, total)
}

// Deleting keys from the largest downwards removes entries from the right
// edge of the tree. Once the rightmost internal child underflows while a
// left sibling exists, the tree has to borrow from that left sibling and,
// when the left sibling has nothing to spare, merge with it. Repeating the
// process removes every key and collapses the tree back to an empty leaf.
func TestBPlusTreeDeleteDescendingExercisesLeftSiblingRebalance(t *testing.T) {
	env := newTreeEnv(t, 8)
	const total = 49500
	for k := 0; k < total; k++ {
		if err := env.tree.Insert(int64(k), ridFor(k)); err != nil {
			t.Fatalf("Insert(%d): %v", k, err)
		}
	}
	height, err := env.tree.Height()
	if err != nil {
		t.Fatalf("Height: %v", err)
	}
	if height < 3 {
		t.Fatalf("height with %d sequential keys = %d, want 3 (root + internal + leaf)", total, height)
	}

	for k := total - 1; k >= 0; k-- {
		if err := env.tree.Delete(int64(k)); err != nil {
			t.Fatalf("Delete(%d): %v", k, err)
		}
	}
	height, err = env.tree.Height()
	if err != nil {
		t.Fatalf("Height after deleting everything: %v", err)
	}
	if height != 1 {
		t.Fatalf("height after deleting every key = %d, want 1", height)
	}
	checkLeafLinks(t, env.tree, 0)

	// Reopen from disk and confirm the emptied tree is still usable.
	env2 := env.reopen(t, 8)
	if _, ok, err := env2.tree.Get(total - 1); err != nil || ok {
		t.Fatalf("Get after reopen = ok:%v err:%v, want absent", ok, err)
	}
	if err := env2.tree.Scan(math.MinInt64, math.MaxInt64, func(int64, common.RID) bool {
		t.Fatalf("emptied tree must not yield keys")
		return true
	}); err != nil {
		t.Fatalf("Scan: %v", err)
	}
	for k := int64(0); k < 300; k++ {
		if err := env2.tree.Insert(k, ridFor(int(k))); err != nil {
			t.Fatalf("Insert(%d) after emptying: %v", k, err)
		}
	}
	checkLeafLinks(t, env2.tree, 300)
}
