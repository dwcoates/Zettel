# Area 3, shared setup: the ranked list

Kept by the workspace `test-shared-setup`. Goals and results are in
`scoreboard/shared-setup.md`; this file says what is tackled, in which order, and why.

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
   2026-12-25 (`scoreboard/shared-setup.md`). Cheaper for every
   boot, every unit test that opens a database, e2e and a user's first start.
2. **Make the harness cheap.** Landed 2026-12-26 by `cheap-test-harness`.
   Followed paths keep their registrations, the fault latch reads only what
   changed, one process-tree reading serves every open bound, and a repository's
   prompts are not linked one by one. `-profile` keeps the profile of a daemon
   the harness kills.
3. **What a test daemon does while it serves.** Done by `cheap-serving-daemon`,
   2026-12-26, in two landings: what production pays too, then the harness.
   "What a serving test daemon costs" below has the numbers and what is left.
4. **`internal/wsm` after item 1, then the unit packages that open a state
   database.** Landed 2026-12-25 by `cheap-state-tests`; "The state database's
   tests" below.
5. **Fewer fresh daemons, among the tests that stay.** Done 2026-12-26. The
   daemon integration units cost about 390 CPU-seconds a gate run before the
   tier moves landed, 46 to 61 after them, 36 to 39 after `cheap-test-harness`,
   and 23 to 27 after this item. Most of that fall is `test-tier-moves`'s. The
   goal of under 20 is not met: about 15 is the daemons', whose profile is below,
   and no single cause is left to take.
   - Share the canonical daemon: the scenario goldens' one case, and the feed
     paging, login terminal and fork cases, which `test-tier-moves` moved there.
   - Share one group daemon, one at a time: the desktop banner, the persistent
     wifi mode and the news digest, each of which moves something a host holds
     once.
   - Keep their own: 16 tests, each with its reason in `freshDaemonTests`
     (`daemon/reposcans/daemonrules`), which refuses a new test that starts one
     unasked. They are the handovers, restarts, shutdowns and crashes; the
     worktree reaper, whose sweep covers every worktree the daemon knows; the
     real Watcher, which reads the daemon's state from a file; and the deploy
     and the landed merge, which count every build, service call and webview of
     their daemon, one deploy at a time.
6. **e2e worlds.** Nothing left to share. Since 2026-12-26 the gate runs three
   worlds of their own, whose subject is a daemon's life, beside the shared one.
   See "Measured and not worth doing" for the performance tests' six.
7. **The shim's integration harness.** 1,316 CPU-seconds over 29 gate runs, about
   45 a run. `shim-suite`, of `script-suites`, has it: its plan runs the shim
   inside the test process instead of starting a node process for each.
8. **Harness code only its own tests use.** Removed 2026-12-26, with the
   fixtures nothing takes since the tier moves. Three stay on purpose:
   `ExpectNoPush` and `ExpectNoPushMatching`, the one sanctioned way to assert
   that nothing came, and `AwaitLogRecordAfter`, the ordered wait
   `daemon/AGENTS.md` names. The `e2e` module uses the harness too, so a helper
   is unused only when `e2e` vets without it, also under `perf`.

## What a serving test daemon costs, 2026-12-26

One `-profile` run of 12 integration tests that stay, on a shared machine at a
load average of about 10 to 12: 8 daemons, 3.1 CPU-seconds of samples in all.
The rows overlap.

| What the daemons did | Share |
| --- | --- |
| Asking SQLite, before every operation, whether the Watcher's file is attached | 12% |
| SQLite's locks on the state file, nearly half of them for that question | 12% |
| Allocating memory | 11% |
| Writing log records | 10% |
| Deploying | 10% |
| Hashing binaries, all of it a deploy's | 6% |
| git children | 5% |

- **The question is fixed**, by `state-reads-own-connections` (`DAEMON-STATE.md`,
  item 5): each connection remembers whether it has its views. 8 of the 12
  points were its query. The other 4 are the look for a file no Watcher has built
  yet, which stays. Production asked it as often.
- **The rest is left.** The other locks are SQLite's own for each read of a file
  that a second process may write. No other single cause reached 10% except
  allocation and logging, which are spread over the whole daemon.
- **The services a daemon brings cost next to nothing while it serves**: 0.12
  CPU-seconds over the 30 profiles of the wifi, login, chess board, news digest
  and Resource Manager services, nearly all in the wifi one. They write
  whole-life profiles in a profiling run now. The test service writes none.
- **A profiling run wrote no daemon profile** once units were confined, since the
  confinement dropped the variable that names where they go. Fixed the same day.
- **A deploy hashes and copies about 76 MB of binaries.** Hashing 81 MB cost 43 ms
  of CPU and copying it 39 ms, one reading of each (2026-12-24). Only the tests
  whose subject is a deploy pay it now.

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

## Measured and not worth doing

- **The store's and sidecar's Go integration harnesses.** 69 and 71 CPU-seconds
  over about 29 gate runs in the 8 hours to 01:18 on 2026-12-24, so about 2.4 a
  run each, and the moves keep only 10 and 4 of their tests.
- **A ready-made database file instead of the final statements.** It would save
  about 7 ms more a database, cannot be merged, and would freeze the instant it
  was made.
- **The harness's own unit tests.** `daemon/integration/harness` costs 2.6 to 3.0
  CPU-seconds a gate run (2026-12-25).
- **Starting the test service only when a gate first dials it.** It is 0.5% of
  the daemon integration units' CPU, over three days of gates to 2026-12-24.
- **Sharing the e2e performance tests' six worlds.** No gate runs them: they
  build only under the `perf` tag, which a gate vets. A world of its own also
  keeps one measurement's load out of the next.
