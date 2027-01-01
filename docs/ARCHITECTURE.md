# Reference Architecture Notes (BusTub)

This project re-implements the ideas of cmu-db/bustub in our own code.
This file records the reference architecture we learn from. It is a map for
understanding, NOT code to copy.

## High-level layering

```
        SQL string
            |
  +-------------------+
  | Front-end          |  parse -> bind -> logical plan
  +-------------------+
            |
  +-------------------+
  | Optimizer          |  rule-based rewrites (predicate pushdown, ...)
  +-------------------+
            |
  +-------------------+
  | Execution engine   |  Volcano iterator model, pull-based operators
  +-------------------+
        |         |
  +---------+ +----------------+
  | Catalog | | B+ tree index  |
  +---------+ +----------------+
            |
  +-------------------+
  | Buffer pool        |  LRU-K, page pin/unpin, dirty tracking
  +-------------------+
            |
  +-------------------+
  | Disk manager       |  4KB pages in a single database file
  +-------------------+
```

Concurrency control (2PL lock manager, MVCC) and recovery (WAL) cut across
all layers above the buffer pool.

## Module responsibilities (reference)

| Module | Responsibility | Key abstractions |
|---|---|---|
| `common` / `util` | Shared types and helpers | page id, RID, exceptions, config |
| `type` | Value/Column/Tuple type system | fixed-width values, schema |
| `container` | Generic data structure shells | hash table, B+ tree skeletons |
| `storage/page` | On-disk and in-memory page layouts | table pages, header pages, B+ tree pages |
| `buffer` | Caching layer between memory and disk | DiskManager, BufferPoolManager, LRUKReplacer, PageGuard |
| `storage/index` | Secondary index over tables | B+ tree with latch crabbing |
| `catalog` | Metadata about tables and indexes | table name -> schema, index info |
| `expression` | Tuple-level computations | comparisons, arithmetic, aggregates |
| `optimizer` | Logical plan rewrites | predicate pushdown, column pruning, join elimination |
| `execution` | Physical query execution | SeqScan, Insert, Update, Delete, joins, aggregates, sort, limit, top-N |
| `concurrency` | Isolation between transactions | lock manager (2PL), transaction manager, MVCC |
| `recovery` | Durability | WAL, checkpoint, ARIES-style replay |

## Data flow of a query

1. SQL text is parsed and bound against the catalog into a logical plan.
2. The optimizer rewrites the logical plan (cheaper filters first, fewer
   columns carried, useless joins removed).
3. The plan is translated into a tree of physical operators (executors).
4. Executors pull tuples one at a time from their children (Volcano model).
5. Tuple access goes through the buffer pool; a miss reads the page from
   disk, a hit keeps it pinned in memory.
6. Index scans traverse the B+ tree instead of full table scans.

## Design invariants worth learning

- **Everything is a page.** The unit of I/O, caching, and eviction is one
  4KB page. Upper layers never read raw bytes from disk directly.
- **One path to disk.** All page access flows through the buffer pool, so
  caching, pinning, and dirty-writeback live in exactly one place.
- **Pull-based execution.** Each operator answers `Next()` with at most one
  tuple; composability comes from this single contract.
- **Metadata is data.** The catalog is queried like any table, which keeps
  the kernel small and uniform.
- **Contracts between layers.** Each layer exposes a narrow interface
  (page id + byte buffer; schema + tuple; plan node + iterator). That is
  what makes the system maintainable and extensible.

## Extension points (for future improvements)

- New operator: implement the executor interface + register in the planner.
- New index type: implement the index interface used by the catalog.
- New rewrite rule: plug into the optimizer pipeline.
- New replacer/eviction policy: implement the replacer interface.

## Mapping to this repository

| Reference layer | Our package | Status |
|---|---|---|
| `common` / `util` | `internal/common` | done (P0-P1) |
| `type` | `internal/types` (column types, schema, value, tuple encoding) | done (P3) |
| `storage/page`, disk side of `buffer` | `internal/storage` (`page.go`, `disk_manager.go`, `table_page.go`) | done (P1, P3) |
| table heap (`storage/table`) | `internal/table` | done (P3) |
| buffer pool | `internal/buffer` | done (P2) |
| `catalog` | `internal/catalog` | done (P3.5; v3 index entries with column name and write-path maintenance in P6) |
| `storage/index` | `internal/index` | done (P4, single-writer; latches come with P7) |
| `execution` | `internal/executor` | done (P5 core + `IndexScanExec` in P6) |
| `optimizer` | `internal/optimizer` | done (P6: predicate pushdown through Project, index selection; cost-based choice is next) |

## Our package contracts (as implemented)

| Package | Public surface | Hidden inside |
|---|---|---|
| `internal/storage` | `OpenDiskManager`, `AllocatePage`, `NumPages`, `ReadPage`, `WritePage`, `Flush`, `Close`; `FormatTablePage`, `OpenTablePage`, `InsertTuple`, `GetTuple`, `UpdateTuple`, `DeleteTuple`, `Compact`, `FreeSpace`, `TotalFreeSpace`, `MaxRecordSize` | file offset math (`pageID * PageSize`), bounds checks, file extension on allocation, zero-fill of unwritten pages, slotted page byte layout |
| `internal/buffer` | `NewBufferPoolManager`, `NewBufferPoolManagerWithK`, `FetchPage`, `NewPage`, `UnpinPage`, `FlushPage`, `FlushAllPages`, `FetchPageGuarded`, `NewPageGuarded`, `Stats`; `NewLRUKReplacerWithK`, `RecordAccess`, `SetEvictable`, `Remove`, `Evict`; `PageGuard` | frame placement, pin counts, dirty bits, k-distance computation, statistics counters |
| `internal/types` | `ColumnType` (`TypeInt`, `TypeBool`, `TypeVarchar`), `Column`, `Schema`, `Value`, `Tuple`, `Encode`, `DecodeTuple`, `EncodeSchema`, `DecodeSchema` | row byte encoding, type checks, truncation and trailing-byte checks, schema codec |
| `internal/table` | `CreateHeap`, `OpenHeap`, `FirstPageID`, `InsertTuple`, `GetTuple`, `DeleteTuple`, `UpdateTuple`, `Scan`, `InsertPageVisits` | page-chain walking, tail/free-page hints, new-page allocation and linking, record moving on growth |
| `internal/catalog` | `Open`, `CreateTable`, `OpenTable`, `DropTable`, `ListTables`, `HasTable`, `CreateIndex`, `OpenIndex`, `DropIndex`, `ListIndexes`; `Table.InsertTuple`, `GetTuple`, `DeleteTuple`, `UpdateTuple`, `Scan`, `Iter`, `IndexOn`, `ScanIndex` | catalog page byte layout (v3: index entries store index name, INT column name, meta page id), schema validation, capacity check with cloned probe, index build from heap, index maintenance and rollback on writes |
| `internal/index` | `CreateBPlusTree`, `OpenBPlusTree`, `MetaPageID`, `RootPageID`, `Height`, `Insert`, `Get`, `Delete`, `Scan` | node byte layout, separator rules, split/borrow/merge, root collapse, meta page updates; a handle caches its root page id |
| `internal/executor` | `Executor` interface, `ErrIteratorDone`; `NewValuesExec`, `NewSeqScan`, `NewIndexScan`, `NewFilter`, `NewProject`, `NewLimit`, `NewInsert`, `NewDelete`, `NewUpdate`; expressions `ColumnRef`, `Constant`, `Comparison`, `And`, `Not`; interfaces `ScanSource`, `IndexSource`, `InsertTarget`, `DeleteTarget`, `UpdateTarget`; child/predicate accessors used by the optimizer | pipeline wiring, pull-loop mechanics, one-shot count rows of write operators, lazy row fetch by RID |
| `internal/optimizer` | `Optimize`, `OptimizeWithSteps`, `Result`, `Step`, `RulePushdown`, `RuleIndexSelection` | bottom-up tree rewrite, expression remapping through projections, conjunct collection, index range extraction and bound intersection, opaque-expression guard |

Reading the buffer pool code, keep these invariants in mind:
1. `FetchPage` always returns a pinned page; every pin is released by exactly one `UnpinPage`.
2. A frame is evictable only when its pin count is zero.
3. A dirty frame is written back before the frame is reused; a clean frame is dropped as-is.
4. Dirty is sticky: only `FlushPage` / `FlushAllPages` clears it.
5. A `PageGuard` owns one pin; `Release` is idempotent and the page pointer is invalid after it.
6. Every allocated page has physical space in the file, so `NumPages` survives reopen.

Reading the table page code, keep these invariants in mind:
1. A live tuple owns exactly one slot, and the slot records its offset and size.
2. Tuples never overlap and always lie inside the page; slot indices never
   shrink, so an RID stays valid until the tuple is deleted or moved.
3. Deleting marks the slot as a tombstone (size -1); space is reclaimed when
   `Compact` repacks the data area, which `InsertTuple` triggers when needed.
4. `UpdateTuple` works in place only when the record does not grow; otherwise
   the heap inserts the new version first and deletes the old one, so RID changes.

Reading the catalog and B+ tree code, keep these invariants in mind:
1. Page 0 is the catalog. A table exists after a restart if and only if its
   entry is on page 0; the schema never changes after creation.
2. `CreateTable` checks that the new entry fits before it creates a heap, so
   a full catalog never leaks a page; a failed persist rolls memory back.
3. A B+ tree leaf holds up to 255 entries, an internal node up to 255
   separators (256 children); every non-root page holds at least 127 entries.
4. Internal separators follow one rule: child `c(i+1)` holds keys in
   `[key[i], key[i+1])` and `c0` holds keys below `key[0]`.
5. A leaf split moves the smallest key of the new right leaf up as the
   separator; an internal split moves the middle key up and leaves two nodes.
6. A leaf or internal node below 127 entries borrows from a sibling if the
   sibling can spare an entry, otherwise the two merge; a root internal node
   with zero keys collapses into its only child.
7. `Scan` follows leaf next-pointers and pins at most one page at a time;
   `Get` holds at most one pin; `Insert`/`Delete` pin the root-to-leaf path
   plus at most one sibling and one fresh page (pool >= 2*height+3 frames).

Why LRU-K and not plain LRU: a frame with fewer than K accesses has infinite
distance and is evicted before any frame with a reuse history. A one-off scan
therefore cannot flush out frames that are known to be hot. The replacer is
behind a narrow surface (`RecordAccess` / `SetEvictable` / `Evict` / `Remove`),
so swapping in another policy (Clock, LRU, LFU) touches one file only.

Reading the executor code, keep these invariants in mind:
1. `Next` returns at most one tuple; exhaustion is the `ErrIteratorDone`
   sentinel, and the operator keeps reporting it until re-`Init`ed.
2. Every operator pins at most one page of the underlying heap, so a
   1-frame buffer pool can run any read pipeline.
3. Write operators (insert/delete/update) drain their child once and emit a
   single count row; rows already written stay written if a later write fails.
4. Expressions are pure functions of the tuple; comparing values of
   different kinds is an error, never a silent false.

Reading the index maintenance and optimizer code, keep these invariants in
mind:
1. An index entry records the index name, the indexed INT column and the
   tree's meta page. Only INT columns can be indexed, one index per column,
   and keys are unique across the table.
2. `CreateIndex` requires an empty tree, fills it from the live heap rows,
   and registers the entry only after both the build and the page 0 write
   succeed; a duplicate key or a full catalog removes every key it inserted.
3. Every write through `catalog.Table` keeps the heap and all indexes in
   agreement: insert checks uniqueness before writing the heap, delete
   validates every index entry before removing it, and update refreshes an
   index entry whenever the key changes or the heap moves the row to a new
   RID even though the key stayed the same.
4. A B+ tree handle caches its root page id; the catalog keeps the single
   live handle per index so cached roots never go stale.
5. Optimizer rewrites preserve rows: predicate pushdown only translates
   expression types it understands through the projection mapping (an opaque
   expression blocks it), and index selection keeps the original Filter on
   top as a residual check, adding a key range only for comparisons between
   a column and an INT constant under `AND`.
6. Index selection is heuristic, not cost-based: any bounded range on an
   indexed column chooses the index, even when the range covers most of the
   table. Measured on 5,000 rows: point 4 pages vs 152, 10-row range 13 vs
   152, contiguous 100-row range 104 vs 152.
7. `IndexScanExec.Init` buffers RIDs only; `Next` fetches one row per call,
   so a `Limit` above it stops heap fetches early. `lo > hi` is an empty
   range and touches neither the index nor the heap.
