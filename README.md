# Database Kernel Study Project

## What this is
A personal learning project for database kernel / internals.
Goal: understand and re-implement, by myself, core components of a
relational database.

## What I learned / focus
- Buffer pool manager (LRU-K, page pin/unpin)
- B+ tree index (concurrency, latch crabbing)
- Query execution (Volcano model) & rule-based optimizer
- Concurrency control (2PL, MVCC) & recovery (WAL/ARIES)

## Roadmap
- [docs/ROADMAP.md](docs/ROADMAP.md) — phased plan, tests define "done"
- [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) — reference architecture notes

## Implementation
Language: Go (1.22+). The package layout mirrors the layers in
[docs/ARCHITECTURE.md](docs/ARCHITECTURE.md), and `go test ./...` is the
test harness.

Current modules:
- `internal/common` — shared constants and ids (`PageSize`, `PageID`, `FrameID`, `RID`)
- `internal/types` — row type system: `ColumnType`, `Schema`, `Value`, and `Tuple` with a strict row encoding (INT / BOOL / VARCHAR)
- `internal/storage` — `Page` (fixed 4KB block), `DiskManager` (page I/O on one database file; allocation extends the file so every allocated page survives reopen), and `TablePage` (slotted page: slot directory, insert/get/update/delete, compaction)
- `internal/buffer` — `LRUKReplacer` (eviction policy, configurable K), `BufferPoolManager` (frames, pin counts, dirty writeback, hit/miss/eviction stats) and `PageGuard` (scoped pin with idempotent `Release`)
- `internal/table` — `Heap` (a chain of slotted pages over the buffer pool: insert, get, delete, update, scan; never pins two pages at once; tail and free-page hints keep appends to one page visit)
- `internal/catalog` — persistent catalog stored on page 0 (`Open`, `CreateTable`, `OpenTable`, `DropTable`, `ListTables`, `CreateIndex`, `OpenIndex`, `DropIndex`, `ListIndexes`); typed `Table` wrapper that encodes/decodes rows with the table schema, exposes a lazy row iterator, and maintains every registered index on insert/delete/update (indexes are unique, built from existing rows, and a rejected write rolls back)
- `internal/index` — disk-backed B+ tree (`CreateBPlusTree`, `OpenBPlusTree`, `Insert`, `Get`, `Delete`, `Scan`, `Height`) mapping unique int64 keys to RIDs; leaf/internal pages, split, borrow, merge, root collapse, meta page for reopening
- `internal/executor` — pull-based (Volcano) execution engine: `Executor` interface (`Init`/`Next`/`ErrIteratorDone`), expressions (`ColumnRef`, `Constant`, `Comparison`, `And`, `Not`) and operators (`ValuesExec`, `SeqScanExec`, `IndexScanExec`, `FilterExec`, `ProjectExec`, `LimitExec`, `InsertExec`, `DeleteExec`, `UpdateExec`)
- `internal/optimizer` — rule-based optimizer over executor pipelines: pushes a filter below a projection (remapping column indexes) and turns a filtered sequential scan into an index scan when the predicate bounds an indexed INT column (`Optimize`, `OptimizeWithSteps` with a rule trace)

## Build and test
```
go test ./...
go vet ./...
```

Measured on 5,000 rows of 100-byte payload (tree height 2): a point query
through the optimized plan touches 4 pages versus 152 for a full scan; a
10-row range touches 13 pages, while a contiguous 100-row range touches 104
pages (about 1.5x cheaper), which is why the next step is a cost-based
choice backed by statistics.

## Reference (ideas only, no code copied)
- cmu-db/bustub — https://github.com/cmu-db/bustub
- pingcap/talent-plan (TinyKV) — distributed KV/transaction ideas
- mysql/mysql-server — MySQL internals study

## Note
This is a study repository. All implementation code is written by me.
No source code from the referenced repositories is copied.

## License
All rights reserved for now. The license will be decided as the project evolves.
Feedback, issues and discussions are welcome.
For permission to use, please open an issue or contact me.
