// Package storage implements the on-disk storage layer: the fixed-size page
// and the disk manager that moves pages between memory and one database file.
package storage

import "github.com/XingyunXing789/DatabaseKernel-study-project/internal/common"

// Page is the unit of I/O, caching and eviction: a fixed 4KB byte block.
// Its layout is deliberately empty for now; concrete page types (table page,
// B+ tree page, ...) will interpret these bytes in later phases.
type Page struct {
	data [common.PageSize]byte
}

// NewPage returns a zero-filled page.
func NewPage() *Page {
	return &Page{}
}

// Data exposes the raw 4KB buffer for reading and writing.
func (p *Page) Data() []byte {
	return p.data[:]
}

// Reset zeroes all bytes in the page.
func (p *Page) Reset() {
	clear(p.data[:])
}
