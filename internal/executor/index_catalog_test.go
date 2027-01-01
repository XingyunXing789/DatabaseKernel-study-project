package executor

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/buffer"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/catalog"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/index"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/storage"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/types"
)

// The end-to-end story: create a table, insert rows, build an index on it,
// register the index in the catalog, restart the database, and find both the
// table and the index again purely through the catalog.
func TestCatalogIndexRoundTripAcrossRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "idx.db")
	dm, err := storage.OpenDiskManager(path)
	if err != nil {
		t.Fatalf("OpenDiskManager: %v", err)
	}
	bpm := buffer.NewBufferPoolManager(8, dm)
	cat, err := catalog.Open(bpm)
	if err != nil {
		t.Fatalf("Open %v", err)
	}
	table, err := cat.CreateTable("users", testSchema)
	if err != nil {
		t.Fatalf("CreateTable: %v", err)
	}
	rid, err := table.InsertTuple(row(7, "alice", true))
	if err != nil {
		t.Fatalf("InsertTuple: %v", err)
	}
	tree, err := index.CreateBPlusTree(bpm)
	if err != nil {
		t.Fatalf("CreateBPlusTree: %v", err)
	}
	if err := cat.CreateIndex("users", "idx_id", "id", tree.MetaPageID()); err != nil {
		t.Fatalf("CreateIndex: %v", err)
	}
	entries, err := cat.ListIndexes("users")
	if err != nil {
		t.Fatalf("ListIndexes: %v", err)
	}
	if len(entries) != 1 || entries[0].Name != "idx_id" || entries[0].Column != "id" || entries[0].MetaPageID != tree.MetaPageID() {
		t.Fatalf("ListIndexes = %v, want [idx_id on id @ %d]", entries, tree.MetaPageID())
	}
	// CreateIndex filled the tree from the rows already in the table.
	stored, ok, err := tree.Get(7)
	if err != nil || !ok || stored != rid {
		t.Fatalf("tree.Get(7) = (%v, %v, %v), want (%v, true, nil)", stored, ok, err, rid)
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
	stored, ok, err = tree2.Get(7)
	if err != nil || !ok || stored != rid {
		t.Fatalf("Get(7) after restart = (%v, %v, %v), want (%v, true, nil)", stored, ok, err, rid)
	}
	// The reopened table handle must keep maintaining the reopened index.
	table2, err := cat2.OpenTable("users")
	if err != nil {
		t.Fatalf("OpenTable after restart: %v", err)
	}
	rid2, err := table2.InsertTuple(row(8, "bob", false))
	if err != nil {
		t.Fatalf("InsertTuple after restart: %v", err)
	}
	stored, ok, err = tree2.Get(8)
	if err != nil || !ok || stored != rid2 {
		t.Fatalf("Get(8) after insert through reopened table = (%v, %v, %v), want (%v, true, nil)", stored, ok, err, rid2)
	}
}

func TestCreateIndexValidation(t *testing.T) {
	env := mustOpenEnv(t, 8)
	tree, err := index.CreateBPlusTree(env.bpm)
	if err != nil {
		t.Fatalf("CreateBPlusTree: %v", err)
	}
	if err := env.catalog.CreateIndex("t", "", "id", tree.MetaPageID()); err == nil {
		t.Fatalf("empty index name must be rejected")
	}
	if err := env.catalog.CreateIndex("nope", "idx", "id", tree.MetaPageID()); err == nil {
		t.Fatalf("index on a missing table must be rejected")
	}
	if err := env.catalog.CreateIndex("t", "idx_x", "nope", tree.MetaPageID()); !errors.Is(err, catalog.ErrInvalidIndexColumn) {
		t.Fatalf("index on a missing column err = %v, want ErrInvalidIndexColumn", err)
	}
	if err := env.catalog.CreateIndex("t", "idx_name", "name", tree.MetaPageID()); !errors.Is(err, catalog.ErrInvalidIndexColumn) {
		t.Fatalf("index on a VARCHAR column err = %v, want ErrInvalidIndexColumn", err)
	}
	if err := env.catalog.CreateIndex("t", "idx_id", "id", tree.MetaPageID()); err != nil {
		t.Fatalf("CreateIndex: %v", err)
	}
	if err := env.catalog.CreateIndex("t", "idx_id", "id", tree.MetaPageID()); err == nil {
		t.Fatalf("duplicate index name must be rejected")
	}
	tree2, err := index.CreateBPlusTree(env.bpm)
	if err != nil {
		t.Fatalf("second CreateBPlusTree: %v", err)
	}
	if err := env.catalog.CreateIndex("t", "idx_id_2", "id", tree2.MetaPageID()); err == nil {
		t.Fatalf("a second index on the same column must be rejected")
	}
	// A table with two INT columns can carry one index per column.
	if _, err := env.catalog.CreateTable("pairs", twoIntSchema); err != nil {
		t.Fatalf("CreateTable pairs: %v", err)
	}
	tree3, err := index.CreateBPlusTree(env.bpm)
	if err != nil {
		t.Fatalf("third CreateBPlusTree: %v", err)
	}
	if err := env.catalog.CreateIndex("pairs", "idx_b", "b", tree3.MetaPageID()); err != nil {
		t.Fatalf("CreateIndex on second INT column: %v", err)
	}
	tree4, err := index.CreateBPlusTree(env.bpm)
	if err != nil {
		t.Fatalf("fourth CreateBPlusTree: %v", err)
	}
	if err := env.catalog.CreateIndex("pairs", "idx_a", "a", tree4.MetaPageID()); err != nil {
		t.Fatalf("CreateIndex on first INT column: %v", err)
	}
	entries, err := env.catalog.ListIndexes("pairs")
	if err != nil || len(entries) != 2 || entries[0].Column != "b" || entries[1].Column != "a" {
		t.Fatalf("ListIndexes(pairs) = %v (err %v), want two entries b then a", entries, err)
	}
	if err := env.catalog.DropIndex("pairs", "idx_a"); err != nil {
		t.Fatalf("DropIndex: %v", err)
	}
	if err := env.catalog.DropIndex("pairs", "idx_a"); err == nil {
		t.Fatalf("dropping a missing index must fail")
	}
}

func TestDropTableAlsoForgetsItsIndexes(t *testing.T) {
	env := mustOpenEnv(t, 8)
	tree, err := index.CreateBPlusTree(env.bpm)
	if err != nil {
		t.Fatalf("CreateBPlusTree: %v", err)
	}
	if err := env.catalog.CreateIndex("t", "idx_id", "id", tree.MetaPageID()); err != nil {
		t.Fatalf("CreateIndex: %v", err)
	}
	if err := env.catalog.DropTable("t"); err != nil {
		t.Fatalf("DropTable: %v", err)
	}
	if _, err := env.catalog.OpenIndex("t", "idx_id"); err == nil {
		t.Fatalf("OpenIndex on a dropped table must fail")
	}
}

var twoIntSchema = types.NewSchema(
	types.Column{Name: "a", Type: types.TypeInt},
	types.Column{Name: "b", Type: types.TypeInt},
)
