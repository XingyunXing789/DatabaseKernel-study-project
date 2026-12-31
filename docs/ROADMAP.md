# Roadmap

Working agreement: for every phase, YOU write a short module card first
(responsibilities / inputs / outputs / invariants). Then we implement
together, you review the code, and you run the tests. Tests are the
definition of done.

## P0 - Project skeleton

- [x] `.gitignore` (build outputs, IDE files, local assistant workspace)
- [x] Architecture notes and this roadmap
- [x] Build system + test harness (`go test ./...`) with passing tests
- [x] Language and build tooling confirmed: Go 1.22+ (pre-installed toolchain)

## P1 - Storage layer

- [x] Page type: fixed 4KB block, byte-level read/write helpers
- [x] Disk manager: create/open database file, read/write page by page id,
      allocate new pages, flush on close
- [x] Tests: write pages, reopen, read back, verify contents survive
- [x] Allocation is durable: `AllocatePage` extends the file immediately, so a page
      that was allocated but never written still exists after reopen (regression test added)
- [ ] You verify: run tests yourself, break one thing on purpose and read
      the failure

## P2 - Buffer pool

- [x] LRU-K replacer with eviction policy and frame tracking (`internal/buffer/lru_k_replacer.go`)
- [x] Buffer pool manager: fetch/new/unpin/flush, dirty page writeback,
      eviction never picks a pinned frame (`internal/buffer/buffer_pool_manager.go`)
- [x] Tests: cache hit identity, eviction order, dirty page persistence, no-free-frame errors
- [x] Page guard: scoped pin with idempotent `Release`, dirty tracking, leak demonstration test
- [x] Pool stats: hits / misses / evictions / write-backs exposed through `Stats()`
- [x] Behaviour test: LRU-K keeps hot frames during a scan flood, plain LRU does not (19 vs 4 hits)
- [x] `FlushAllPages` now asks the disk manager to sync after writing dirty pages
- [x] Bug fix: the k-distance used the second-most-recent access even when K > 2;
      it now uses the k-th most recent one (regression test with K = 3)
- [ ] You verify: inspect miss-rate behavior under a scan loop (use `Stats()`)

## P3 - Tuple & table

- [x] Column/schema/value type system (`internal/types`): typed `Value`,
      `Tuple.Encode` / `DecodeTuple` with strict corruption checks
- [x] Table page layout with slot directory, insert/read/update/delete, RID
      (`internal/storage/table_page.go`): tombstones on delete, compaction on insert
- [x] Table heap combining table pages via the buffer pool (`internal/table/heap.go`)
- [x] Tests: insert tuples, iterate, read back by RID, delete/update, restart
      from disk, one-frame pool, records spanning pages
- [x] Insert cost: tail hint plus free-page hints, so an append examines one page
      instead of walking the whole chain (`InsertPageVisits` proves it)

## P3.5 - Catalog

- [x] Catalog page at page 0: magic, version, table entries (name, schema, first page id)
- [x] `CreateTable` / `OpenTable` / `DropTable` / `ListTables`; typed `Table` wrapper
- [x] Capacity check before heap creation, rollback when persisting fails, corrupt page rejected
- [x] Tests: create/insert/reopen, drop persists, full catalog leaves no side effects, corrupted catalog rejected
- [x] Index metadata (v2 format): `CreateIndex` / `OpenIndex` / `DropIndex` / `ListIndexes`
      record each B+ tree's meta page id, so indexes survive a restart; probed
      table is cloned so the capacity check never mutates live entries
- [ ] Next: spill the catalog over several pages when page 0 is full

## P4 - B+ tree index

- [x] Meta page plus leaf/internal page layouts with doubly linked leaves
- [x] Search, insert, delete with split, borrow, merge and root collapse
- [~] Latch crabbing: deferred to P7. The buffer pool takes one mutex per
      operation today, so the tree is single-writer for now
- [x] Tests: randomized insert/delete against a Go map oracle, 3-level tree
      rebalancing, descending deletes, small buffer pool, corrupt meta page
- [x] Measured: 5,000 rows need 76 page fetches for a full heap scan versus
      2.0 fetches for an index point lookup (tree height 2)
- [ ] Next: VARCHAR/composite keys, recycling pages that were merged away

## P5 - Execution engine

- [x] Executor interface (Volcano: `Init` / `Next` / `ErrIteratorDone`), scan
      source and write target interfaces decoupled from the catalog
- [x] Lazy heap iterator (`Heap.Iter`): one pin at a time, records copied out
      before the page is released, so a 1-frame pool streams a full table
- [x] SeqScan over the heap iterator; Values as an inline source
- [x] Expressions: `ColumnRef`, `Constant`, `Comparison` (=, !=, <, <=, >, >=),
      `And` (short-circuit), `Not`; cross-type comparisons are loud errors
- [x] Transform operators: Filter, Project (reorder/drop/duplicate columns),
      Limit (stops pulling from the child)
- [x] Write operators: Insert, Delete, Update; each drains its child once and
      emits one count row (`rows_inserted` / `rows_deleted` / `rows_updated`)
- [x] Tests: end-to-end insert -> scan -> filter -> project -> limit pipeline,
      delete/update with predicate, restart persistence, 1-frame pool scan,
      type mismatch and arity errors
- [ ] Next: arithmetic expressions, an `IndexScan` operator that uses the
      B+ tree instead of the heap chain

## P6 - Optimizer

- [ ] Logical plan nodes and planner
- [ ] Rewrite rules: predicate pushdown, column pruning
- [ ] Tests: plan shape changes after optimization

## P7 - Concurrency & recovery (stretch)

- [ ] Lock manager with 2PL
- [ ] WAL and redo on restart
- [ ] Tests: concurrent transactions, crash-recovery replay

## Milestone rules

- One phase per milestone branch; merge to main only when tests pass.
- Commit message describes why, not just what.
- No phase starts without your module card for it.
