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
| `catalog`, `storage/index` | `internal/catalog`, `internal/index` | planned (P3 follow-up, P4) |
| `execution` | `internal/execution` | planned (P5) |
| `optimizer` | `internal/optimizer` | planned (P6) |

## Our package contracts (as implemented)

| Package | Public surface | Hidden inside |
|---|---|---|
| `internal/storage` | `OpenDiskManager`, `AllocatePage`, `NumPages`, `ReadPage`, `WritePage`, `Flush`, `Close`; `FormatTablePage`, `OpenTablePage`, `InsertTuple`, `GetTuple`, `UpdateTuple`, `DeleteTuple`, `Compact`, `FreeSpace`, `TotalFreeSpace`, `MaxRecordSize` | file offset math (`pageID * PageSize`), bounds checks, file extension on allocation, zero-fill of unwritten pages, slotted page byte layout |
| `internal/buffer` | `NewBufferPoolManager`, `NewBufferPoolManagerWithK`, `FetchPage`, `NewPage`, `UnpinPage`, `FlushPage`, `FlushAllPages`, `FetchPageGuarded`, `NewPageGuarded`, `Stats`; `NewLRUKReplacerWithK`, `RecordAccess`, `SetEvictable`, `Remove`, `Evict`; `PageGuard` | frame placement, pin counts, dirty bits, k-distance computation, statistics counters |
| `internal/types` | `ColumnType` (`TypeInt`, `TypeBool`, `TypeVarchar`), `Column`, `Schema`, `Value`, `Tuple`, `Encode`, `DecodeTuple` | row byte encoding, type checks, truncation and trailing-byte checks |
| `internal/table` | `CreateHeap`, `OpenHeap`, `FirstPageID`, `InsertTuple`, `GetTuple`, `DeleteTuple`, `UpdateTuple`, `Scan` | page-chain walking, new-page allocation and linking, record moving on growth |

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

Why LRU-K and not plain LRU: a frame with fewer than K accesses has infinite
distance and is evicted before any frame with a reuse history. A one-off scan
therefore cannot flush out frames that are known to be hot. The replacer is
behind a narrow surface (`RecordAccess` / `SetEvictable` / `Evict` / `Remove`),
so swapping in another policy (Clock, LRU, LFU) touches one file only.
