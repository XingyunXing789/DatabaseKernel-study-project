package index

import (
	"fmt"
	"math/rand"
	"path/filepath"
	"strings"
	"testing"

	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/buffer"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/catalog"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/common"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/storage"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/types"
)

// fetchCount returns how many FetchPage calls the buffer pool has served so
// far (a hit or a miss both pin one page, so each is one page access).
func fetchCount(bpm *buffer.BufferPoolManager) int {
	s := bpm.Stats()
	return s.Hits + s.Misses
}

// measureHeapScan fetches every table page once to find a row by id.
func measureHeapScan(t *testing.T, bpm *buffer.BufferPoolManager, tbl *catalog.Table, id int64) int {
	t.Helper()
	before := fetchCount(bpm)
	found := false
	if err := tbl.Scan(func(_ common.RID, tuple types.Tuple) bool {
		v, err := tuple.ValueAt(0)
		if err != nil {
			t.Fatalf("ValueAt(0): %v", err)
		}
		if n, _ := v.AsInt(); n == id {
			found = true
			return false
		}
		return true
	}); err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if !found {
		t.Fatalf("row id=%d not found by heap scan", id)
	}
	return fetchCount(bpm) - before
}

// TestMeasurePointLookupAgainstHeapScan compares the real page accesses of
// an index point lookup with a full heap scan over the same 5,000 rows.
func TestMeasurePointLookupAgainstHeapScan(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cost.db")
	dm, err := storage.OpenDiskManager(path)
	if err != nil {
		t.Fatalf("OpenDiskManager: %v", err)
	}
	defer dm.Close()
	bpm := buffer.NewBufferPoolManager(32, dm)
	cat, err := catalog.Open(bpm)
	if err != nil {
		t.Fatalf("catalog.Open: %v", err)
	}
	schema := types.NewSchema(
		types.Column{Name: "id", Type: types.TypeInt},
		types.Column{Name: "payload", Type: types.TypeVarchar},
	)
	tbl, err := cat.CreateTable("items", schema)
	if err != nil {
		t.Fatalf("CreateTable: %v", err)
	}
	tree, err := CreateBPlusTree(bpm)
	if err != nil {
		t.Fatalf("CreateBPlusTree: %v", err)
	}

	const rows = 5000
	payload := types.VarcharValue(strings.Repeat("p", 100))
	for i := 0; i < rows; i++ {
		rid, err := tbl.InsertTuple(types.NewTuple(types.IntValue(int64(i)), payload))
		if err != nil {
			t.Fatalf("InsertTuple(%d): %v", i, err)
		}
		if err := tree.Insert(int64(i), rid); err != nil {
			t.Fatalf("tree.Insert(%d): %v", i, err)
		}
	}
	if err := bpm.FlushAllPages(); err != nil {
		t.Fatalf("FlushAllPages: %v", err)
	}
	height, err := tree.Height()
	if err != nil {
		t.Fatalf("Height: %v", err)
	}

	// Heap scan: touches every page of the table once.
	heapFetches := measureHeapScan(t, bpm, tbl, rows/2)

	// Index lookup: root-to-leaf descent, averaged over random keys.
	const probes = 200
	rng := rand.New(rand.NewSource(1))
	before := fetchCount(bpm)
	for i := 0; i < probes; i++ {
		key := int64(rng.Intn(rows))
		if _, ok, err := tree.Get(key); err != nil || !ok {
			t.Fatalf("Get(%d) = ok:%v err:%v", key, ok, err)
		}
	}
	indexFetches := float64(fetchCount(bpm)-before) / probes

	t.Logf("MEASURED rows=%d heap_scan_page_fetches=%d index_fetches_per_lookup=%.2f height=%d",
		rows, heapFetches, indexFetches, height)
	if indexFetches > float64(height) {
		t.Fatalf("index lookup fetched %.2f pages per probe, want <= height %d", indexFetches, height)
	}
	if heapFetches <= int(indexFetches)*10 {
		t.Fatalf("heap scan fetched %d pages, index lookup %.2f; expected the index to be an order of magnitude cheaper", heapFetches, indexFetches)
	}
}

// TestMeasureHeightGrowth records the real tree height as the key count grows.
func TestMeasureHeightGrowth(t *testing.T) {
	for _, n := range []int{100, 1000, 10000, 50000} {
		path := filepath.Join(t.TempDir(), fmt.Sprintf("h%d.db", n))
		dm, err := storage.OpenDiskManager(path)
		if err != nil {
			t.Fatalf("OpenDiskManager: %v", err)
		}
		bpm := buffer.NewBufferPoolManager(16, dm)
		tree, err := CreateBPlusTree(bpm)
		if err != nil {
			t.Fatalf("CreateBPlusTree: %v", err)
		}
		for k := 0; k < n; k++ {
			if err := tree.Insert(int64(k), ridFor(k)); err != nil {
				t.Fatalf("Insert(%d): %v", k, err)
			}
		}
		height, err := tree.Height()
		if err != nil {
			t.Fatalf("Height: %v", err)
		}
		t.Logf("MEASURED_HEIGHT keys=%d height=%d", n, height)
		if err := dm.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
	}
}
