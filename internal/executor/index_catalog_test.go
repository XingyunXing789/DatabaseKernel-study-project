package executor

import (
	"path/filepath"
	"testing"

	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/buffer"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/catalog"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/common"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/index"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/storage"
)

// The end-to-end story: create a table, build an index on it, register the
// index in the catalog, restart the database, and find both the table and
// the index again purely through the catalog.
func TestCatalogIndexRoundTripAcrossRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "idx.db")
	dm, err := storage.OpenDiskManager(path)
	if err != nil {
		t.Fatalf("OpenDiskManager: %v", err)
	}
	bpm := buffer.NewBufferPoolManager(8, dm)
	cat, err := catalog.Open(bpm)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	table, err := cat.CreateTable("users", testSchema)
	if err != nil {
		t.Fatalf("CreateTable: %v", err)
	}
	tree, err := index.CreateBPlusTree(bpm)
	if err != nil {
		t.Fatalf("CreateBPlusTree: %v", err)
	}
	if err := cat.CreateIndex("users", "idx_id", tree.MetaPageID()); err != nil {
		t.Fatalf("CreateIndex: %v", err)
	}
	entries, err := cat.ListIndexes("users")
	if err != nil {
		t.Fatalf("ListIndexes: %v", err)
	}
	if len(entries) != 1 || entries[0].Name != "idx_id" || entries[0].MetaPageID != tree.MetaPageID() {
		t.Fatalf("ListIndexes = %v, want [idx_id @ %d]", entries, tree.MetaPageID())
	}
	// The index must already be usable: insert and read back one key.
	if err := tree.Insert(42, common.RID{PageID: table.FirstPageID(), SlotNum: 0}); err != nil {
		t.Fatalf("tree Insert: %v", err)
	}
	if err := bpm.FlushAllPages(); err != nil {
		t.Fatalf("FlushAllPages: %v", err)
	}
	if err := dm.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Restart.
	dm2, err := storage.OpenDiskManager(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer dm2.Close()
	bpm2 := buffer.NewBufferPoolManager(8, dm2)
	cat2, err := catalog.Open(bpm2)
	if err != nil {
		t.Fatalf("reopen catalog: %v", err)
	}
	metaID, err := cat2.OpenIndex("users", "idx_id")
	if err != nil {
		t.Fatalf("OpenIndex after restart: %v", err)
	}
	tree2, err := index.OpenBPlusTree(bpm2, metaID)
	if err != nil {
		t.Fatalf("OpenBPlusTree after restart: %v", err)
	}
	rid, ok, err := tree2.Get(42)
	if err != nil || !ok {
		t.Fatalf("Get(42) after restart = (%v, %v), want found", rid, ok)
	}
}

func TestCreateIndexValidation(t *testing.T) {
	env := mustOpenEnv(t, 8)
	tree, err := index.CreateBPlusTree(env.bpm)
	if err != nil {
		t.Fatalf("CreateBPlusTree: %v", err)
	}
	if err := env.catalog.CreateIndex("t", "", tree.MetaPageID()); err == nil {
		t.Fatalf("empty index name must be rejected")
	}
	if err := env.catalog.CreateIndex("nope", "idx", tree.MetaPageID()); err == nil {
		t.Fatalf("index on a missing table must be rejected")
	}
	if err := env.catalog.CreateIndex("t", "idx_id", tree.MetaPageID()); err != nil {
		t.Fatalf("CreateIndex: %v", err)
	}
	if err := env.catalog.CreateIndex("t", "idx_id", tree.MetaPageID()); err == nil {
		t.Fatalf("duplicate index name must be rejected")
	}
	// A second index with a different name is fine.
	tree2, err := index.CreateBPlusTree(env.bpm)
	if err != nil {
		t.Fatalf("second CreateBPlusTree: %v", err)
	}
	if err := env.catalog.CreateIndex("t", "idx_name", tree2.MetaPageID()); err != nil {
		t.Fatalf("CreateIndex(second): %v", err)
	}
	entries, err := env.catalog.ListIndexes("t")
	if err != nil {
		t.Fatalf("ListIndexes: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("ListIndexes has %d entries, want 2", len(entries))
	}
	if err := env.catalog.DropIndex("t", "idx_id"); err != nil {
		t.Fatalf("DropIndex: %v", err)
	}
	if err := env.catalog.DropIndex("t", "idx_id"); err == nil {
		t.Fatalf("dropping a missing index must fail")
	}
}

func TestDropTableAlsoForgetsItsIndexes(t *testing.T) {
	env := mustOpenEnv(t, 8)
	tree, err := index.CreateBPlusTree(env.bpm)
	if err != nil {
		t.Fatalf("CreateBPlusTree: %v", err)
	}
	if err := env.catalog.CreateIndex("t", "idx_id", tree.MetaPageID()); err != nil {
		t.Fatalf("CreateIndex: %v", err)
	}
	if err := env.catalog.DropTable("t"); err != nil {
		t.Fatalf("DropTable: %v", err)
	}
	if _, err := env.catalog.OpenIndex("t", "idx_id"); err == nil {
		t.Fatalf("OpenIndex on a dropped table must fail")
	}
}
