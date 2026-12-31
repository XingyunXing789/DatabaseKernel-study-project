package storage

import (
	"testing"

	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/common"
)

func TestNewPageIsZeroFilled(t *testing.T) {
	p := NewPage()
	if got := len(p.Data()); got != common.PageSize {
		t.Fatalf("page size = %d, want %d", got, common.PageSize)
	}
	for i, b := range p.Data() {
		if b != 0 {
			t.Fatalf("byte %d = %d, want 0", i, b)
		}
	}
}

func TestResetZeroesPage(t *testing.T) {
	p := NewPage()
	for i := range p.Data() {
		p.Data()[i] = 0xAB
	}
	p.Reset()
	for i, b := range p.Data() {
		if b != 0 {
			t.Fatalf("byte %d = %d after Reset, want 0", i, b)
		}
	}
}
