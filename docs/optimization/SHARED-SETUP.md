# Area 3, shared setup: the ranked list

Kept by the workspace `test-shared-setup`. Goals and results are in
`SCOREBOARD.md`; this file says what is tackled, in which order, and why.

## What was measured, 2026-12-23

One day of merge gates (19 runs of the daemon integration units), CPU-seconds,
from `zettel_test_unit_program_cpu_seconds` and
`zettel_test_unit_phase_cpu_seconds`:

| Part of the daemon integration units | CPU-s a day | CPU-s a run |
| --- | --- | --- |
| Daemon processes, serving | 3,029 | 159 |
| The test binary, which is mostly the harness | 3,130 | 165 |
| Daemon boots, fresh | 1,218 | 64 |
| Daemon boots, shared | 143 | 8 |

A fresh state database, one targeted probe of 20 creations each:

| Way of creating it | CPU each |
| --- | --- |
| Before item 1: 216 layout steps replayed, whose 279 `ALTER TABLE` statements each re-parse the schema | 293 ms |
| The same `sqlite_master`, created from its final statements | 8 ms |
| Opening an existing file | 1.7 ms |

- In two profiled daemon boots, schema creation was 64% of all samples.

The harness, from profiles of 25 cases on the canonical daemon (7.8 s of
samples). The rows overlap.

| Harness work | Share |
| --- | --- |
| `kernelevent.Follow` re-opening every followed path at each change | 39% |
| The record fault latch, which re-follows and re-reads at each log write | 29% |
| Decoding and re-opening log files (`readFileRecords`) | 17% |
| Hard-linking `prompts/` into every new repository (`LinkPrompts`) | 16% |
| Reading the process tree every 10 ms for each open bound (`grantedclock`) | 8% |

- The e2e test binary has the same shape: 43% following, 14% the process tree.

## The list

1. **Create a fresh state database from its final statements.** Landed
   2026-12-23 (`SCOREBOARD.md`). Cheaper for every
   boot, every unit test that opens a database, e2e and a user's first start.
2. **Make the harness cheap.** Followed paths keep their registrations, the fault
   latch reads only what changed, one process-tree reading serves every open
   bound, and a repository's prompts are not linked one by one. The same landing
   makes `-profile` keep the profile of a daemon the harness kills, without which
   item 3 cannot be measured.
3. **What a test daemon does while it serves.** The largest part left. Measured
   once item 2 lands; production causes go to `production-performance`.
4. **`internal/wsm` after item 1.** What remains is migrations run by the tests
   about migrations.
5. **Fewer fresh daemons.** Waits for the list of integration tests that stay,
   from `test-tier-moves`.
6. **e2e worlds:** ten `NewWorld` and eight lifecycle worlds, each with a store,
   a sidecar and node shims.
7. **The store's, sidecar's and shim's harnesses, and compiled fixtures.**

Items 1 and 2 are independent, so they are built side by side.
