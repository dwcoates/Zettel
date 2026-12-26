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
| Adoption after a daemon restart: `progressDoc.TestRun`, `serviceRun` | The next daemon watches the recorded run again from its first line | The same. The record also names the suites the run was started with and those it runs first, so the next daemon counts its pass for exactly those |
| Tests round: one tab, clock, suite list, count, log, verdict (owner ruling, 2026-12-22) | Built over the lines of both starts | Built over the lines of one |
| Suite rows and counts: `suiteTracker`, `paintSuites`, `suiteCounts` | "starting", "N units planned", unit and suite verdict lines | The same lines. What the main phase's planning finds is held until the rule units have passed, so its suites stand waiting, and read `not run` when a rule unit fails |
| Suites the run skips: "not selected by --suites, skipping" | Each start prints it for the other phase's suites, and `parseSuiteStates` lets the later line win, so the settled list drops them | One start selects all of them and prints none of these lines, so the settled list holds every selected suite, as the ruling says |
| Footer line of the testing step | Each suite's edges | The same |
| Step and round timings: `zettel_merge_step_seconds`, `zettel_merge_round_seconds` | One testing step and one tests round over both phases | The same, shorter |
| The daemon's INFO records of the gate | Two "started", two "runner finished", one "rule suites passed; the rest run", or "did not pass, so the rest do not run" | One "started" and one "runner finished". The edge between the phases is still recorded, from the runner's own line that says it. A daemon that adopts the run reads it from its first line, so it records that edge again |
| Run metrics: `zettel_test_run_seconds` and the rest, by `gate` = `rules`, `main`, `rerun` | Each start pushes one report | The one start pushes one report for each phase, each over its own units and under its own `gate`. Same series, labels and meaning |
| Governor decisions and admissions in those reports | Taken over each start's window | Taken over each phase's window. When the cores a unit gave back go to the main phase's planning, the unit's completion gap ends there, and its `admitted_suite` is `(the rest of this run)` |
| Typed events file: `observeGateRaces`, `racesOnly` | The second start truncates the first's, so each is read as its start ends | One file holds both phases and is read once, at the end. `racesOnly` looks at failed units only, so the rule units' passes add nothing to it |
| `testrun.v1` event order | One `planned`, then units, then one `ended` | A `planned` for each phase, each before its phase's units, then one `ended`. The proto's comments say so. `zettel test run` never asks for two phases |
| Failure hand-over: `writeFailingTests`, the brief's tail, `FailingSuites` | The gate's log from `GateLog.Start`, and the last 4000 bytes | The same. A failed rule phase ends the run right after its own summary, which is therefore still the tail |
| Placement check (a file no suite reads) | Made in both starts; failing it ends the rule phase, so the rest does not run | Made once, while the rule phase is planned, and still ends the gate there |
| Reuse report: `ParseGateReuse` | One `reuse: N units` total per start | One per phase, in the same words |
| Pass records and timing history | Each start records its own units | Each phase records its own units: the rule phase's while the main units run. Each phase loads its own copy of the timing history, and `Record` reads the file again under its lock, so neither loses the other's |
| Profiles (`ProfileGate`) | One directory per start, beside its log | One directory, one subdirectory per unit |
| Archived logs, and the runner's own under `/tmp/zettel-test-runs` | One archive; two runner logs | One archive; one runner log |
| Hold-back, commandeering, hard stop, eviction, test service restart: `leaveOrStop`, `retireTestRun`, `testservicehold.go` | Stop or leave the one recorded run | The same. A run lost in its main phase starts over with the rule phase, whose units are reused if their passes were recorded |
| Host fault (exit 75) and broken gate (126, 127) | Before any unit, in either start | Before any unit. The second start's chance to fail so is gone |
| RAM disk and its place in line | The rule start takes a small disk, the main start waits in line again for a full one | One full disk, waited for once, before the rule units (the runner sizes it by its arguments, and only a run of rule suites alone gets the small one). On a host short of memory the rule units wait for the full size, where they waited for the small one |
| Git state net (`.claude/safe-test-run.sh`) | Around each start | Around the one. A rule unit that moved a ref fails the gate at its end, not before the main phase. The rule units are source scans and run no git that writes |
| Texts that describe the gate: AGENTS.md, the scoreboard, `gate` in the `zettel-metrics` catalog | "The rule suites' run", "the rest's run" | Changed in the same change to say phases of one run |
| Remediation's gate (`fixgate.go`, `remediationfinish.go`) | One unphased run | Unchanged |

## How the runner works

`bin/test-all.sh --suites a,b,c,d --first a,b` runs `a` and `b` first and the
others once those have passed. `--first` is refused when it names a suite the run
does not select, when nothing is left over, and beside `--selection`,
`--record`, `--coverage`, or a plan-only request: each of those reads the run as
one plan. `bin/test-all.sh` itself does not change, since it hands its arguments on.

1. **Start.** The runner makes ready what planning would otherwise write into the
   checkout (below), then takes the checkout's state, before anything of the
   planning reads it. Then it reads the core budget in force and makes the reuse
   layer, as today. The RAM disk, and the wait for one, come before all of it.
   Making the checkout ready counts as the rule phase's planning in the metrics.
2. **Plan the rule phase**, as today, with the placement check.
3. **Run the rule units.** Beside them, plan the main phase: build each suite's
   units, decide which are reused, and lay out the schedule, on the capacity
   (`sched.Capacity`: cores, or seats while the governor is on) in force at that
   moment. It reads the same host answers as the rule phase, so a `go list` that
   planning made is not made again (the placement check already lists every keyed
   suite's module). Each of its own holds one listing's cores as now. The lines
   that say what it found are held back. Cores it waits for are said at once, as
   for any unit.
4. **The rule units end.**
   - A failed unit, a suite that could not be planned, or an unplaced file: the
     run records, reports and exits as a run of the rule suites alone does. The
     held lines are dropped.
   - All passed: say so in one line, start recording the rule phase, and go on.
5. **Settle the main plan.** Once its planning has ended, take the state again.
   Equal, and every suite was planned: the plan stands. Otherwise say why, throw
   the plan away, and plan now, as a second start does today. A failure the
   planning met is said even when something else threw the plan away.
6. **Run the main units**, after printing the held lines. The rule phase is still
   being recorded beside them: its timing history, metrics, pass records and
   summary, by the same code as today.
7. **End.** Wait for the rule phase's records, then record the main phase as
   today. One `ended` event and one exit status cover both phases, and one closing
   line names every suite that passed.

**A plan made early can only save time, never fail the gate.** Planning beside the
rule units meets a busier host than today's: `vitest list` has 4.5s and the harness
list 6s, sized for planning alone. So a planning that failed in any way beside the
rule units is said in the log and made again after them, at the moment and under
the conditions it is made today. That one's result is final. A real failure is
therefore found twice, which costs time on a gate that fails anyway.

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
but not ignored) and for every directory that holds one, up to the checkout
itself: device, inode, mode, size, modification time and change time. A listed
file that is not there is a state too. The kernel sets the change time and nothing
can set it back:

- a file changed and then restored still differs;
- a file or a directory that came and went, was renamed away and back, or hid
  others for a while changed the directory it stood in.

The state is taken before the first read and again after the rule units and the
planning have both ended. Equal states mean that no path was changed, added or
removed in between, not even for a moment, so what the planning read is what it
would have read at the end. Nothing is assumed about who writes: a rule unit, the
editor, or the workspace's own session.

**A directory also changes when an ignored file in it comes or goes.** That plans
the main phase again although no input changed. It costs the time this change
saves and nothing else, and the log names the directory. To keep it rare, the
runner makes these ready before it takes the first state:

- The npm dependencies of every selected suite's package, by the same
  `bin/ensure-deps.sh` that planning calls. The later calls then find them
  satisfied and take no lock beside the rule units, so no source scan meets a
  lock directory or a half-made install. One that fails is planning's to report,
  when it asks again.
- The packages' cache directories (`.vite-cache/`, `.typecheck-cache/`), which a
  fresh worktree lacks and whose first use would change the package's directory.
  One that cannot be made aborts the run, since planning never makes one.

Two things are not in the state:

- **What git ignores.** No key reads it. A tree the run itself makes for the first
  time is not in the list the reuse layer read, and is judged when it is met
  (below, "Recording beside the main units").
- **What lies outside the checkout** (the Go module cache, the tools' versions, the
  shared `node_modules` store). No unit is given those to write, and other runs
  could change them under today's gate just as well.

Taking the state costs about 10,000 `lstat` calls for the files and 1,730 for the
directories: 0.3s for git's list and at most 1.2s for the rest, in a Python probe
on a host at load 38.

### Planning again

A second planning reads through a new reuse layer that remembers nothing, with its
own work directory, its own copy of the timing history, and its own placement
check, since a file may have been added. The npm dependencies are ensured again
too (`suites.ForgetNpmDeps`), since a run otherwise asks for each package's once.

**The runner itself is not built again**, which a second start would do. If the
sources of the runner changed, its units would run by the old runner and be
recorded under the new one's key. So a changed file under the modules the runner
is built from (`testrun`, `agent-shim/logging/go`, `proto/gen/go`,
`proto/helpers/go`) ends the run as failed, naming the file. A test holds that list to `testrun/go.mod`.

**A source of the runner edited between its build and the first state is not
noticed**, and that time includes the wait for a RAM disk. Every run has this
window already: its keys are read from the sources once the runner runs, and
nothing compares them with what the runner was compiled from. Two starts have it
twice, each a build of its own; one start has it once, for both phases. Closing it
means a runner that knows what it was built from, which is a change to every run
and not to this one.

### Recording beside the main units

The rule phase's records are written while main units run, by the same code. A
main unit may meanwhile make a path git ignores. The source scans read the whole
checkout, so a path missing from the recorder's list of what git ignores looks
like an input that appeared, and a good pass would be refused at ERROR.

`testrun/internal/reuse` closes that (`judgeAppeared`): a path is judged after it
was seen. The paths a re-key saw and the decision did not are put to
`git check-ignore`, and only the others refuse the pass.

The same can happen while the main phase is DECIDED: a rule unit makes an ignored
path after the ignored list was read, and the path goes into the keys. That plan
does not stand. Making the path changes the directory it was made in, the state
taken after the rule units differs, and the main phase is planned again with
nothing running beside it. The one directory the state does not hold is one with
no listed file in it. A path made there that git ignores would cost a missed
reuse and a pass refused at ERROR, and never a pass that should not count.

**Each phase has a reuse runner of its own**, made from the one set of host
answers. A runner starts its deciding by reading the ignored
list, the generated code's symbols and an empty hash cache into itself, and writes
the list to a file its units read. Two phases sharing one runner would overwrite
what the other still reads.

### Stopping early

A failed rule unit, or a run cut by a signal, means the main phase will not run.
What its planning still has to do is then cut short where it can be:

- A suite not yet built or decided is not started.
- Its wait for cores ends at once and leaves the line, as a cut run's units do.
- A command already running (`go list`, `vitest list`, an ensure script) ends by
  itself or at its own limit, the longest of which is 85s. Today's planning is cut
  no sooner.

The run waits for that before it exits, so nothing of it is still writing to the
RAM disk when that is removed. Meanwhile the rule phase is recorded, which takes 4
to 41s in the logs, so the hand-over is not expected to wait for the planning.

### The two phases never hold each other up

The main phase's planning asks for cores while rule units ask for theirs. Both
stand in the host's one line, at the run's one rank, so neither outranks the
other:

- The rule units ask one at a time through the run's kept place
  (`cores.Host.Next`). A listing asks through a place of its own
  (`cores.Host.Hold`) and holds nothing while it waits.
- Whoever stands at the head waits only for cores that running units and listings
  hold. Neither of those waits for anything more once it has them, so each gives
  them back, and the head moves on.
- The kept place reserves cores for one unit at a time, of a queue that ends. The
  rule phase's `run.Runner.Run` leaves the place when it has nothing left to ask
  for and in any case before it returns, and the main phase's `Run` starts only
  after that. No two of them ever ask at once.
- Stopping the planning ends its waits alone: it asks through a copy of the host
  with a `Cut` of its own.

The one cost is order: a listing ahead of a rule unit delays that unit by at most
the listing, and the reverse.

### How steadily each phase used its cores

`zettel_test_run_part_*` is pushed for each phase over its own spans. The main
phase's planning span begins when its planning does, beside the rule units, and
its tests span begins with its own first unit. So the parts of one start overlap,
and each is still true of its phase.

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
gate on the error, and stops the run a resumed gate would have watched. A test in `testrun` parses every flag the file lists, so the
file cannot promise what the runner refuses.

A daemon that must run two starts still does what it does now. That code stays. It can go once no branch that a merge can
land into lacks the file; that is a separate change.

**A batch is gated the same way.** The queue can land several merges as one batch.
Only the last merge of a batch runs a gate, in its own worktree, which stands on
the others' work, and its suites are selected by every path changed since the main
branch's tip. That is one selection, one worktree and one head, so its gate is one
start like any other, and the script asked for its flags is that worktree's.

**A recorded run counts for the suites it was started with, and no others.** Today
the next daemon takes the recorded run's pass for the phase it computes itself, by
its own selection rules and its own roster (since then, by those of the tree it tests). If those changed with the deploy, a
pass could count for a suite that never ran. So the checkpoint that records
`TestRun` also records what the run was started with: its suites, and those of
them it runs first (`TestRunSuites`, `TestRunFirst`). `GatePhase` 1 likewise
records the suites that passed before it (`GatePassed`). A resuming daemon compares
them with the gate it would run now:

| Record | Result |
| --- | --- |
| The run holds every selected suite, and runs this daemon's rule suites first | Watched as the whole gate |
| The run holds the suites of the recorded phase, and the earlier phase's suites are the ones that passed | Watched as that phase |
| Anything else, or a record that does not say (an older daemon's) | The run is stopped, and the gate starts over in the same round |

The last row costs one restarted gate when this change is deployed onto a daemon
in the middle of one, and one whenever a deploy changes the rules under a running
gate. It also replaces a panic: a `GatePhase` past the end of a selection that has
become one phase.

An older daemon that adopts a run of both phases takes its pass for the rule
phase's and runs the rest again, which reuses the passes just recorded. Slower,
never wrong.

A new daemon also requires the line of step 4 before it takes exit status 0 of
such a run as a pass. Without it the gate is a broken one, not a passed one.

## What fails, and how

| Failure | Result |
| --- | --- |
| The run is cut before it states its first plan | It states `aborted` alone and exits 130, as a run of one phase does |
| A rule unit fails | The other rule units finish. The rest does not run. Exit 1, the same summary and hand-over |
| A main suite cannot be planned (`go list` rejects the source) | Found beside the rule units: planned again after them. Then as today: that suite fails and the others run. If a rule unit failed, one INFO line says what the planning met, since today's gate would not have met it yet |
| The main planning fails as a whole | Beside the rule units: made again after them. Then the run ends as failed, after the rule phase is recorded. It is an `ended` event and not `aborted`, which states a run that never planned |
| The checkout's state cannot be read | At the start: the run aborts before it plans. After the rule units: the run ends as failed and says so. It never goes on with a plan it cannot vouch for |
| The runner's own sources changed | The run ends as failed, naming the file |
| Recording the rule phase fails (history, metrics, pass records) | Today that stops the gate before the main phase. Now the main phase is already running: the run goes on, says the failure at ERROR, and exits 1. The gate fails either way |
| A unit name in both phases | The run ends as failed before its main units |
| The run is cut (signal, lost RAM disk, lost sentinel) | As today, in either phase. The planning and the rule phase's records are waited for. While the checkout is made ready, a cut kills the npm installs, and the run plans nothing |
| The daemon stops | The run goes on on the test service. The next daemon watches it from its first line |
| The test service loses the run | The gate starts over with the rule phase |
| The recorded run was stopped before a resumed merge watched it | A stopped run is no verdict: the gate starts over as after a lost run, and no fixing attempt is spent |
| The merge ends while its record still names a run | The end of the merge stops the run. A suspension never does: the resumed merge watches the run again |

## What changes where

- `testrun/internal/cli`: `--first`; `Run`'s planning and its settling become
  functions of their own, moved and otherwise unchanged; `phases.go` holds the
  two-phase run.
- `testrun/internal/treestate` (new): the state of the checkout and its
  comparison.
- `testrun/internal/suites`: the packages whose npm dependencies a set of suites
  needs, made ready in one call.
- `testrun/gatephases` (new, shared with the daemon as `seatwait` is): the flag,
  the file beside the script, and the line that says the first suites passed.
- `testrun/internal/testtimes`: `ZETTEL_TEST_METRICS_GATE_FIRST`, the first
  phase's `gate` label.
- `testrun/main.go`: makes the checkout ready, takes the state first, and hands
  `cli` what plans afresh (in a new file beside it).
- `daemon/internal/merge`: the form, its record, and the edge between the phases.
- `proto/src/testrun/v1/run_event.proto`: comments only.
- `bin/test-all.sh`: its usage comment only.

## What will not be known until a gate runs it

- What planning costs beside the rule units, and what it costs them.
- How often the main phase is planned again, and for which path: the log names it.
  No rule unit is known to write in the checkout: `byte-compile.sh` writes to a
  temporary directory, and the rest read. Session files at the root and in
  `.claude/` are the likeliest cause.
- How often a planning beside the rule units runs into a limit sized for planning
  alone. That is said in the log too.
