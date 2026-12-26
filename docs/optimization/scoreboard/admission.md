# 1. Admission: results

## The budget and the planner

Workspace `test-admission`.

**Goals.** See "How it was measured" and "The core budget" below.

**Landed.** The planner's estimates and the seats it plans on.

**Measured.** Real gates of 2026-12-26 under the core budget: the main run of a gate of
about 1,000 units took 226 to 231s, from 355 to 373s, partly because its tests used
about half the CPU. At 6 cores the goal for core use is nearly met, and a later gate's
tests met it, at 5.8 cores. At 12 cores the one large gate since the fixes spent 4% of its
time under half the budget, against a goal of 10%, and its tests used 10.4 cores, just
short of the 10.8 the goal asks ("The core budget" below)

## How it was measured

What decides how many units run at once with the governor off: since the owner's
ruling of 2026-12-25, a core budget the machine's setup sets (12, 8 or 6 of 16
cores; `AGENTS.md`, "WHILE IT IS OFF, A FIXED CORE BUDGET HOLDS THE TESTS"). A
unit starts when the cores its history says it uses fit what is left.

Everything measured below down to "The core budget" was taken before it, when the
shared seats decided: the pool held 11 (70% of 16 cores) and the governor withheld
3, so 8 were open, one per two cores. A unit started only when the planner's
highest-priority ready unit fit.

How the numbers were taken, 2026-12-23. "Recorded" is the log of a real gate,
all of them with the governor on, because none had run with it off. "Simulated"
is the planner's own schedule over the host's timing history, with the walls of
recorded gates put in for the units whose estimates were wrong. It leaves out how
much units slow each other down, so read it for the difference between two plans.

The ranked list, by wall time in one gate:

| Rank | What costs the time | Size | Whose | State |
| --- | --- | --- | --- | --- |
| 1 | A gate that reruns the daemon side waits on one chain: `daemon:build` (73 to 95s), then `internal/wsm` as a single 103s chunk. The planner never split it, because it took overlapped tests as serial: integration chunks were planned at 153s and took 24s | 78s of 199s, simulated | test-admission | Done and landed |
| 2 | No unit runs: planning before the first unit, and recording after the last | 60 to 80s in a full main gate, 20 to 27s more in its rule-suite run, recorded | test-reuse (about 55s of it), test-admission | Mostly gone: planning now runs mostly while the rule suites do, and recording takes 3 to 6s |
| 3 | A full gate at 8 seats is bound by the seats: 1,720 seat-seconds of units take 215s however they are ordered, using about 7.5 of 16 cores | 54s at 11 seats, simulated | test-admission | Done and landed: the core budget (ruled 2026-12-25) |
| 4 | Every daemon test waits for the whole module build, not for its own binary | Nothing in a typical gate: median 0.0s, mean 1.6s over 63 replayed gates | test-admission with test-builds | Closed: written, measured and dropped (branch `tests-start-when-linked`) |
| 5 | The gate runs the runner twice, for the rule suites and for the rest, so it plans and records twice, and nothing runs in between | About 37s of the 42s average gap, over 29 gates; about 57s of 63s in gates of 600 units and more | test-admission | Done and landed: one start runs both parts, and the main run is planned while the rule suites run (`docs/investigations/2026-12-24-one-runner-for-both-gate-phases.md`) |
| 6 | Units that hold a seat and mostly wait: `bounce-harness`, `runtime-harness`, `persistentwifi` | About 50 seat-seconds, 6s of wall | script-suites, test-pruning | Handed over, with the means of 165 gate logs |
| 7 | A run with free seats cuts a suite into more processes for a slightly shorter wall, and each process pays its start-up again | Nothing worth building. Taking back every process the run does not wait for changed no plan of a full, webapp, ERT or rules gate, and gave a daemon gate 2 processes fewer: 24 of 690 seat-seconds, no wall. Planned at 8 seats from the host's history, 2026-12-24 | test-admission | Closed |
| 8 | A fault measurement (`zettel test redundancy`) runs its tests outside the shared seats, beside the gates | 3 to 4 processes of about half a core each, seen at 01:20 on 2026-12-24 | test-admission, with test-pruning | Done and landed |
| 9 | Passes that were never saved: from 2026-12-23 23:38 no webapp, rules, WebKit or e2e pass was recorded, since a shared npm install's record disagreed with the lock | About 535 CPU-seconds in each gate that selects them | test-builds | `node-store-record` |
| 10 | Ordinary test runs wait for a RAM disk, and hold one through all of their planning | 98 of the last 100 waited, median 641s, nine in ten under 1,454s, up to 2026-12-23. Gates: 9 of 76 waited over 15s, 379s at worst | test-admission | Disks sized to the run landed (`1dd0a8bd75`); less planning waits in `small-runs-plan-less`; a stopped run gives its disk back in `cut-runs-stop-planning` |
| 11 | A unit that hangs is stopped only at five times its expected time | 1,130s of one gate, 2026-12-24 01:47: a harness hung on 0.1 CPU-seconds while the other 908 units had ended | test-admission; the hang itself is script-suites' | Reviewed and its tests pass; `cut-runs-stop-planning` lands after `small-runs-plan-less` |

Ten gates with the governor off that ran both parts, 2026-12-23 21:00 to
2026-12-24 01:12, all before this area's scheduling change, with the host's
other work using 7 to 13 cores beside them:

- No unit runs for 51s on average (15 to 100s) between the last rule unit and the
  first main one, and for 27s (4 to 55s) after the last main unit. In full gates
  of about 900 units: 62 to 79s and 49 to 55s. That is ranks 2 and 5; one
  start now runs both parts.
- `daemon:build` took 120s on average and `internal/wsm` 114s after it. That is
  rank 1.
- The two longest units of a full gate are `build-frontend-harness` (199s, 302s at
  worst) and `requirements-harness` (140s, 189s at worst), both at 0.4 of a core.
  They are script-suites'.

Rank 4, starting each package's tests when its own binary is linked, was written
and then measured against real gates. The archives hold 175 gate rounds from
2026-12-21 11:02 to 2026-12-24 01:52, and 66 of them reran `daemon:build`. In 63 of
those runs every unit's recorded wall was replayed at 8 seats, under the plan of
rank 1 as it stands and under the plan with linked parts:

| Gates | Runs | Median gain | Mean gain | Best | Worst | 10s or more |
| --- | --- | --- | --- | --- | --- | --- |
| Under 100 units | 10 | 0.0s | 0.1s | 0.8s | -0.3s | 0 |
| 100 to 399 units | 24 | 0.1s | 2.2s | 25.7s | -3.3s | 1 |
| 400 units and more | 29 | 0.1s | 1.6s | 18.2s | -5.1s | 2 |

In a full gate the other suites fill the seats while the build runs, so waiting
for the whole of it costs nothing. The gain is real only where little but the
daemon side reruns and its build is slow (157s and 172s in the best two). When
each binary links was not recorded anywhere, so it is modeled: the package graph,
source sizes and the build's recorded CPU on the go command's two workers put
`internal/wsm` at 1 to 22s into the build. The model does not decide
the answer: with every binary linked the instant the build starts, three recent
full gates still gain -0.7 to 2.2s.

Rank 10, the wait for a RAM disk. Of 31 runs of named tests on 2026-12-24, eight
listed 25 to 33 Go packages before their first test, for a check that only a run
of whole suites can fail. Each listing waited for a seat while the run held its
disk. A third, smaller disk size (about 1,280 MB, against 2,560) is not worth
building now. Most small runs would fit: 37 of them used 27 MB at the median and
1,057 MB at worst. But while 30 runs waited, the host was 0 to 0.4% idle with 17
GB of its memory compressed, so more runs at once would only slow each other and
the gates down.

Rank 11, hung units. A unit is now stopped once it has used under 0.002 of a core
for three minutes, if it is one that uses the CPU. Checked against 33,057 passed
units of 181 gates: the idlest long one averaged 0.089 of a core over its whole
run, 44 times that. The archives hold no unit's use minute by minute, so a pause
of three minutes inside a working unit would not show in them.

Tried in simulation and dropped: letting a narrower unit overtake a wide one that
does not fit. At 8 seats it made a full gate 10s longer.

The first two gates recorded with the governor off, both run on 2026-12-23 while
other work held the host near 16 busy cores, and both before this change:

- `0751c1b127b74515`, round 2, reran the daemon side. `internal/wsm` ran as one
  117s chunk, and for its last 80s it was the only unit running, with seven open
  seats idle. That is rank 1.
- `c2c25257ea934c21` reran the shim, the sidecar and e2e. About 20s passed with no
  unit running between its rule suites and its main gate. That is ranks 2 and 5.

Two more changes to the scheduler itself, in the same landing:

- The queue starts first the unit with the most work behind it, so a build that
  hundreds of short tests wait for no longer starts after one long unit.
- Planning a full gate's schedule costs 1.21 CPU-seconds, from 3.33.

The governor's own code, for when it is turned back on. In the one governed gate
whose decision journal is left (2026-12-22, 289s), units were held back for 57s
on the expected use of units that had just started, while the tests used 6.8 of
the 11.2 cores allowed. For 51s of those 57 a unit had ended within the last 3s,
so its use was still in the governor's 3-second average. An ended unit's use now
leaves the count at the next read, once no process of the unit is left. Unit tested only: the governor stays off, so no run has
measured it. Two other suspicions about the governor cost nothing in that journal and
are left as they are: a decision takes 0.6ms at the median and every start wakes the
next one, so 1,162 admitting decisions stood for 4s in all, and no unit was ever
held only because a costlier one was being decided on.

Goals, for gates with the governor off:

- Unit time of a gate that reruns the daemon side: from 199s to 125s or less.
- Unit time of any gate within 5% of the larger of its longest chain and its
  seat-seconds over the open seats.
- Time in which no unit runs: from 60 to 80s in a full main gate to 15s or less.
- The planner's predicted time within 15% of the measured one.

### The core budget

Before, three near-full gates of 2026-12-25 on the shared seats, one branch, about
2,150 CPU-seconds each:

| Part of the gate | Wall | Cores the tests used |
| --- | --- | --- |
| Planning, before the first unit | 41s | 0 |
| The first minute of units | 60s | 10 to 12 |
| The rest of the units | 200s | 6 to 8 |
| Recording, after the last unit | 45s | 0 |
| Whole gate | 367s | 6 on average, of 16 |

Goals, plugged in with the lid closed: the tests within a tenth of the budget
while units run, and under half of it for less than a tenth of the gate. Every
run's log now states both (`core use, every run's tests together`), and so do
`zettel_test_run_part_cores` and `zettel_test_run_part_under_half_ratio`.

Read from the "core use" line of real gates' main runs, 2026-12-26; "before" is each
gate's own log. "Under half" is the share of the time spent under half the budget in
force, or under 6 cores before, when there was no budget.

| Gate | Budget, cores | Units | Tests' CPU-seconds | Whole main run | Average cores, whole run | Under half, whole run | Average cores and under half, while units ran |
| --- | --- | --- | --- | --- | --- | --- | --- |
| Before, `9e9ccb0bae024ebd-tests-4` | none, 11 seats | 952 | 2,144 | 355s | 5.7 | 46% | - |
| Before, `9e9ccb0bae024ebd-tests-5` | none | 959 | 2,171 | 367s | 6.0 | 36% | - |
| Before, `9e9ccb0bae024ebd-tests-6` | none | 957 | 2,101 | 373s | 5.4 | 51% | - |
| After, `6ba0a80201364c37-tests-1` (10:18) | 6 | 1,054 | 1,127 | 226s | 5.4 | 16% | 5.8, 13% |
| After, `64382435eb5f4ecb-tests-1` (10:14, failed by a hung test) | 6 | 1,054 | 1,178 | 231s | 5.0 | 19% | 5.3, 16% |
| After, `3679aaf434a74ed0-tests-1` (10:08) | 6 | 281 | 692 | 162s | 4.6 | 16% | 4.7, 15% |
| After, `3e95c69921204aa4-tests-1` (08:32, before the planner fix below) | 12 | 1,010 | 896 | 151s | 6.2 | 45% | 9.2, 17% |
| After, `706a1d00104b422b-tests-2` (09:24, with the planner fix) | 12 | 500 | 824 | 120s | 6.5 | 45% | 8.3, 26% |

- At 6 cores the goal is nearly met. While units ran, one gate of the three was within
  a tenth of the budget. All three spent 16 to 19% of the main run under half of it,
  against a goal of a tenth.
- At 12 cores these two gates did not meet it over a whole gate. Units used 8 to 9 cores,
  but the rule suites ran first, at 1.5 to 5 cores for 22 to 26s, held by two one-core
  units: `compiled-modules` and `shellcheck`. The large gate with every fix is the last
  one below.
- Not all of the fall from 355 to 373s to 226 to 231s is the budget's. These gates'
  tests also used about half the CPU of those before, which is other areas' work.

The whole roster with nothing reused, run by the user on 2026-12-26 at 11:19 (1,349
units, budget 6 cores, governor off), took 212.2s in all, at 4.7 of 6 cores on average:

| Part of the run | Wall | Average cores |
| --- | --- | --- |
| Planning | 7.9s | 0.9 |
| Tests (predicted 202.1s) | 198.6s | 5.0 |
| Recording | 5.7s | 0 |

- 14% of the test time was under half the budget, nearly all of it the last 25s.
- 34% of the seconds were over 6 cores, 16% by more than a tenth, and the highest was
  10.2.
- The per-second reading misses a process too short to be seen between two readings, so
  the tail's readings are lower than its real use: 3.6 cores by the units' own CPU.

Found on the way, and fixed:

- Planning a large gate at 12 cores took 10 to 32s, in which no unit ran. It takes 0.3s.
- `daemon:build` works on half the budget's packages at a time: 169s to 50s in gates of
  1,010 units.
- A build first run at a new width was planned from small builds, at 1.7s for one that
  took 58s. It is now planned from its own size.
- A unit's planned cores are kept by the size it runs at, so a small run's reading no
  longer sets a large run's.
- A unit under a second was charged 2.0 cores in every run, and uses 0.9: the full run's
  last 25s. It is now charged what it uses. Replayed with that run's times: 196.2s to
  188.0s at 6 cores, 98.8s to 94.4s at 12. The gate below is the first real run of it.
- The per-second reading, and the "core use" line made from it, missed the CPU of a unit
  too short for any reading to see. It now counts it, from the kernel's accounting of the
  unit as it ends. Every "average cores" and "under half" above was read before that, so
  each reads low, most of all where many short units ran.

The first gate with short units charged what they use, `9d7c0b48892d4a9c-tests-1` on
2026-12-26, 12:47 to 12:49 (1,076 units, budget 6 cores, governor off):

| Part | Wall | Average cores, by the units' own CPU |
| --- | --- | --- |
| All its tests | 162.6s | 5.8 |
| The end, after its last unit of 1s or more: 845 units | 11.2s | about 4.5 |

- The full run above spent about 25s on such an end, at 3.6 cores.
- 261 of the units in that end were still charged 2.0 cores, since it was their first run
  since the change. Their next run charges them what they used.
- Its own log said 5.0 cores and 10% of the time under half. That 10% was the reading's
  gap, not idle time. The gate replayed through the corrected reading, each unit's CPU
  spread evenly over its wall: 5.8 cores, 0% under half. For its last ten seconds, 4.9
  cores where the log's readings average 0.7.

The first large gate at 12 cores with every fix, `1b77cad13db24365-tests-2` on
2026-12-26, 16:18 to 16:20 (795 units, the lid closed), from its own log:

| Part | Wall | Average cores, of 12 | Under half the budget |
| --- | --- | --- | --- |
| Planning | 8.9s | 6.7 | 25% |
| Tests (predicted 76.5s) | 95.2s | 10.4 | 2% |
| Recording | 4.2s | 8.6 | 0% |
| Whole | 108.3s | 10.0 | 4% |

- The goal of under a tenth of the gate under half the budget is met. The tests were 13%
  below the budget, where the goal is within a tenth.
- The units' own CPU agrees: 954.7s, or 10.0 cores over the tests.
- The large 12-core gate before it, `706a1d00104b422b-tests-2`, read 45% under half. Part
  of that was the old reading, which missed short units, so the whole difference is not a
  gain.
- The tests took 24% longer than predicted, against a goal of 15%.
- The gate failed on five `internal/merge` tests that its own branch had made out of date,
  not on the budget.
- It is one gate. A small one of the same merge, `1b77cad13db24365-tests-1` (126 units,
  44.4s), was under half for 64% of its time.

Fault measurements starved gates of it: on 2026-12-26, 02:16 to 02:22, a gate of
435 units took 287s where 131s was planned, at 2.6 cores, and 422 units waited while
all tests together used 3 to 6 of the 12. Each measurement process held 2 cores and
used about 2s of CPU in 35 to 100s; it is now charged what its kind has used.

### Measured and not done

**The CPU of children a test's program loses.** A unit whose tests exec another program
loses the CPU of the children reaped before it: 3.4% of test CPU over three days, and
0.15 to 0.5 of a core in a handful of units. Counting it was not built, since the loss
is small and the budget corrects itself from each unit's history.
.
