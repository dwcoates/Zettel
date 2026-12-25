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
4. **`internal/wsm` after item 1, then the unit packages that open a state
   database.** Done by `cheap-state-tests`; "The state database's tests" below.
5. **Fewer fresh daemons.** Waits for the list of integration tests that stay,
   from `test-tier-moves`.
6. **e2e worlds:** ten `NewWorld` and eight lifecycle worlds, each with a store,
   a sidecar and node shims.
7. **The store's, sidecar's and shim's harnesses, and compiled fixtures.**

Items 1 and 2 are independent, so they are built side by side.

## The state database's tests, 2026-12-24

One day of merge gates, CPU-seconds a run, before item 1 reached them, and where
each package's setup went:

| Package | CPU-s a run | What was setup |
| --- | --- | --- |
| `internal/wsm` | 107 on a loaded host, 83 of it inside tests | Migration cases 42 (183 tests), other cases 25 (1,915), cases on a file 15, mostly fresh schemas |
| `internal/merge` | 21 | A state database opened by each of about 1,000 harnesses, and none closed |
| `internal/server` | 9.5 | None found: no state database, 1,708 tests at 5 to 6 ms, each serving real handlers |
| `cmd/zettel` | 8.8 | About 15 boot tests at 0.3 each, a fresh schema (item 1) |
| `internal/deploy` | 5.3 | None found: whole deploys over fakes and small files, 13 ms a case |
| `internal/rollout` | 5.2 | Three tests at 0.3, a fresh schema (item 1) |
| `cmd/zettel-wsm-probe` | 3.6 | One test at 3, a fresh schema (item 1) |
| `internal/boot` | 2.5 | Five tests at 0.3, a fresh schema (item 1) |
| `internal/drain` | 2.2 | One test at 0.4, a fresh schema (item 1) |

- The whole chain from layout 3 costs 430 ms over 263 steps. Step 222 is 139 of
  them, and dropped columns are 55% of the whole.
- `internal/merge` starts no child process. The short children its gate metrics
  showed were the sampler losing the test binary's own CPU as it exited, fixed in
  `testrun/internal/cores/testcpu.go`.

Measured, or read, and not done:

- **A cheaper production chain.** An upgrade pays about 1 ms a step, once. Step
  222's drops as a rebuilt table would cascade into its child rows, since foreign
  keys cannot be turned off inside the step's transaction, and editing
  `sqlite_master` in place is unsafe.
- **One state database for many cases.** Opening one in memory costs 2.4 ms and
  closing it nothing measurable, against the isolation every case would lose.
- **The ten or so cases that still carry a file alone** (a daemon-wide hold, a
  deploying merge, a recorded violation): 0.2 to 0.4 s each, about 2 s in all.
  Each needs a file no other case can share.
