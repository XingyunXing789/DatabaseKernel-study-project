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
- `internal/catalog` — persistent catalog stored on page 0 (`Open`, `CreateTable`, `OpenTable`, `DropTable`, `ListTables`, `CreateIndex`, `OpenIndex`, `DropIndex`); typed `Table` wrapper that encodes/decodes rows with the table schema and exposes a lazy row iterator
- `internal/index` — disk-backed B+ tree (`CreateBPlusTree`, `OpenBPlusTree`, `Insert`, `Get`, `Delete`, `Scan`, `Height`) mapping unique int64 keys to RIDs; leaf/internal pages, split, borrow, merge, root collapse, meta page for reopening
- `internal/executor` — pull-based (Volcano) execution engine: `Executor` interface (`Init`/`Next`/`ErrIteratorDone`), expressions (`ColumnRef`, `Constant`, `Comparison`, `And`, `Not`) and operators (`ValuesExec`, `SeqScanExec`, `FilterExec`, `ProjectExec`, `LimitExec`, `InsertExec`, `DeleteExec`, `UpdateExec`)

## Build and test
```
go test ./...
go vet ./...
```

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
