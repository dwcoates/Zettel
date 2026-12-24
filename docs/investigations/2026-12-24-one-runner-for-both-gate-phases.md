# One runner for both phases of a merge gate

Design, 2026-12-24. Rank 5 of the test optimization's admission area, and the
parts of rank 2 that sit between the two phases.

A merge gate runs its rule suites first and the rest of its suites only once
they pass (owner ruling, 2026-12-01). Today the daemon does that by starting
`bin/test-all.sh` twice. Between the last rule unit and the first unit of the
rest, nothing runs: the first start records its passes and gives up its RAM
disk, and the second builds the runner, takes a RAM disk and plans.

This change runs both phases in one start. The order does not change: no unit
of the rest starts before every rule unit has passed.

"The rule phase" and "the main phase" below are the two phases. "Two starts" is
today's form, and "one start" is the new one.

## What the gap costs

From the gate logs of 2026-12-22 to 2026-12-24, 29 gates that ran both phases:

| | gap | of it: recording passes | RAM disk | build and plan |
| --- | --- | --- | --- | --- |
| all 29, mean | 42s | 15s | 4s | 23s |
| 8 with 600 main units or more, mean | 63s | 19s | 5s | 38s |

The rule units themselves take 8 to 49s, which is what the main phase's planning
now runs beside.

Expected saving: the whole gap, except what planning still needs once the rule
units are done, and about a second to check that no file changed. Taking each
gate's own times, and planning as slow beside the rule units as it was alone,
that is **37s of 42s over all gates, and 57s of 63s in the full ones**. Planning
gets cheaper than that (both phases share one set of `go list` answers) and also
slower (it runs beside units), and neither is measured yet. The tail after the
last main unit does not change here.

## Who reads the gate, and how each is served

| Reader | What it reads today | With one start |
| --- | --- | --- |
| Phase checkpoint: `progressDoc.GatePhase`, `GateLog` | Phase 1 is recorded before the second start, with the log offset where it begins | `GatePhase` stays 0 and `GateLog.Phase` stays at `Start`. The run is one, so there is no boundary to resume at |
| Adoption after a daemon restart: `progressDoc.TestRun`, `serviceRun` | The next daemon watches the recorded run again from its first line | The same. The record also says that the run holds both phases (`TestRunBothPhases`), so the next daemon reads its end as the whole gate's |
| Tests round: one tab, clock, suite list, count, log, verdict (owner ruling, 2026-12-22) | Built over the lines of both starts | Built over the lines of one |
| Suite rows and counts: `suiteTracker`, `paintSuites`, `suiteCounts` | "starting", "N units planned", unit and suite verdict lines | The same lines. The main phase's planning prints nothing until the rule units have passed, so its suites stand waiting, and read `not run` when a rule unit fails |
| Suites the run skips: "not selected by --suites, skipping" | Each start prints it for the other phase's suites, and `parseSuiteStates` lets the later line win, so the settled list drops them | One start selects all of them and prints none of these lines, so the settled list holds every selected suite, as the ruling says |
| Footer line of the testing step | Each suite's edges | The same |
| Step and round timings: `zettel_merge_step_seconds`, `zettel_merge_round_seconds` | One testing step and one tests round over both phases | The same, shorter |
| The daemon's INFO records of the gate | Two "started", two "runner finished", one "rule suites passed; the rest run", or "did not pass, so the rest do not run" | One "started" and one "runner finished". The edge between the phases is still recorded, from the runner's own line that says it |
| Run metrics: `zettel_test_run_seconds` and the rest, by `gate` = `rules`, `main`, `rerun` | Each start pushes one report | The one start pushes one report for each phase, each over its own units and under its own `gate`. Same series, labels and meaning |
| Governor decisions and admissions in those reports | Taken over each start's window | Taken over each phase's window |
| Typed events file: `observeGateRaces`, `racesOnly` | The second start truncates the first's, so each is read as its start ends | One file holds both phases and is read once, at the end. `racesOnly` looks at failed units only, so the rule units' passes add nothing to it |
| `testrun.v1` event order | One `planned`, then units, then one `ended` | A `planned` for each phase, each before its phase's units, then one `ended`. The proto's comments say so. `zettel test run` never asks for two phases |
| Failure hand-over: `writeFailingTests`, the brief's tail, `FailingSuites` | The gate's log from `GateLog.Start`, and the last 4000 bytes | The same. A failed rule phase ends the run right after its own summary, which is therefore still the tail |
| Placement check (a file no suite reads) | Made in both starts; failing it ends the rule phase, so the rest does not run | Made once, while the rule phase is planned, and still ends the gate there |
| Reuse report: `ParseGateReuse` | One `reuse: N units` total per start | One per phase, in the same words |
| Pass records and timing history | Each start records its own units | Each phase records its own units: the rule phase's while the main units run |
| Profiles (`ProfileGate`) | One directory per start, beside its log | One directory, one subdirectory per unit |
| Archived logs, and the runner's own under `/tmp/zettel-test-runs` | One archive; two runner logs | One archive; one runner log |
| Hold-back, commandeering, hard stop, eviction, test service restart: `leaveOrStop`, `retireTestRun`, `testservicehold.go` | Stop or leave the one recorded run | The same. A run lost in its main phase starts over with the rule phase, whose units are reused if their passes were recorded |
| Host fault (exit 75) and broken gate (126, 127) | Before any unit, in either start | Before any unit. The second start's chance to fail so is gone |
| RAM disk and its place in line | The rule start takes a small disk, the main start waits in line again for a full one | One full disk, waited for once, before the rule units. On a host short of memory the rule units wait for the full size, where they waited for the small one |
| Git state net (`.claude/safe-test-run.sh`) | Around each start | Around the one. A rule unit that moved a ref fails the gate at its end, not before the main phase. The rule units are source scans and run no git that writes |
| Remediation's gate (`fixgate.go`, `remediationfinish.go`) | One unphased run | Unchanged |

## How the runner works

`bin/test-all.sh --suites a,b,c,d --first a,b` runs `a` and `b` first and the
others once those have passed. `--first` is refused when it names a suite the run
does not select, when nothing is left over, and beside `--selection`,
`--record`, `--coverage`, or a plan-only request: each of those reads the run as
one plan. `bin/test-all.sh` itself does not change, since it hands its arguments on.

1. **Start.** Before anything reads the checkout, the runner takes its state
   (below). Then the RAM disk, the core seats and the reuse layer as today.
2. **Plan the rule phase**, as today, with the placement check.
3. **Run the rule units.** Beside them, plan the main phase: build each suite's
   units, decide which are reused, and lay out the schedule. It uses the same
   reuse layer, so a `go list` the rule phase's planning made is not made again.
   Its own hold a core seat as now. Everything it prints is held back.
4. **The rule units end.**
   - A failed unit, a suite that could not be planned, or an unplaced file: the
     run records, reports and exits as a run of the rule suites alone does. The
     held lines are dropped.
   - All passed: go on.
5. **Check the checkout.** Once the main phase's planning has ended too, take the
   state again. Equal: the plan stands. Different: say which paths changed, throw
   the plan away and plan again from the start, with a new reuse layer that
   remembers nothing.
6. **Say that the first suites passed**, print the held lines, and run the main
   units. Beside them, record the rule phase: its timing history, metrics, pass
   records and summary, by the same code as today.
7. **End.** Wait for the rule phase's records, then record the main phase as
   today. One `ended` event and one exit status cover both phases.

**The order is structural.** The main phase's units are handed to a second
`run.Runner.Run`, which is called only by the code that holds the rule phase's
passed verdict. There is no gate inside the queue that could be opened early.

**Nothing of the two phases meets.** Each phase has its own work directory on the
one RAM disk. Unit names begin with their suite's name and a suite is in one
phase; a name planned in both ends the run before its main units start. Shared
programs (`program:*`) are built by the main phase alone, since no rule suite
uses one, and the same check covers that.

### The inputs are those that stood after the rule units

Today the main phase reads the checkout after the rule units are done. Reading it
earlier could plan on a file a rule unit then changed. The runner makes that
visible instead of assuming it away.

The state of the checkout is, for every file git lists (tracked, and untracked
but not ignored): its device, inode, mode, size, modification time and change
time; and for every directory holding such a file: the same, and the names in it
that git does not list. The kernel sets the change time and nothing can set it
back, so a file that was changed and restored still differs. Added and removed
files change the list, and a file that came and went changes its directory.

The state is taken before the first read and again after the rule units and the
planning have both ended. If the two are equal, no file changed in between, so
what the planning read is what it would have read at the end. Nothing is assumed
about which files the rule units write.

One change of a directory is not a changed input: the trees the run itself
generates, which the roster declares (`Reuse.Generated`: `node_modules`,
`.vite-cache`, `dist`, `.typecheck-cache`), appearing for the first time in a
fresh worktree. Every gate of a workspace that never ran the webapp's tests would
otherwise plan twice. So a directory whose only new names are generated trees is
equal. For that to be sound the reuse layer must not read them either, so those
that git ignores join its list of ignored paths from the start, whether or not
they exist yet.

What is left uncovered: a file that comes and goes in the very directory where a
generated tree first appears, during those seconds. It cannot cause a wrong pass.
A unit planned for it fails, because it is gone; a key computed with it matches no
record, because a record is only written after the inputs are read again.

What lies outside the checkout (the Go module cache, the tools' versions, the
shared `node_modules` store) is not in the state. No unit is given those to
write, and other runs could change them under today's gate just as well.

Taking the state costs about 10,000 `lstat` calls: 0.3s for git's list and 1.0s
for the rest in a Python probe on a host at load 38.

### Stopping early

A failed rule unit means the main phase will not run, so its planning is told to
stop at the first failure: it starts no further build or decision, and its core
seat requests are refused, so no further `go list` starts. A command already
running ends by itself within its own limit. The run always waits for the
planning to end before it exits, so nothing of it is still writing to the RAM
disk when that is removed. Meanwhile the rule phase is recorded, which takes 4 to
41s in the logs, so the hand-over is not expected to wait for the planning.

## How the daemon and the runner agree

`daemon/internal/merge` and the runner of the branch under test can be of
different versions, in both directions. **That every branch is rebased onto master
does not settle it:**

- A merge can land into a parent's branch (`target.dir`), which may be older than
  the daemon. `observeGateRaces` already handles a script from before the events
  file for that reason.
- The daemon that runs a gate may be older than the tree: its own next build is
  what the gate tests.
- A merge survives a daemon restart, so a run one version started is read by
  another, in either direction.

An older script cannot be asked by trying. It refuses an unknown flag with exit
status 1, which the gate reads as a failed test run and sends to a fixing attempt.

So the tree says what it accepts. A file beside the test script,
`bin/test-all.sh.accepts`, lists the optional flags the script takes, one per
line. The daemon reads it in the tree it is about to test:

| Daemon | Tree | What runs |
| --- | --- | --- |
| new | lists `--first` | one start |
| new | no such file, or not listed | two starts, as today |
| old | either | two starts, as today: `--suites` keeps its meaning |

This is not a fallback for a failure. Each tree has one right form and it is
known before anything starts. A file that is there and cannot be read ends the
gate on the error. A test in `testrun` parses every flag the file lists, so the
file cannot promise what the runner refuses.

The two-start code therefore stays. It can go once no branch that a merge can
land into lacks the file; that is a separate change.

**A recorded run is read in the form it was started in.** `TestRunBothPhases` is
written in the same checkpoint as `TestRun` and read only with it:

| Record | Read by | Result |
| --- | --- | --- |
| A run of the rule suites alone, from an old daemon | new | The field is absent, so the pass is the rule phase's, and the rest runs after it. Without the field it would have been taken for the whole gate's |
| `GatePhase` 1 | new | The two-start form, resumed at its second phase |
| A run of both phases, from a new daemon | old | It takes the pass for the rule phase's and runs the rest again, which reuses the passes just recorded. Slower, never wrong |

A new daemon also requires the line of step 6 before it takes exit status 0 of
such a run as a pass. Without it the gate is a broken one, not a passed one.

## What fails, and how

| Failure | Result |
| --- | --- |
| A rule unit fails | The other rule units finish. The rest does not run. Exit 1, the same summary and hand-over |
| A main suite cannot be planned (`go list` rejects the source) | As today: once the rule units have passed, that suite fails and the others run. If a rule unit failed, the planning's failure is one INFO line, since today's gate would not have met it yet |
| The main planning fails as a whole | As today: the run aborts, after the rule phase is recorded |
| The checkout's state cannot be read | The run aborts and says so. It never goes on with a plan it cannot vouch for |
| Recording the rule phase fails (history, metrics, pass records) | Today that stops the gate before the main phase. Now the main phase is already running: the run goes on, says the failure at ERROR, and exits 1. The gate fails either way |
| A unit name in both phases | The run aborts before its main units |
| The run is cut (signal, lost RAM disk, lost sentinel) | As today, in either phase. The planning and the rule phase's records are waited for |
| The daemon stops | The run goes on on the test service. The next daemon watches it from its first line |
| The test service loses the run | The gate starts over with the rule phase |

## What changes where

- `testrun/internal/cli`: `--first`; `Run`'s planning and its settling become
  functions of their own, moved and otherwise unchanged; `phases.go` holds the
  two-phase run.
- `testrun/internal/treestate` (new): the state of the checkout and its
  comparison.
- `testrun/gatephases` (new, shared with the daemon as `seatwait` is): the flag,
  the file beside the script, and the line that says the first suites passed.
- `testrun/internal/testtimes`: `ZETTEL_TEST_METRICS_GATE_FIRST`, the first
  phase's `gate` label.
- `testrun/main.go`: takes the state first and hands `cli` what plans afresh.
- `daemon/internal/merge`: the form, its record, and the edge between the phases.
- `proto/src/testrun/v1/run_event.proto`: comments only.
- `testrun/internal/reuse` and `bin/test-all.sh`: nothing.

## What will not be known until a gate runs it

- What planning costs beside the rule units, and what it costs them.
- Whether any rule unit does change a file, which would show as a line naming the
  paths and a second planning. None is expected: `byte-compile.sh` writes to a
  temporary directory, and the rest read.
