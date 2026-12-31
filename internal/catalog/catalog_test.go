package catalog

import (
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/buffer"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/common"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/storage"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/types"
)

type dbEnv struct {
	path string
	dm   *storage.DiskManager
	bpm  *buffer.BufferPoolManager
	cat  *Catalog
}

func openDB(t *testing.T, path string, poolSize int) *dbEnv {
	t.Helper()
	dm, err := storage.OpenDiskManager(path)
	if err != nil {
		t.Fatalf("OpenDiskManager: %v", err)
	}
	bpm := buffer.NewBufferPoolManager(poolSize, dm)
	cat, err := Open(bpm)
	if err != nil {
		_ = dm.Close()
		t.Fatalf("catalog.Open: %v", err)
	}
	env := &dbEnv{path: path, dm: dm, bpm: bpm, cat: cat}
	t.Cleanup(func() { _ = dm.Close() })
	return env
}

// reopen flushes, closes the file and opens a brand-new disk manager, buffer
// pool and catalog over the same path. Nothing is carried over in memory.
func (e *dbEnv) reopen(t *testing.T, poolSize int) *dbEnv {
	t.Helper()
	if err := e.bpm.FlushAllPages(); err != nil {
		t.Fatalf("FlushAllPages: %v", err)
	}
	if err := e.dm.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	return openDB(t, e.path, poolSize)
}

func usersSchema() *types.Schema {
	return types.NewSchema(
		types.Column{Name: "id", Type: types.TypeInt},
		types.Column{Name: "name", Type: types.TypeVarchar},
		types.Column{Name: "active", Type: types.TypeBool},
	)
}

func userTuple(id int64, name string, active bool) types.Tuple {
	return types.NewTuple(types.IntValue(id), types.VarcharValue(name), types.BoolValue(active))
}

func tupleStrings(t *testing.T, tups []types.Tuple) []string {
	t.Helper()
	out := make([]string, 0, len(tups))
	for _, tu := range tups {
		vals := tu.Values()
		parts := make([]string, len(vals))
		for i, v := range vals {
			parts[i] = v.String()
		}
		out = append(out, strings.Join(parts, "|"))
	}
	return out
}

func TestFreshCatalogIsEmptyAndUsesPageZero(t *testing.T) {
	env := openDB(t, filepath.Join(t.TempDir(), "fresh.db"), 4)
	if got := env.cat.ListTables(); len(got) != 0 {
		t.Fatalf("fresh catalog lists %v, want none", got)
	}
	if got := env.bpm.NumPages(); got != 1 {
		t.Fatalf("fresh database has %d pages, want 1 (the catalog page)", got)
	}
}

func TestCreateTableInsertAndReopen(t *testing.T) {
	env := openDB(t, filepath.Join(t.TempDir(), "users.db"), 4)
	tbl, err := env.cat.CreateTable("users", usersSchema())
	if err != nil {
		t.Fatalf("CreateTable: %v", err)
	}
	if tbl.FirstPageID() != 1 {
		t.Fatalf("first table heap starts at page %d, want 1 (page 0 is the catalog)", tbl.FirstPageID())
	}
	rows := []types.Tuple{
		userTuple(1, "alice", true),
		userTuple(2, "bob", false),
		userTuple(3, "carol", true),
	}
	for i, row := range rows {
		if _, err := tbl.InsertTuple(row); err != nil {
			t.Fatalf("InsertTuple(%d): %v", i, err)
		}
	}

	// Reopen from disk: the catalog must find the table and its heap.
	env2 := env.reopen(t, 4)
	if got := env2.cat.ListTables(); !reflect.DeepEqual(got, []string{"users"}) {
		t.Fatalf("ListTables after reopen = %v, want [users]", got)
	}
	if !env2.cat.HasTable("users") {
		t.Fatalf("HasTable(users) = false after reopen")
	}
	reopened, err := env2.cat.OpenTable("users")
	if err != nil {
		t.Fatalf("OpenTable(users): %v", err)
	}
	if reopened.FirstPageID() != tbl.FirstPageID() {
		t.Fatalf("firstPageID after reopen = %d, want %d", reopened.FirstPageID(), tbl.FirstPageID())
	}
	if reopened.Schema().ColumnCount() != 3 {
		t.Fatalf("schema after reopen has %d columns, want 3", reopened.Schema().ColumnCount())
	}
	if col := reopened.Schema().ColumnAt(1); col.Name != "name" || col.Type != types.TypeVarchar {
		t.Fatalf("column 1 after reopen = %+v, want name VARCHAR", col)
	}
	if _, err := reopened.InsertTuple(userTuple(4, "dave", true)); err != nil {
		t.Fatalf("InsertTuple after reopen: %v", err)
	}

	var got []types.Tuple
	if err := reopened.Scan(func(_ common.RID, tuple types.Tuple) bool {
		got = append(got, tuple)
		return true
	}); err != nil {
		t.Fatalf("Scan: %v", err)
	}
	want := []string{`1|"alice"|true`, `2|"bob"|false`, `3|"carol"|true`, `4|"dave"|true`}
	if diff := tupleStrings(t, got); !reflect.DeepEqual(diff, want) {
		t.Fatalf("rows after reopen = %v, want %v", diff, want)
	}
}

func TestCreateTableRejectsBadInput(t *testing.T) {
	env := openDB(t, filepath.Join(t.TempDir(), "bad.db"), 4)
	valid := usersSchema()
	if _, err := env.cat.CreateTable("users", valid); err != nil {
		t.Fatalf("CreateTable(users): %v", err)
	}
	pagesBefore := env.bpm.NumPages()

	cases := []struct {
		name   string
		table  string
		schema *types.Schema
		want   error
	}{
		{"duplicate", "users", valid, ErrTableExists},
		{"empty name", "", valid, ErrInvalidTableName},
		{"nil schema", "t1", nil, ErrInvalidSchema},
		{"no columns", "t2", types.NewSchema(), ErrInvalidSchema},
		{"empty column name", "t3", types.NewSchema(types.Column{Name: "", Type: types.TypeInt}), ErrInvalidSchema},
		{"duplicate column", "t4", types.NewSchema(
			types.Column{Name: "id", Type: types.TypeInt},
			types.Column{Name: "id", Type: types.TypeVarchar},
		), ErrInvalidSchema},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := env.cat.CreateTable(tc.table, tc.schema); !errors.Is(err, tc.want) {
				t.Fatalf("CreateTable(%q) err = %v, want %v", tc.table, err, tc.want)
			}
		})
	}
	if got := env.cat.ListTables(); !reflect.DeepEqual(got, []string{"users"}) {
		t.Fatalf("ListTables = %v, want [users]", got)
	}
	if got := env.bpm.NumPages(); got != pagesBefore {
		t.Fatalf("failed CreateTable calls changed page count from %d to %d", pagesBefore, got)
	}
}

func TestTableRejectsTupleThatDoesNotMatchSchema(t *testing.T) {
	env := openDB(t, filepath.Join(t.TempDir(), "types.db"), 4)
	tbl, err := env.cat.CreateTable("users", usersSchema())
	if err != nil {
		t.Fatalf("CreateTable: %v", err)
	}
	if _, err := tbl.InsertTuple(types.NewTuple(types.IntValue(1), types.VarcharValue("a"))); !errors.Is(err, types.ErrColumnCountMismatch) {
		t.Fatalf("too few columns: err = %v, want ErrColumnCountMismatch", err)
	}
	if _, err := tbl.InsertTuple(types.NewTuple(types.VarcharValue("oops"), types.VarcharValue("a"), types.BoolValue(true))); !errors.Is(err, types.ErrTypeMismatch) {
		t.Fatalf("wrong type: err = %v, want ErrTypeMismatch", err)
	}
}

func TestDropTablePersists(t *testing.T) {
	env := openDB(t, filepath.Join(t.TempDir(), "drop.db"), 4)
	intSchema := types.NewSchema(types.Column{Name: "id", Type: types.TypeInt})
	if _, err := env.cat.CreateTable("a", intSchema); err != nil {
		t.Fatalf("CreateTable(a): %v", err)
	}
	if _, err := env.cat.CreateTable("b", usersSchema()); err != nil {
		t.Fatalf("CreateTable(b): %v", err)
	}
	if err := env.cat.DropTable("a"); err != nil {
		t.Fatalf("DropTable(a): %v", err)
	}
	if err := env.cat.DropTable("a"); !errors.Is(err, ErrTableNotFound) {
		t.Fatalf("second DropTable(a) err = %v, want ErrTableNotFound", err)
	}
	if _, err := env.cat.OpenTable("a"); !errors.Is(err, ErrTableNotFound) {
		t.Fatalf("OpenTable(a) after drop err = %v, want ErrTableNotFound", err)
	}

	env2 := env.reopen(t, 4)
	if got := env2.cat.ListTables(); !reflect.DeepEqual(got, []string{"b"}) {
		t.Fatalf("ListTables after reopen = %v, want [b]", got)
	}
	tbl, err := env2.cat.OpenTable("b")
	if err != nil {
		t.Fatalf("OpenTable(b) after reopen: %v", err)
	}
	if _, err := tbl.InsertTuple(userTuple(7, "gina", true)); err != nil {
		t.Fatalf("InsertTuple into b after reopen: %v", err)
	}

	// Reusing the freed name must work once the old entry is gone.
	if _, err := env2.cat.CreateTable("a", intSchema); err != nil {
		t.Fatalf("CreateTable(a) again: %v", err)
	}
	if got := env2.cat.ListTables(); !reflect.DeepEqual(got, []string{"b", "a"}) {
		t.Fatalf("ListTables = %v, want [b a]", got)
	}
}

func TestCatalogFullRejectsWithoutSideEffects(t *testing.T) {
	env := openDB(t, filepath.Join(t.TempDir(), "full.db"), 4)
	schema := types.NewSchema(types.Column{Name: "id", Type: types.TypeInt})

	created := 0
	var fullName string
	for i := 0; i < 100; i++ {
		name := fmt.Sprintf("table_%02d_%s", i, strings.Repeat("x", 200))
		_, err := env.cat.CreateTable(name, schema)
		if errors.Is(err, ErrCatalogFull) {
			fullName = name
			break
		}
		if err != nil {
			t.Fatalf("CreateTable(%d): %v", i, err)
		}
		created++
	}
	if fullName == "" {
		t.Fatalf("catalog never reported ErrCatalogFull after %d tables", created)
	}
	if created == 0 || created >= 100 {
		t.Fatalf("created %d tables before the page filled up, expected a handful", created)
	}
	if env.cat.HasTable(fullName) {
		t.Fatalf("table %q was registered even though CreateTable failed", fullName)
	}
	if got := len(env.cat.ListTables()); got != created {
		t.Fatalf("ListTables has %d entries, want %d", got, created)
	}
	// The capacity check runs before the heap is created, so the file must
	// contain exactly one catalog page plus one first page per live table.
	if got, want := env.bpm.NumPages(), 1+created; got != want {
		t.Fatalf("page count = %d, want %d (no leaked page for the failed table)", got, want)
	}

	// Dropping a table must free catalog space for a new one.
	if err := env.cat.DropTable(fmt.Sprintf("table_00_%s", strings.Repeat("x", 200))); err != nil {
		t.Fatalf("DropTable: %v", err)
	}
	if _, err := env.cat.CreateTable(fullName, schema); err != nil {
		t.Fatalf("CreateTable after drop: %v", err)
	}
}

func TestCorruptCatalogPageIsRejected(t *testing.T) {
	path := filepath.Join(t.TempDir(), "corrupt.db")
	env := openDB(t, path, 4)
	if _, err := env.cat.CreateTable("users", usersSchema()); err != nil {
		t.Fatalf("CreateTable: %v", err)
	}
	if err := env.bpm.FlushAllPages(); err != nil {
		t.Fatalf("FlushAllPages: %v", err)
	}
	if err := env.dm.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Overwrite the magic bytes of page 0 directly through the disk manager.
	dm, err := storage.OpenDiskManager(path)
	if err != nil {
		t.Fatalf("OpenDiskManager: %v", err)
	}
	p := storage.NewPage()
	if err := dm.ReadPage(0, p); err != nil {
		t.Fatalf("ReadPage(0): %v", err)
	}
	p.Data()[0] = 'X'
	if err := dm.WritePage(0, p); err != nil {
		t.Fatalf("WritePage(0): %v", err)
	}
	if err := dm.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	dm2, err := storage.OpenDiskManager(path)
	if err != nil {
		t.Fatalf("reopen DiskManager: %v", err)
	}
	defer dm2.Close()
	if _, err := Open(buffer.NewBufferPoolManager(4, dm2)); !errors.Is(err, ErrCorruptCatalog) {
		t.Fatalf("Open on corrupted catalog err = %v, want ErrCorruptCatalog", err)
	}
}
