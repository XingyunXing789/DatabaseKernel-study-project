package executor

import (
	"fmt"

	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/common"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/table"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/types"
)

// ValuesExec emits a fixed list of tuples. It is the bottom of a pipeline
// when the input is given directly (for example INSERT INTO t VALUES ...).
type ValuesExec struct {
	schema *types.Schema
	tuples []types.Tuple
	pos    int
}

// NewValuesExec builds a source over already-built tuples. Every tuple must
// match schema.
func NewValuesExec(schema *types.Schema, tuples []types.Tuple) (*ValuesExec, error) {
	for i, t := range tuples {
		if t.Len() != schema.ColumnCount() {
			return nil, fmt.Errorf("values row %d has %d values, schema has %d columns",
				i, t.Len(), schema.ColumnCount())
		}
	}
	return &ValuesExec{schema: schema, tuples: tuples}, nil
}

// Schema implements Executor.
func (v *ValuesExec) Schema() *types.Schema { return v.schema }

// Init implements Executor: it restarts emission from the first row.
func (v *ValuesExec) Init() error {
	v.pos = 0
	return nil
}

// Next implements Executor.
func (v *ValuesExec) Next() (types.Tuple, common.RID, error) {
	if v.pos >= len(v.tuples) {
		return types.Tuple{}, common.InvalidRID, ErrIteratorDone
	}
	t := v.tuples[v.pos]
	v.pos++
	return t, common.InvalidRID, nil
}

// SeqScanExec reads every live row of a stored table, one tuple per Next
// call, through the heap's lazy iterator.
//
// Contract:
//   - Only one page of the heap is pinned at a time.
//   - The RID of each tuple is returned, so parents can delete or update
//     the row it came from.
//   - A row deleted after the iterator passed it is already visible; a row
//     deleted on a page the iterator has not reached yet is skipped (its
//     slot becomes a tombstone before the iterator loads that page).
type SeqScanExec struct {
	source ScanSource
	iter   *table.HeapIterator
}

// NewSeqScan builds a scan over source.
func NewSeqScan(source ScanSource) *SeqScanExec {
	return &SeqScanExec{source: source}
}

// Schema implements Executor: the scan output is the table schema.
func (s *SeqScanExec) Schema() *types.Schema { return s.source.Schema() }

// Source returns the table the scan reads from.
func (s *SeqScanExec) Source() ScanSource { return s.source }

// Init implements Executor: it starts a fresh iteration from the first page.
func (s *SeqScanExec) Init() error {
	s.iter = s.source.Iter()
	return nil
}

// Next implements Executor.
func (s *SeqScanExec) Next() (types.Tuple, common.RID, error) {
	rid, record, ok, err := s.iter.Next()
	if err != nil {
		return types.Tuple{}, common.InvalidRID, err
	}
	if !ok {
		return types.Tuple{}, common.InvalidRID, ErrIteratorDone
	}
	tuple, err := types.DecodeTuple(s.source.Schema(), record)
	if err != nil {
		return types.Tuple{}, common.InvalidRID, fmt.Errorf("scan hit undecodable record at %s: %w", rid, err)
	}
	return tuple, rid, nil
}
