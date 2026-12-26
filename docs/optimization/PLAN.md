# Zettel Optimization: the plan

This is the full plan of the program led by the workspace `Zettel Optimization`,
as it was set on 2026-12-23. It is written so that the program can be run from
this file alone. Whoever changes the plan changes this file in the same turn.
What came of it, area by area, is in `README.md`.

Paths are relative to the repository's root.

Each point is marked where its standing matters:

- **Ruling**: the owner decided it.
- **Working rule**: a recommendation the owner has seen and not ruled on. It is
  followed until the owner says otherwise.

## Status

- Started on 2026-12-23, on the completion notice from `zettel-extraction`. The
  repository is `~/workspace/Zettel`, on `master`, and it builds and runs its
  tests.
- The old repository's numbers agree with the new one's. The baseline and the
  results are under `scoreboard/`, one file for each area.
- What every lead is told is in `LEAD-BRIEF.md`.
- Off limits until the owner has the old copy of Zettel removed from it:
  `~/.config/doom` and `~/.config/doom-worktrees`.

## The goal

Make Zettel's tests dramatically cheaper and faster, and make its production
code faster.

- Testing is nearly the whole time a merge takes, so it limits how fast anything
  lands.
- Faster production code improves the user's experience, and also the tests,
  which run that code.
- Splitting the monolithic daemon into components would let a change test only
  what it touches, and in time let the parts scale and deploy independently.

## The standard

**Rulings.**

- The owner wants drastic improvements and a very high bar for success. This is
  meant to be an exhaustive effort.
- The owner has many credits to use before they reset, so they are to be used on
  this now, but never burned for their own sake.
- The program does not set the leads' targets. Each lead is given its area's
  objective, what is already measured, and this standard. It sets its own goals
  and adapts them as it learns.
- Each lead posts the goals it chooses on the scoreboard, so the owner can see
  how ambitious they are.
- A small win does not finish an area. Its lead goes on until it has done as
  well as can be done, or has evidence that the remaining cost cannot be
  reduced, and says which.
- Every claimed improvement is measured before and after under comparable
  conditions.
- Work is reviewed by an agent that did not write it.
- Coverage and correctness are never traded for speed. A faster test that checks
  less is a regression.
- This standard goes, in these terms, into the prompt of every lead and helper,
  and they pass it down.

## How the work is organized

**Rulings.**

### This workspace

- It coordinates the areas and lands nothing itself. The workspaces it creates
  do the work and land it.
- It is a subsection's lead, so it never finishes.
- It monitors every project for as long as the program runs. About once an hour it
  checks on every area lead, team lead and implementer still open, whether or not
  any of them has reported.
  - The check is a recurring scheduled prompt to this workspace, set up when the
    first lead is created. After a restart or a compaction, confirm it is still
    scheduled and set it up again if not.
  - Notices from the leads it follows come on top of the check and never replace
    it, since a stuck workspace may send nothing.
  - Stuck means, for example: a turn with no progress since the last check, a
    session that ended or hit an error, a question or permission nobody answered,
    a wait on something that already happened or never will, a merge that failed
    or is not moving, or the same failed attempt repeated.
  - It unsticks them to the best of its ability, without asking the owner: find
    the cause first, then answer the question, send the missing information,
    restart or reopen the workspace, requeue or repair the merge, or hand the
    work to a new workspace when the old one cannot go on.
  - A question only the owner can settle goes in the owner's file, and the
    workspace is sent on to work that does not depend on it.
  - The owner is told only what matters: what was stuck and could not be freed, or
    a cause that keeps coming back.

### Leads and teams

- One long-lived lead workspace per area, a member of this subsection.
- A lead counts the separate design problems in its area.
  - Several separate design problems: it first identifies and lists them all,
    then gives each its own team with a long-lived lead of its own.
  - One design problem: the area lead keeps it and sends out implementers
    directly, however many places the change touches. Removing artificial waits
    from tests is the example.
- Teams are encouraged where they get a problem solved more thoroughly, never
  just to divide up volume.
- No lead is given a team count. Fifteen teams for production performance was
  the owner's rough picture of the scale, not a requirement.

- Area leads and team leads never close themselves. This overrides the standing
  rule that a workspace finishes itself once its work is done.
  - A lead that has met its own goals reports its results, what it thinks could
    still be done, and what it would try next. Then it stays open and idle, with
    its context kept, because the owner will often want to push further.
  - No lead is created as a one-shot, and none runs `zettel workspace finished`
    on itself. How a lead's changes land is in `LEAD-BRIEF.md`.
  - Only the owner decides that a lead is closed. This workspace never closes one
    either, and the hourly check does not count a lead idle after reporting as
    stuck.
  - One-shot implementers are not leads. They still close when they land.
  - This rule goes into the prompt of every lead, and leads pass it to the team
    leads they create.

### Implementation

- Each lead starts by writing a measured, ranked list of what it will tackle. The
  list needs no approval.
- Leads prefer strategies made of independent improvements. Each is built by its
  own one-shot child and ships alongside its siblings, so none blocks another.
- A change that needs another change is packaged with it as one change, so the
  merge queue is paid for once.
- The exception: when B needs A and B is really several independent changes, A
  lands first, and then B_1 to B_n go out at the same time.
- The same holds across areas. A change that would hold up several areas, such
  as a shared test harness, lands first and the rest then go out together.
- Research and preparation of the B changes goes on while A is in the queue.

### Autonomy

- The projects run fully autonomously. Leads and teams decide everything they
  can and record why.
- Only an ambiguity that truly cannot be settled without the owner is logged, in
  the file described under "Questions for the owner". It never stops the rest of
  the work.
- How work is split across workspaces is decided and reported, never asked.

### Models

- All leads, all design, all implementation (tests included) and all review run
  on Opus 5.6 at high effort.
- Research and data distillation may use cheaper models: searching code, listing
  tests, summarizing logs and metrics.
- Where research feeds a decision, such as whether a test is redundant, a
  cheaper model may gather the evidence. An Opus 5.6 agent checks the evidence
  and decides.
- Workspaces: `LEAD-BRIEF.md` says how to create one so that its first turn
  already runs on Opus at high effort, and how to confirm both.
- The owner's instruction here is the permission to choose the model and effort
  for every workspace and subagent, at every depth. Nobody asks for it again.
- Subagents: set the model and effort explicitly. Do not use the predefined
  agents for design or implementation, because they are fixed to Sonnet, to
  Fable, or to Opus at low or medium effort.

## Questions for the owner

**Ruling.** One file, `docs/optimization/OWNER-TODO.md`.

- It is an ordinary tracked file. Any lead or implementer may commit to it, and
  conflicts are resolved like any other, during development or in the merge
  queue. This workspace is not a gatekeeper for it.
- An entry lands with the change it relates to, or with its team's next change,
  so a question never needs its own trip through the queue.
- Each entry holds:
  - the area and workspace that raised it
  - the question, in plain words
  - the options, with a recommendation
  - what waits on the answer, and what goes ahead without it
- Each team owns its entries. It looks for an existing one before adding, and
  once the owner has answered, it acts on the answer and removes the entry in
  the same change.

What belongs there:

- UX changes. The program changes no UX except through performance improvements
  and bug fixes. Ideas that affect UX are logged and not implemented unasked.
- Behavior changes the owner would notice.
- Internal contract changes, such as protobufs between Zettel's own systems, do
  not belong there. Leads settle those and report them afterward.

## Rules for every area

**Rulings.**

- Waiting is broader than sleeps. Hunt every mechanism that makes a passing test
  wait: sleeps, timeouts reached on happy paths, real clocks, polls, debounces,
  retry delays, grace periods, settle windows.
- CPU left unused below the configured limits is to be found and filled. The
  limits are the owner's and are not raised.
- Build optimization and reuse optimization are both approved as areas.
- Pruning is not limited to the existing redundancy tool. Fix the tool's
  deficiencies, or build an entirely new method if its failure modes are
  fundamental to the technique.
- The owner believes there are drastically too many integration tests. Audit all
  of them, and reduce them drastically by writing unit tests that exercise only
  the intended code.

- Two features stay off for the whole of this program, on purpose. Nobody
  enables either one, whatever a measurement suggests:
  - the merge queue's automatic model change
  - the CPU governor for tests

**Working rules.**

- A test is deleted only when the remaining tests still catch every injected
  fault it caught. Line coverage alone is cheaper and can miss lost assertions.
- The daemon is split into components first and separate processes second.

**Standing rules.**

- Every test runs through `zettel test run`, naming only the tests a change
  added or changed.
- No stress runs, load generators, or repeated runs to prove stability without
  the owner's word. Never `-no-reuse`, `-ungoverned` or `-cpu-load` unless the
  owner asks.
- Land only through the merge queue. Never push a release unasked.
- Never commit personal or private data. No attribution lines in commits.
- Never use plan mode.
- The owner prefers short, plain answers over the numbered tree, and often reads
  on a phone.

## What limits the speed of the program

- The scarce resources are this machine's CPU and the single merge queue.
- Reading, auditing and designing can run very wide.
- Test runs and profiling share one CPU budget, and landings go one at a time, so
  this workspace coordinates them across areas and keeps landings coherent.
- On 2026-12-23 about 60 workspaces started within 25 minutes. The load reached
  157 on 16 cores, and creating workspaces began to fail. Implementers therefore
  start in waves: this workspace tells each lead how many may be at work at once,
  aiming at a load near the number of cores, and changes the numbers as landings
  free the machine. This paces workspaces. It is not a limit on tests, and nobody
  builds one in the governor's place.
- Each area owns named directories or files, so two workspaces never edit the
  same harness.

## The areas

This is a starting list. Merge, split or add areas where research supports it,
and tell the owner what changed.

1. **Admission.** Fill the unused CPU under the existing limits.
   - The governor that enforces those limits stays off during the program (see
     "Rules for every area"). Working rule: this area may improve the governor's
     code and unit test it, ready for when the owner turns it back on, but it
     never turns it on to measure the effect.
   - First find out what decides how many tests run at once while it is off.
     The measurements of unused CPU below were taken with it on.
2. **Pruning.** Remove tests that add no coverage, in every package. Validate
   the redundancy tool (`zettel test redundancy`) first, then fix or replace it.
3. **Shared setup.** Consolidate initialization (harnesses, daemons, stores, e2e
   worlds, fixtures) into shared instances wherever a test does not need its own.
4. **Waits.** Replace every form of waiting with an event or an injected clock.
5. **Tier moves.** Audit every integration and e2e test in every system. One
   stays only if it needs several real components together. Otherwise write the
   unit test equivalent and remove it.
6. **Builds.** Compiling, linking, vet, type checks, byte-compilation and
   protobuf generation.
7. **Reuse precision.** Split units that rerun too often and narrow what each is
   keyed on, the daemon integration unit first.
8. **Elisp, TypeScript and shell suites.** Apply areas 2 to 5 there. Shell alone
   is about 9% of gate CPU.
9. **Production performance.** See below.
10. **Daemon decomposition.** See below.

Areas 2, 3, 4, 5, 7 and 10 all meet in the daemon's integration tests, so their
order there is decided explicitly. Moving or deleting a test comes before
optimizing its setup. Decomposition moves code only after pruning and tier moves
have shrunk what has to move, though its design comes first.

### Who leads what, and which files are whose

An area may read everything. It edits only what it owns, and asks the owner of
any other file.

| Area | Lead | Owns |
| --- | --- | --- |
| 1 Admission | `test-admission` | `testrun/internal/{cores,sched,seats,run,plan,cli}`, `testrun/main.go` |
| 2 Pruning | `test-pruning` | `testrun/internal/redundancy`; unit tests in every Go module |
| 3 Shared setup | `test-shared-setup` | the harnesses: `daemon/integration/harness`, `fakeshim`, `fakegit`, the e2e stack, the store's and sidecar's harnesses, `testrun/testenv` |
| 4 Waits | `test-waits` | clocks and waiting in production Go code, and what tests wait on |
| 5 Tier moves | `test-tier-moves` | which Go integration and e2e tests exist, and the unit tests that replace them |
| 6 Builds | `test-builds` | `testrun/internal/{gobuild,gocache,typecheck}`, build and vet units, protobuf generation |
| 7 Reuse precision | `test-reuse` | `testrun/internal/reuse`, `testrun/roster`, `daemon/reposcans` |
| 8 Elisp, TypeScript and shell suites | `script-suites` | tests of `lisp`, `webapp` and `agent-shim`, the shell harnesses, `testrun/ert`, `testrun/vitest`, and the ERT and vitest files of `testrun/internal/suites`: areas 2 to 5 for them |
| 9 Production performance | `production-performance` | production code of every system |
| 10 Daemon decomposition | `daemon-decomposition` | the daemon's package layout and import rules |

### The order in the daemon's integration tests

1. Tier moves goes first. It decides for each test whether it stays, moves or
   goes, and publishes the list of those that stay.
2. Pruning works on unit tests meanwhile. For integration tests it gives tier
   moves its evidence, and deletes none itself.
3. Shared setup and waits may at once fix the harness and production code, which
   help every test. They convert individual integration tests only once those are
   on the list of what stays.
4. Reuse precision may at once narrow what the integration units depend on. It
   splits the package only after the tier moves for that part have landed.
5. Decomposition designs from the start. It moves code only after the moves for
   that component have landed, and tells production performance before it moves a
   package that area is changing.

### Production performance

- One area lead first lists every system and subsystem worth optimizing, then
  gives each its own team. At least one team per system: the daemon, the store,
  the sidecar, the shim, the webapp and Emacs.
- Large systems get several teams. A likely starting split:
  - Daemon: view resolvers, state client, workspace verbs, merge queue, connect
    server, deploy and handover, session link, prompt queue, startup.
  - Webapp: page load, feed rendering, live updates, memory.
- Slow paths that cross systems, such as switching workspaces or sending a
  prompt, are each assigned to one team. Otherwise every team could improve its
  part while the delay the user feels stays the same.
- Profile real use first (`/zettel-metrics`, `/zettel-profile`), then fix the
  largest costs in latency, CPU and memory.

### Daemon decomposition

The owner's idea is to split the daemon into systems that can scale and deploy
independently, starting by enumerating everything it does. Lines of production
code by component, from the 2026-12-05 module map in section 7 of the refactor
plan:

| Component | Lines |
| --- | --- |
| View resolvers (feed, footer, sidebar, topbar) | 58,000 |
| State client (wsm) | 43,700 |
| Workspace verbs | 38,300 |
| Merge queue | 36,900 |
| Connect server (Emacs, the webapp, agents) | 35,000 |
| Deploy and handover | 25,300 |
| Session link (shims, session watching) | 23,100 |
| Daemon main, the boot wiring | 18,200 |
| Prompt queue | 14,600 |
| Metrics | 5,900 |
| Host integration | 5,400 |
| Service adapters | 4,400 |
| Network | 1,100 |

Six services have already left the daemon: watcher, persistent wifi, resources,
login, news digest and chess boards.

What was found:

- Separate processes alone would not narrow test runs much, because reuse is
  already per package. The cost is in the integration package, which links
  everything, and in how widely packages import each other.
- Every core component sits in one import cycle with the others. A process split
  made now would put sockets inside that cycle, and turn shared database
  transactions into calls that can fail halfway.

The order that follows (working rule):

1. Break the cycle, with components depending on small contract packages.
2. Give each component its own tables and its own integration suite.
3. Move components into their own processes. The merge queue is a candidate for
   the first. The refactor plan keeps it in the daemon because its fix rounds are
   agent turns, so moving it needs a small API for those.

## The baseline and the scoreboard

**Ruling.** No fresh baseline is built. The old repository's metrics from the
last week or so before the move are the baseline. Check that the new
repository's numbers are probably consistent with them, and look into anything
clearly off before relying on it.

- The baseline was recorded with the CPU governor on, and the program runs with it
  off. Gate wall time is therefore compared only between runs with the governor
  in the same state. Gate CPU is the safer comparison across the two.
- Read the baseline from the archived records named below. The live metrics store
  drops anything older than 30 days, and the program may run longer than that.

The scoreboard tracks gate wall time, gate CPU, reuse rate by suite, test count
and lines by tier, and production latencies, CPU and memory. Every area reports
its results against it.

Where the old records are, as `zettel-extraction` reported on 2026-12-23:

- The move leaves Zettel's home where it is, so the metrics store
  (`$ZETTEL_HOME/metrics`) and the test records (`$ZETTEL_HOME/tests`,
  `test-passes`, `test-impact`, `test-history*.json`) stay in place unmodified.
- Two things age records out by themselves: the metrics store keeps 30 days, and
  the daily storage sweep deletes test-reuse records over five days old.
- The test records were therefore copied to
  `$ZETTEL_HOME/archive/doom-tests-2026-12-23`. The metrics store and the test
  records are to be archived again at the move, with services stopped.
- The merge queue and deploy series carry a repository label. The
  `zettel_test_*` series carry none, so there the time of the move tells the old
  repository's records from the new one's.

## What is already measured

Sources: the metrics store's `zettel_test_*` series, the governor's decision
journal, `go list` and git. The shares per gate come from only about 10 gates
recorded since the rename to Zettel on 2026-12-22, so they are approximate and
are to be measured again over more gates.

**A merge**

- Testing takes a median of about 165 s, and about 660 s at the 90th percentile.
  Every other step takes seconds.

**Gate CPU by suite**

- Daemon suite: about 42% in total.
  - Its integration tests alone are about 26% of all gate CPU, in one package
    that links the whole daemon.
- ert and ert-rules about 15%, e2e about 11%, shim about 7%, repo-scans 3.5%,
  webapp 3.4%.

**Gate CPU by program**, over the same gates, of a run total of about 6,091 CPU-s

| Program | CPU-s |
| --- | --- |
| Go test binaries | 1,641 |
| The daemon process inside tests | 1,158 (about 19%) |
| node | 914 |
| Emacs | 882 |
| Shell | 549 |
| The Go toolchain | 523 |

- The daemon suite's build unit alone is 295 CPU-s.
- Daemons booted fresh for one test cost 303 CPU-s, about 5%. Shared boots cost
  36.

**Size**

- 273 daemon packages, 389,628 lines of production Go, 649,562 lines of tests,
  21,219 top-level Go test functions.
- One `time.Sleep` is left in the daemon's Go tests. The rest of the waiting
  takes other forms.

**Reuse**

- Reuse is already per unit: a Go package, a vitest file, an ERT file.
- Of 109 first-parent commits since 2026-12-09 that touch the daemon, the median
  affected 32 of 273 packages, and the 90th percentile 68.
- Commits touching each package: `internal/workspace` 38, `internal/wsm` 31 (with
  67 importers), `internal/resolve/sidebar` 31, `internal/merge` 26,
  `internal/server` 23.
- 45 of 238 first-parent commits touched a `.proto` file.

**An older baseline**, 192 gates from 2026-12-18 to 2026-12-22

- Daemon integration 26% of CPU, e2e 13.9% with nothing reused, repo-scans 6%
  with nothing reused, and 23% of the daemon packages' reuse misses caused only
  by PATH.
- Three changes landed on 2026-12-23 against exactly these:
  `canonical-test-path`, `narrow-daemon-integration` and
  `reusable-e2e-and-scans`. Their effect is not measured yet. Measure it first.

**Unused CPU**, from two runs' per-second journals

- For 84% of gate wall time, a unit waited while the running tests used less than
  their target. Tests were running in nearly all of that time, so it is not a
  stalled gate.
- Run 1, target 11.2 cores: units waiting for 185 s, below target for 140 s at an
  average of 7.9 cores, almost nothing running for about 10 s.
- Run 2, target 8 cores: units waiting for 88 s, below target for 52 s at an
  average of 3.5 cores, almost nothing running for about 9 s.
- Causes seen:
  - The next unit's expected cores would pass the target, so it waits though
    smaller ones might fit.
  - Each decision admits at most one unit, and most decisions come once a second.
  - A unit that just started is counted at its expected cores for about four
    seconds.
  - In run 2, other load on the machine reached the whole-host ceiling.
- The code is `testrun/internal/cores` (`governor.go`, `admission.go`).

## What to read first

Skills, loaded before planning: `/zettel-tests`, `/zettel-workspaces`,
`/zettel-metrics`, `/zettel-profile`, `/zettel-extract-service`. The
`zettel-tests` skill holds 26 measured pitfalls and a list of changes that look
faster and are refused.

Earlier studies in `docs/investigations`, read before repeating them:

- `2026-10-13-timing-sensitive-tests-plan.md`
- `2026-10-14-test-redundancy-measure-qsp.md`
- `2026-10-14-test-cross-product-audit-psv.md`
- `2026-10-14-test-shared-setup-lzb.md`
- `2026-10-14-test-tier-audit-integration-nzx.md`
- `2026-10-14-test-tier-audit-e2e-edj.md`
- `2026-10-14-test-suite-runtime-remediation.md`
- `2026-11-02-flaky-tests.md`
- `2026-11-26-daemon-refactor-plan.md`
  - It records an audit that judged 381 of 549 daemon integration tests to be at
    the wrong tier. Its section 4 names the design causes that hold them there.
    Some have moved since.
