package executor

import (
	"errors"
	"fmt"

	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/common"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/table"
	"github.com/XingyunXing789/DatabaseKernel-study-project/internal/types"
)

// IndexSource is what an index scan needs from a stored table: the schema,
// a lookup that tells whether a column is indexed, an ordered range scan
// over an index that yields RIDs, and a RID-based row fetch for the tuples
// themselves. catalog.Table implements it.
type IndexSource interface {
	Schema() *types.Schema
	IndexOn(column string) (indexName string, ok bool)
	ScanIndex(indexName string, lo, hi int64, fn func(common.RID) bool) error
	GetTuple(rid common.RID) (types.Tuple, error)
}

// IndexScanExec reads the rows whose indexed INT column lies in [lo, hi],
// in ascending key order. It is the index-driven alternative to SeqScanExec:
// instead of walking every page of the heap, it asks the B+ tree for the
// matching RIDs and fetches only those rows.
//
// Contract:
//   - Init collects the matching RIDs from the index (RIDs only, never whole
//     rows) and resets the position; Init may be called again to rescan.
//   - Next fetches one row per call by RID, so a parent Limit stops heap
//     fetches early even though the index range was already resolved.
//   - lo > hi is an empty range: Next immediately reports ErrIteratorDone.
//   - A RID whose row no longer exists (an index entry lagging behind a
//     write that bypassed Table) is skipped, never returned as a broken row.
//   - The output schema is the table schema, and the RID of each tuple is
//     returned so Delete and Update can act on the row.
type IndexScanExec struct {
	source    IndexSource
	indexName string
	lo, hi    int64
	rids      []common.RID
	pos       int
}

// NewIndexScan builds a scan over indexName for keys in [lo, hi].
func NewIndexScan(source IndexSource, indexName string, lo, hi int64) *IndexScanExec {
	return &IndexScanExec{source: source, indexName: indexName, lo: lo, hi: hi}
}

// Schema implements Executor: the scan output is the table schema.
func (s *IndexScanExec) Schema() *types.Schema { return s.source.Schema() }

// Init implements Executor: it resolves the key range to RIDs through the
// B+ tree and rewinds the cursor.
func (s *IndexScanExec) Init() error {
	s.rids = s.rids[:0]
	s.pos = 0
	if s.lo > s.hi {
		return nil
	}
	return s.source.ScanIndex(s.indexName, s.lo, s.hi, func(rid common.RID) bool {
		s.rids = append(s.rids, rid)
		return true
	})
}

// Next implements Executor.
func (s *IndexScanExec) Next() (types.Tuple, common.RID, error) {
	for s.pos < len(s.rids) {
		rid := s.rids[s.pos]
		s.pos++
		tuple, err := s.source.GetTuple(rid)
		if errors.Is(err, table.ErrTupleNotFound) {
			// Defensive: the index pointed at a row that is gone. A table
			// written through catalog.Table never produces this.
			continue
		}
		if err != nil {
			return types.Tuple{}, common.InvalidRID, fmt.Errorf("index scan %q fetch %s: %w", s.indexName, rid, err)
		}
		return tuple, rid, nil
	}
	return types.Tuple{}, common.InvalidRID, ErrIteratorDone
}

// Source returns the table the scan reads from.
func (s *IndexScanExec) Source() IndexSource { return s.source }

// IndexName returns the index this scan drives.
func (s *IndexScanExec) IndexName() string { return s.indexName }

// Lower returns the inclusive lower key bound.
func (s *IndexScanExec) Lower() int64 { return s.lo }

// Upper returns the inclusive upper key bound.
func (s *IndexScanExec) Upper() int64 { return s.hi }
