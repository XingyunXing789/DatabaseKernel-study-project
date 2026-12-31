package storage

import (
	"errors"
	"fmt"
	"io"
	"os"
	"sync"

	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/common"
)

// ErrPageOutOfRange is returned when an operation targets a page id that
// has never been allocated.
var ErrPageOutOfRange = errors.New("storage: page id out of range")

// ErrAllocateFailed is returned when the file could not be extended for a
// newly allocated page.
var ErrAllocateFailed = errors.New("storage: allocate page failed")

// DiskManager owns one database file and moves fixed-size pages between
// memory and disk. It is the only component that touches the file directly;
// upper layers reach disk only through it.
type DiskManager struct {
	path       string
	mu         sync.Mutex
	file       *os.File
	nextPageID common.PageID
}

// OpenDiskManager opens an existing database file or creates a new one.
// The file size must be a multiple of PageSize; the number of pages that
// already fit in the file becomes the initial allocation counter.
func OpenDiskManager(path string) (*DiskManager, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	size := info.Size()
	if size%common.PageSize != 0 {
		_ = f.Close()
		return nil, fmt.Errorf("storage: file %q has size %d, which is not a multiple of %d",
			path, size, common.PageSize)
	}
	return &DiskManager{
		path:       path,
		file:       f,
		nextPageID: common.PageID(size / common.PageSize),
	}, nil
}

// Path returns the database file path. It lets callers reopen the same file
// (for restart tests) without keeping the path around themselves.
func (dm *DiskManager) Path() string { return dm.path }

// AllocatePage returns a fresh page id and records it as allocated.
// Allocation is monotonic: ids are never reused.
//
// The file is extended immediately so the new page physically exists as
// zeros, even if it is never written. OpenDiskManager derives the page
// count from the file size, so without this extension a page that was
// allocated but not written would silently disappear after reopening.
func (dm *DiskManager) AllocatePage() (common.PageID, error) {
	dm.mu.Lock()
	defer dm.mu.Unlock()

	id := dm.nextPageID
	if err := dm.file.Truncate(int64(id+1) * common.PageSize); err != nil {
		return common.InvalidPageID, fmt.Errorf("%w: page %d: %v", ErrAllocateFailed, id, err)
	}
	dm.nextPageID++
	return id, nil
}

// NumPages returns how many pages have been allocated so far.
func (dm *DiskManager) NumPages() int {
	dm.mu.Lock()
	defer dm.mu.Unlock()
	return int(dm.nextPageID)
}

// ReadPage copies pageID into dst. If pageID was allocated but never
// written, dst is zero-filled. Reading an unallocated page is an error.
func (dm *DiskManager) ReadPage(pageID common.PageID, dst *Page) error {
	dm.mu.Lock()
	defer dm.mu.Unlock()

	if pageID < 0 || pageID >= dm.nextPageID {
		return fmt.Errorf("%w: page %d, num pages %d", ErrPageOutOfRange, pageID, dm.nextPageID)
	}

	buf := dst.Data()
	n, err := dm.file.ReadAt(buf, int64(pageID)*common.PageSize)
	if err == nil {
		return nil
	}
	if errors.Is(err, io.EOF) {
		if n == 0 {
			// Allocated but never written: the file is still shorter than
			// this page's offset. Treat it as an empty (zero) page.
			clear(buf)
			return nil
		}
		return fmt.Errorf("storage: short read on page %d: got %d of %d bytes",
			pageID, n, len(buf))
	}
	return err
}

// WritePage writes src to pageID. Writing an unallocated page is an error.
func (dm *DiskManager) WritePage(pageID common.PageID, src *Page) error {
	dm.mu.Lock()
	defer dm.mu.Unlock()

	if pageID < 0 || pageID >= dm.nextPageID {
		return fmt.Errorf("%w: page %d, num pages %d", ErrPageOutOfRange, pageID, dm.nextPageID)
	}

	_, err := dm.file.WriteAt(src.Data(), int64(pageID)*common.PageSize)
	return err
}

// Flush asks the operating system to persist all written pages to disk.
func (dm *DiskManager) Flush() error {
	dm.mu.Lock()
	defer dm.mu.Unlock()
	return dm.file.Sync()
}

// Close flushes and closes the database file.
func (dm *DiskManager) Close() error {
	dm.mu.Lock()
	defer dm.mu.Unlock()
	if err := dm.file.Sync(); err != nil {
		_ = dm.file.Close()
		return err
	}
	return dm.file.Close()
}
