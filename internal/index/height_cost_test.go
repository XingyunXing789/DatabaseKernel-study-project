package index

import (
	"fmt"
	"path/filepath"
	"testing"

	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/buffer"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/storage"
)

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
