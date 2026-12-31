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
- [ ] You verify: run tests yourself, break one thing on purpose and read
      the failure

## P2 - Buffer pool

- [ ] LRU-K replacer with eviction policy and frame tracking
- [ ] Buffer pool manager: fetch/new/unpin pages, dirty page writeback,
      page guards for automatic unpin
- [ ] Tests: hit/miss counting, eviction order, dirty page persistence
- [ ] You verify: inspect miss-rate behavior under a scan loop

## P3 - Tuple & table

- [ ] Column/schema/value type system
- [ ] Table page layout with slot directory, insert/read tuples, RID
- [ ] Table heap combining table pages via the buffer pool
- [ ] Tests: insert tuples, iterate, read back by RID

## P4 - B+ tree index

- [ ] Leaf/internal page layouts with sibling pointers
- [ ] Search, insert, delete with split/merge and latch crabbing
- [ ] Tests: randomized insert/delete against a Go map oracle

## P5 - Execution engine

- [ ] Executor interface (Volcano: Init/Next)
- [ ] SeqScan, Insert, Update, Delete over the table heap
- [ ] Expression evaluation (comparisons, arithmetic)
- [ ] Tests: end-to-end insert then scan with predicate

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
