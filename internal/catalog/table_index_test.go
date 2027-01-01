package catalog

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/common"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/index"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/types"
)

// newIndexedUsers creates the users table with rows 1..n and an index on id.
func newIndexedUsers(t *testing.T, env *dbEnv, n int) (*Table, *index.BPlusTree, []common.RID) {
	t.Helper()
	tbl, err := env.cat.CreateTable("users", usersSchema())
	if err != nil {
		t.Fatalf("CreateTable: %v", err)
	}
	rids := make([]common.RID, 0, n)
	for i := 1; i <= n; i++ {
		rid, err := tbl.InsertTuple(userTuple(int64(i), "user", i%2 == 0))
		if err != nil {
			t.Fatalf("InsertTuple(%d): %v", i, err)
		}
		rids = append(rids, rid)
	}
	tree, err := index.CreateBPlusTree(env.bpm)
	if err != nil {
		t.Fatalf("CreateBPlusTree: %v", err)
	}
	if err := env.cat.CreateIndex("users", "idx_id", "id", tree.MetaPageID()); err != nil {
		t.Fatalf("CreateIndex: %v", err)
	}
	return tbl, tree, rids
}

func TestCreateIndexBuildsFromExistingRows(t *testing.T) {
	env := openDB(t, filepath.Join(t.TempDir(), "build.db"), 16)
	tbl, tree, rids := newIndexedUsers(t, env, 50)
	if tbl == nil {
		t.Fatal("unreachable")
	}
	for i, rid := range rids {
		got, ok, err := tree.Get(int64(i + 1))
		if err != nil || !ok || got != rid {
			t.Fatalf("tree.Get(%d) = (%v, %v, %v), want (%v, true, nil)", i+1, got, ok, err, rid)
		}
	}
	// Creating a second index on the same table must see the same rows and
	// pass the "tree is not empty" guard only if a fresh empty tree is given.
	tree2, err := index.CreateBPlusTree(env.bpm)
	if err != nil {
		t.Fatalf("CreateBPlusTree: %v", err)
	}
	if err := env.cat.CreateIndex("users", "idx_id2", "id", tree2.MetaPageID()); err == nil {
		t.Fatalf("second index on the same column must be rejected")
	}
	// A tree that already has keys is refused: the catalog would otherwise
	// register an index that does not match the table.
	other, err := env.cat.CreateTable("other", usersSchema())
	if err != nil {
		t.Fatalf("CreateTable other: %v", err)
	}
	rid, err := other.InsertTuple(userTuple(99, "x", true))
	if err != nil {
		t.Fatalf("InsertTuple other: %v", err)
	}
	tree3, err := index.CreateBPlusTree(env.bpm)
	if err != nil {
		t.Fatalf("CreateBPlusTree: %v", err)
	}
	if err := tree3.Insert(1, rid); err != nil {
		t.Fatalf("tree3.Insert: %v", err)
	}
	if err := env.cat.CreateIndex("other", "idx_id", "id", tree3.MetaPageID()); err == nil {
		t.Fatalf("CreateIndex on a non-empty tree must fail")
	}
	if entries, err := env.cat.ListIndexes("other"); err != nil || len(entries) != 0 {
		t.Fatalf("ListIndexes(other) = %v (err %v), want none", entries, err)
	}
}

func TestCreateIndexDuplicateRowsRollsBack(t *testing.T) {
	env := openDB(t, filepath.Join(t.TempDir(), "dup.db"), 16)
	tbl, err := env.cat.CreateTable("dups", usersSchema())
	if err != nil {
		t.Fatalf("CreateTable: %v", err)
	}
	for _, id := range []int64{1, 2, 2, 3} {
		if _, err := tbl.InsertTuple(userTuple(id, "d", true)); err != nil {
			t.Fatalf("InsertTuple(%d): %v", id, err)
		}
	}
	tree, err := index.CreateBPlusTree(env.bpm)
	if err != nil {
		t.Fatalf("CreateBPlusTree: %v", err)
	}
	err = env.cat.CreateIndex("dups", "idx_id", "id", tree.MetaPageID())
	if !errors.Is(err, index.ErrDuplicateKey) {
		t.Fatalf("CreateIndex on duplicate column err = %v, want ErrDuplicateKey", err)
	}
	if entries, err := env.cat.ListIndexes("dups"); err != nil || len(entries) != 0 {
		t.Fatalf("ListIndexes after failed build = %v (err %v), want none", entries, err)
	}
	nonEmpty, err := treeHasKeys(tree)
	if err != nil {
		t.Fatalf("treeHasKeys: %v", err)
	}
	if nonEmpty {
		t.Fatalf("failed index build left keys in the tree; rollback must remove them")
	}
	// The failure must also not linger in page 0 after a restart.
	env2 := env.reopen(t, 16)
	if _, err := env2.cat.OpenIndex("dups", "idx_id"); !errors.Is(err, ErrIndexNotFound) {
		t.Fatalf("OpenIndex after failed build and restart err = %v, want ErrIndexNotFound", err)
	}
}

func TestTableMaintenanceKeepsIndexInSync(t *testing.T) {
	env := openDB(t, filepath.Join(t.TempDir(), "maint.db"), 16)
	tbl, err := env.cat.CreateTable("users", usersSchema())
	if err != nil {
		t.Fatalf("CreateTable: %v", err)
	}
	tree, err := index.CreateBPlusTree(env.bpm)
	if err != nil {
		t.Fatalf("CreateBPlusTree: %v", err)
	}
	if err := env.cat.CreateIndex("users", "idx_id", "id", tree.MetaPageID()); err != nil {
		t.Fatalf("CreateIndex: %v", err)
	}

	rid1, err := tbl.InsertTuple(userTuple(1, "alice", true))
	if err != nil {
		t.Fatalf("InsertTuple(1): %v", err)
	}
	rid2, err := tbl.InsertTuple(userTuple(2, "bob", false))
	if err != nil {
		t.Fatalf("InsertTuple(2): %v", err)
	}
	rid3, err := tbl.InsertTuple(userTuple(3, "carol", true))
	if err != nil {
		t.Fatalf("InsertTuple(3): %v", err)
	}
	for i, want := range []common.RID{rid1, rid2, rid3} {
		got, ok, err := tree.Get(int64(i + 1))
		if err != nil || !ok || got != want {
			t.Fatalf("after inserts tree.Get(%d) = (%v, %v, %v), want (%v, true, nil)", i+1, got, ok, err, want)
		}
	}

	// Duplicate key insert is rejected before touching heap or index.
	if _, err := tbl.InsertTuple(userTuple(2, "impostor", false)); !errors.Is(err, index.ErrDuplicateKey) {
		t.Fatalf("duplicate insert err = %v, want ErrDuplicateKey", err)
	}
	if n := liveRowCount(t, tbl); n != 3 {
		t.Fatalf("live rows after duplicate insert = %d, want 3", n)
	}
	if got, ok, _ := tree.Get(2); !ok || got != rid2 {
		t.Fatalf("tree.Get(2) after rejected insert = (%v, %v), want original rid", got, ok)
	}

	// Delete removes the index entry.
	if err := tbl.DeleteTuple(rid2); err != nil {
		t.Fatalf("DeleteTuple: %v", err)
	}
	if _, ok, err := tree.Get(2); err != nil || ok {
		t.Fatalf("tree.Get(2) after delete = ok:%v err:%v, want absent", ok, err)
	}

	// Update that keeps the key, the length and the RID touches nothing in the tree.
	if _, err := tbl.UpdateTuple(rid1, userTuple(1, "alicf", true)); err != nil {
		t.Fatalf("UpdateTuple(name): %v", err)
	}
	if got, ok, err := tree.Get(1); err != nil || !ok || got != rid1 {
		t.Fatalf("tree.Get(1) after in-place update = (%v, %v, %v), want %v", got, ok, err, rid1)
	}

	// Update that changes the key and grows the row: the heap moves the row
	// to a new RID and the index must point at the new RID under the new key.
	longName := strings.Repeat("n", 800)
	newRID3, err := tbl.UpdateTuple(rid3, userTuple(30, longName, true))
	if err != nil {
		t.Fatalf("UpdateTuple(key+move): %v", err)
	}
	if _, ok, err := tree.Get(3); err != nil || ok {
		t.Fatalf("tree.Get(3) after key change = ok:%v err:%v, want absent", ok, err)
	}
	got, ok, err := tree.Get(30)
	if err != nil || !ok || got != newRID3 {
		t.Fatalf("tree.Get(30) = (%v, %v, %v), want (%v, true, nil)", got, ok, err, newRID3)
	}
	// Even when the key is unchanged, a moved row needs its RID refreshed.
	movedRID1, err := tbl.UpdateTuple(rid1, userTuple(1, strings.Repeat("m", 800), true))
	if err != nil {
		t.Fatalf("UpdateTuple(move same key): %v", err)
	}
	if movedRID1 == rid1 {
		t.Fatalf("expected the growing row to move to a new RID")
	}
	got, ok, err = tree.Get(1)
	if err != nil || !ok || got != movedRID1 {
		t.Fatalf("tree.Get(1) after move = (%v, %v, %v), want (%v, true, nil)", got, ok, err, movedRID1)
	}

	// Updating a key onto an existing key is rejected and changes nothing.
	if _, err := tbl.UpdateTuple(movedRID1, userTuple(30, "clash", true)); !errors.Is(err, index.ErrDuplicateKey) {
		t.Fatalf("update to duplicate key err = %v, want ErrDuplicateKey", err)
	}
	if got, ok, _ := tree.Get(30); !ok || got != newRID3 {
		t.Fatalf("tree.Get(30) after rejected update = (%v, %v), want %v", got, ok, newRID3)
	}
	if n := liveRowCount(t, tbl); n != 2 {
		t.Fatalf("live rows after updates = %d, want 2", n)
	}

	// Restart: the reopened table handle keeps maintaining the same index.
	env2 := env.reopen(t, 16)
	tbl2, err := env2.cat.OpenTable("users")
	if err != nil {
		t.Fatalf("OpenTable after restart: %v", err)
	}
	metaID, err := env2.cat.OpenIndex("users", "idx_id")
	if err != nil {
		t.Fatalf("OpenIndex after restart: %v", err)
	}
	tree2, err := index.OpenBPlusTree(env2.bpm, metaID)
	if err != nil {
		t.Fatalf("OpenBPlusTree after restart: %v", err)
	}
	rid40, err := tbl2.InsertTuple(userTuple(40, "dave", false))
	if err != nil {
		t.Fatalf("InsertTuple after restart: %v", err)
	}
	if got, ok, _ := tree2.Get(40); !ok || got != rid40 {
		t.Fatalf("tree2.Get(40) = (%v, %v), want %v", got, ok, rid40)
	}
	if err := tbl2.DeleteTuple(movedRID1); err != nil {
		t.Fatalf("DeleteTuple after restart: %v", err)
	}
	if _, ok, _ := tree2.Get(1); ok {
		t.Fatalf("tree2 still maps key 1 after delete through reopened table")
	}
}

func TestTableMaintainsMultipleIndexes(t *testing.T) {
	env := openDB(t, filepath.Join(t.TempDir(), "multi.db"), 16)
	schema := types.NewSchema(
		types.Column{Name: "a", Type: types.TypeInt},
		types.Column{Name: "b", Type: types.TypeInt},
	)
	tbl, err := env.cat.CreateTable("pairs", schema)
	if err != nil {
		t.Fatalf("CreateTable: %v", err)
	}
	treeA, err := index.CreateBPlusTree(env.bpm)
	if err != nil {
		t.Fatalf("CreateBPlusTree a: %v", err)
	}
	treeB, err := index.CreateBPlusTree(env.bpm)
	if err != nil {
		t.Fatalf("CreateBPlusTree b: %v", err)
	}
	if err := env.cat.CreateIndex("pairs", "idx_a", "a", treeA.MetaPageID()); err != nil {
		t.Fatalf("CreateIndex a: %v", err)
	}
	if err := env.cat.CreateIndex("pairs", "idx_b", "b", treeB.MetaPageID()); err != nil {
		t.Fatalf("CreateIndex b: %v", err)
	}
	rid, err := tbl.InsertTuple(types.NewTuple(types.IntValue(10), types.IntValue(20)))
	if err != nil {
		t.Fatalf("InsertTuple: %v", err)
	}
	if got, ok, _ := treeA.Get(10); !ok || got != rid {
		t.Fatalf("treeA.Get(10) missing after insert")
	}
	if got, ok, _ := treeB.Get(20); !ok || got != rid {
		t.Fatalf("treeB.Get(20) missing after insert")
	}
	// Changing a only must leave b's key pointing at the live row.
	newRID, err := tbl.UpdateTuple(rid, types.NewTuple(types.IntValue(11), types.IntValue(20)))
	if err != nil {
		t.Fatalf("UpdateTuple: %v", err)
	}
	if _, ok, _ := treeA.Get(10); ok {
		t.Fatalf("treeA still has old key 10")
	}
	if got, ok, _ := treeA.Get(11); !ok || got != newRID {
		t.Fatalf("treeA.Get(11) missing after update")
	}
	if got, ok, _ := treeB.Get(20); !ok || got != newRID {
		t.Fatalf("treeB.Get(20) = (%v, %v), want %v", got, ok, newRID)
	}
	// Changing b onto an existing key must be refused before any index moves.
	rid2, err := tbl.InsertTuple(types.NewTuple(types.IntValue(12), types.IntValue(21)))
	if err != nil {
		t.Fatalf("InsertTuple 2: %v", err)
	}
	if _, err := tbl.UpdateTuple(rid2, types.NewTuple(types.IntValue(12), types.IntValue(20))); !errors.Is(err, index.ErrDuplicateKey) {
		t.Fatalf("update b to existing key err = %v, want ErrDuplicateKey", err)
	}
	if got, ok, _ := treeA.Get(12); !ok || got != rid2 {
		t.Fatalf("treeA.Get(12) changed after rejected update")
	}
	if err := tbl.DeleteTuple(rid2); err != nil {
		t.Fatalf("DeleteTuple: %v", err)
	}
	if _, ok, _ := treeA.Get(12); ok {
		t.Fatalf("treeA still has key 12 after delete")
	}
	if _, ok, _ := treeB.Get(21); ok {
		t.Fatalf("treeB still has key 21 after delete")
	}
}

func TestScanIndexRangeAndIndexOn(t *testing.T) {
	env := openDB(t, filepath.Join(t.TempDir(), "scan.db"), 16)
	tbl, err := env.cat.CreateTable("users", usersSchema())
	if err != nil {
		t.Fatalf("CreateTable: %v", err)
	}
	for i := int64(1); i <= 10; i++ {
		if _, err := tbl.InsertTuple(userTuple(i, "u", true)); err != nil {
			t.Fatalf("InsertTuple(%d): %v", i, err)
		}
	}
	tree, err := index.CreateBPlusTree(env.bpm)
	if err != nil {
		t.Fatalf("CreateBPlusTree: %v", err)
	}
	if err := env.cat.CreateIndex("users", "idx_id", "id", tree.MetaPageID()); err != nil {
		t.Fatalf("CreateIndex: %v", err)
	}
	name, ok := tbl.IndexOn("id")
	if !ok || name != "idx_id" {
		t.Fatalf("IndexOn(id) = (%q, %v), want (idx_id, true)", name, ok)
	}
	if _, ok := tbl.IndexOn("name"); ok {
		t.Fatalf("IndexOn(name) = true, want false")
	}

	var ids []int64
	err = tbl.ScanIndex("idx_id", 3, 6, func(rid common.RID) bool {
		tup, err := tbl.GetTuple(rid)
		if err != nil {
			t.Fatalf("GetTuple(%s): %v", rid, err)
		}
		id, _ := tup.ValueAt(0)
		n, _ := id.AsInt()
		ids = append(ids, n)
		return true
	})
	if err != nil {
		t.Fatalf("ScanIndex: %v", err)
	}
	want := []int64{3, 4, 5, 6}
	if len(ids) != len(want) {
		t.Fatalf("ScanIndex ids = %v, want %v", ids, want)
	}
	for i := range want {
		if ids[i] != want[i] {
			t.Fatalf("ScanIndex ids = %v, want %v", ids, want)
		}
	}
	// Early stop: returning false after the first hit ends the scan.
	seen := 0
	if err := tbl.ScanIndex("idx_id", 1, 10, func(common.RID) bool {
		seen++
		return false
	}); err != nil {
		t.Fatalf("ScanIndex early stop: %v", err)
	}
	if seen != 1 {
		t.Fatalf("early stop visited %d entries, want 1", seen)
	}
	if err := tbl.ScanIndex("missing", 1, 2, func(common.RID) bool { return true }); !errors.Is(err, ErrIndexNotFound) {
		t.Fatalf("ScanIndex missing err = %v, want ErrIndexNotFound", err)
	}
}

func liveRowCount(t *testing.T, tbl *Table) int {
	t.Helper()
	n := 0
	if err := tbl.Scan(func(common.RID, types.Tuple) bool {
		n++
		return true
	}); err != nil {
		t.Fatalf("Scan: %v", err)
	}
	return n
}
