---
name: zettel-tests
description: 'Load BEFORE beginning any work on Zettel tests: writing, changing, reviewing, assessing, auditing, running, speeding up, stabilizing or measuring a test anywhere in the repository, a fixture or harness helper, a suite or roster entry, the test runner and its CPU governor, or profiling where the CPU of a test run goes (`-profile`). Keeps tests fast and cheap WITHOUT losing coverage, under the host CPU governor and the test performance standards; every run goes through `zettel test run`, naming only the tests the change added or changed. Holds the measured test-performance pitfalls and their fixes as a living list.'
allowed-tools: Bash(~/.claude/skills/zettel-workspaces/zettel:*)
---

# Write tests (Zettel)

## The rule

Test performance work NEVER loses coverage. A faster test that tests less is
a regression, whatever it saves. Every change below keeps the same assertions
over the same code paths; it changes only what the test costs to run.

## Running tests: `zettel test run`

Every test run goes through the daemon:
`~/.claude/skills/zettel-workspaces/zettel test run [-workspace WS] SELECTION...`.
This skill is linked in the repository alone, so it calls the installed
`/zettel-workspaces` front door, which runs the main checkout's build.
Never a hand-run `go test`, `npm test`, `emacs -batch`,
`tools/test/background.sh ...` or `tools/test/test-all.sh`. The daemon runs the
workspace's own `tools/test/test-all.sh` with the selection, so the run takes
background priority, the host's one test-CPU budget, and the runner's own
log.

A repository's lead sits on the main checkout, so the branch it
works on lives in a git worktree it cut by hand, which no workspace is
registered at. It runs that worktree's tests with `-worktree DIR`:
`zettel test run -worktree DIR SELECTION...`. Selection paths then lie
in DIR. The daemon refuses `-worktree` from any workspace but a repository's lead,
and for a directory that is no worktree of the lead's repository.

Name only the tests your own work added or changed. Every other test, and
the full suite, runs only in the merge queue's gate: a workspace never runs
the full suite (the metaprompt's "When to run which tests" rules how broad a
run is).

THE RULE SUITES RUN FIRST IN THE MERGE GATE. A rule test, one that reads
the module's sources to hold them to a structural rule, lives in its
language's rule suite (roster `Rules: true`): the daemon's in
`src/daemon/reposcans/daemonrules` (reading sources through
`reposcans/internal/sourcescan`), the elisp's in `src/emacs/lisp/test-rules-*.el`
(`ert-rules`), the webapp's in `src/webapp/rules/` (`webapp-rules`); a scan in
each fails a source-reading test anywhere else. The merge queue's gate runs
every rule suite it selects before the rest of its suites, in the same tests
run (AGENTS.md, "The merge queue's test gate and remediation
contract"). Measured 2026-11-25 with nothing reused: 86 CPU-seconds of units,
6m48s of wall under a loaded host; keep the rule suites that cheap.

Selections (each a repeatable flag; paths relative to the working directory
or absolute, inside the workspace's worktree):

```text
-go DIR                        every test of the Go package in DIR
-go DIR=TestA,TestB/case/sub   those tests; TestB/case/sub is one subtest path
-vitest FILE                   every test of the vitest file
-vitest 'FILE=suite test'      one test or describe block by its full name; repeat the flag for more
-ert FILE                      every test of the ERT file
-ert FILE=test-a,test-b        those ert-deftests; a FILE with no directory (test-x.el) is the one in src/emacs/lisp/, from any directory
-harness SCRIPT                the whole shell harness
-harness SCRIPT=group1,group2  those groups of a harness that lists groups
-suite NAME                    one roster suite, whole
-every-suite                   the whole roster (the merge queue's gate)
```

In a `-go`, `-ert` or `-harness` name list, a comma inside a name is written `\,` and a backslash `\\`, since a Go subtest name may hold a comma.

`-every-suite` is the full suite, the merge queue's gate. A workspace never
names it (owner ruling, 2026-11-15); the one exception is a queue bypass
holder's own landing gate, which stands in for the queue's.

`-rerun`, in place of every selection, runs the workspace's recorded cases:
the daemon records every case each run of the workspace names (a Go subtest
path as its top-level test), and every failing case a merge queue gate reads
off its branch, each once, for the workspace's life. A rerun runs each of
them the tree still holds; a case renamed, moved or deleted since is dropped,
named on stderr, and forgotten, and a record with nothing left to run is
refused. It is the branch's regression set, so a workspace may run it at any
time: it runs only recorded cases, never a whole suite unless one is a
recorded case itself (a failing unit whose tests could not be named), and
never the whole roster. The merge queue's fixing brief has every attempt run
it.

Options:

```text
-coverage                instrument and report coverage; every selection must be a whole suite (-suite or -every-suite); -every-suite measures every system over every tier and fails on a tier it should have run, while a selection reports each system only as far as the selected suites reached it, every line provisional as a partial measurement; the coverage-only suites (the istanbul honesty probes) run in a coverage run of -every-suite, or when named with -suite
-record                  append the run's timings to tools/test/test_time.csv; -every-suite alone, on master, only when the user asks
-runs N                  repeat the run N times, each its own run with its own log (every frame names its run); for a flaky test, repeat just that test
-stop-at-first-failure   stop repeating at the first failing run
-profile                 CPU-profile every unit that runs and the production processes its tests start (see "Profiling a run"); refused with -coverage and -record
-remeasure               bound every selected unit as one never measured, so a unit that legitimately got slower passes and records its new peak; the runner otherwise kills each unit at five times its expected time (`run.BoundFactor`), and one that hangs after three minutes without CPU (`run.IdleWindow`)
-debug-info              compile and link every Go test binary and program with its DWARF debug information, for a debugger; a TEMPORARY debugging measure only, never a standing setting: runs otherwise build without it (-gcflags=all=-dwarf=false -ldflags=-w), which costs less CPU and cache and keeps every stack trace and file:line
-no-reuse -as-user       run every selected unit, reusing no earlier pass; ONLY when the user explicitly asks to measure or debug the tests themselves (owner ruling 2026-11-13); never part of ordinary work, and the daemon refuses it from a workspace
-ungoverned -as-user     run with no CPU governor, on every core; ONLY when the user asks for it (owner ruling 2026-11-13: every run is governed by default, a queue bypass holder's included); the daemon refuses it from a workspace
-cpu-load N -as-user     hold N busy loops for the run's length; ONLY when the user asks for load (owner ruling 2026-10-06); the daemon refuses load from a workspace
```

The command exits 1 when any run of a repeat failed.

Example, run from the repository root:

```bash
~/.claude/skills/zettel-workspaces/zettel test run -go src/daemon/internal/merge=TestQueue/front -ert src/emacs/lisp/test-status.el=zettel-status-test-x
```

Output: one line of protojson per event as it arrives. A run that has to wait
for a RAM disk first prints `waitingForRamDisk`, with what it waits for and
which runs hold the disks, each time that changes, then `ramDiskWaitEnded`:
such a run is not hung, and stopping it only sends it to the back of the line.
Then come `planned` (the units and the run's log path), `unit_ended` per unit (verdict, wall time, per-test
results with each failed test's own failure, and a failed unit's output tail;
the command does not print the per-test `test_ended` events), then `ended` (passed or failed
counts; a run that failed with every unit passing, such as a full run's
placement check, names why in `runFailures`, also said on stderr) or `refused` (a selection naming something the roster does not hold,
or a name the runner cannot find). Read the run's log path from `planned`
for full output.

Exit codes: 0 passed, 1 tests failed, 6 refused (bad selection, unknown
workspace, no selection), 2 the run or the call failed (e.g.
`runner_failed`, which carries the script's exit code and last lines).

A Go integration package (`-tags integration`) is selected by its directory
like any other; the runner knows its tags.

### Which tests are redundant: `zettel test redundancy`

`zettel test redundancy go|vitest|report [-workspace WS] FLAGS` runs
`testrun redundancy` through the daemon, with the tool's own flags (`-out`
absolute or relative to the working directory; every other path relative to
the working directory, inside the worktree). It prints the measurement's
output as it comes and exits 0 when the measurement succeeded.

The measurement runs on the tests service, so a daemon deploy does not end
it: the command follows it to the next daemon and prints each line once. It
gives up, with the reason, once the run cannot be watched again for
`testsclient.UnwatchedBound`. A command that is ended (Ctrl-C, a killed session) ends the measurement too,
since the service stops a run nobody has watched for
`testsclient.UnwatchedBound`. A restart of the tests service loses a
measurement; the command says so and never starts it again, and running it
again with the same `-out` resumes it.

What the tool measures and every flag's meaning:
`AGENTS.md`, "Which tests are redundant".

Example, run from the repository root:

```bash
~/.claude/skills/zettel-workspaces/zettel test redundancy go -module daemon -pkg ./internal/sessionwatcher -out /tmp/redundancy-sessionwatcher
~/.claude/skills/zettel-workspaces/zettel test redundancy vitest -package webapp -tests test/sidebar/row.test.ts -mutate 'src/**/*.ts,src/**/*.tsx' -out /tmp/redundancy-row
```

### Profiling a run: `-profile`

`zettel test run -profile SELECTION...` shows where a run's CPU goes, in
test code and in the production code its tests run. Off by default.

- What it profiles:
  - every Go test binary, through `-test.cpuprofile`;
  - every node process of a vitest unit, workers included, through `--cpu-prof`;
  - every daemon, shim, store and sidecar a test starts, and the auxiliary
    services of a daemon integration test (login, news digest, persistent wifi,
    chess board, Resource Manager, Watcher): each profiles its whole life and writes the
    profile when it stops, and the harness asks a daemon it is about to kill
    for its profile first
    (`src/daemon/integration/harness/profile.go`), so a daemon killed keeps its
    profile too; a daemon that was stopped with SIGSTOP can write none, which
    the test's log says;
  - every ERT chunk, through the elisp CPU profiler, sampling the chunk's
    loads and tests (`tools/test/runner/ert/driver.el`).
- Where the profiles land: `<run log dir>/profiles/`, beside the run's log and
  its failure artifacts, pruned with them.
  - One directory per unit, named by its unit id (`:`, `/` and `#` become `_`).
    - `test.cpu.pprof` is a Go unit's own profile.
    - `CPU.*.cpuprofile` are a vitest unit's node processes.
    - `ert.cpu.eprofile` is an ERT chunk's profile, and `ert.cpu.top.tsv` its
      hottest functions by total and by self samples (samples, share, kind,
      function), readable without Emacs.
  - Inside it, one directory per test that started production processes,
    named by the test the same way.
    - `daemon-<pid>.cpu.pprof`, `zettel-<service>-<pid>.cpu.pprof`, `store-<pid>.cpu.pprof` and
      `sidecar-<pid>.cpu.pprof` are the Go services.
    - `shim-<pid>.cpuprofile` is each shim.
    - `workspaces.tsv` maps each workspace id the test registered to the
      test, one `<workspace id>\t<test>` line each.
  - A shared test daemon (`harness.Suite()`) profiles into the directory
    named `Suite`.
- The run's `ended` event names the directory (`profileDir`), and the command
  says it on stderr.
- A reused unit does not run, so it writes no profile. Profiling a whole suite
  with nothing reused is `-no-reuse -as-user`, the user's alone.
- A merge gate profiles only when its merge asks:
  `zettel workspace finished ... -profile-gate`. Its profiles land beside
  the gate run's log, which the gate's archived output names.
- Reading the profiles:
  - Go: `go tool pprof -top FILE` for the hottest functions, `go tool pprof
    -http=: FILE` to explore. Several files merge into one view: `go tool pprof
    -top FILE1 FILE2...`.
  - The daemon labels its per-workspace work by workspace id
    (`src/daemon/AGENTS.md`, "Profiler labels"): `go tool pprof -tags FILE` lists
    each workspace's share, and `go tool pprof -tagfocus workspace=<id> -top
    FILE` keeps one; `workspaces.tsv` says which test that workspace was.
  - node: load a `.cpuprofile` into Chrome DevTools (Performance, Load
    profile) for a flame chart.
  - ERT: read `ert.cpu.top.tsv` directly; for the call tree,
    `M-x profiler-find-profile` on `ert.cpu.eprofile`.

## Every test obeys the host CPU governor

Owner ruling, 2026-11-13: the tests together average 35% of the host's
cores, their own share that other load does not eat, and never bring the
whole host above 50% (`cores.BaseLimits`). On AC power in High Power Mode
they average 50% and the host reaches 55% (`cores.PoweredLimits`, owner
rulings 2026-11-17 and 2026-11-20), read at every second, so unplugging returns the base
limits for the next unit admitted. The governor
(`tools/test/runner/internal/cores`) measures the tests' CPU apart from the host (every
process carrying `cores.NestedEnv`), averages the last 3 one-second reads, and
admits a unit when tests + its cores fit the target and other + tests + its
cores fit the ceiling. A unit costs its own history at the size it runs at
(`plan.SizedCoresKey`), else at any size, else 2 cores per slot. It admits,
never pauses. Tests keep normal CPU and disk priority (a lower one made their
time depend on the owner's work and tripped limits). The mechanics are in `AGENTS.md`,
"THE TESTS HAVE A TARGET AND THE HOST A CEILING" and "A UNIT'S WIDTH MUST BE THE CORES IT
USES"; read those for how it works, not restated here.

The user may turn the governor off for every run on the host (owner ruling,
2026-12-22), and `zettel test governor status` says how it stands:

```text
zettel test governor status          whether the governor is on or off
zettel test governor off -as-user    a fixed core budget bounds every run together, whatever the host's load
zettel test governor on -as-user     the limits above hold again
```

NEVER switch it either way unless the user asks for that switch in the
moment: off is how the user wants the host, not a fault to repair. The switch
lasts until the user changes it, and a run under way follows it within a
second. While it is off, a plain `zettel test run` needs no `-ungoverned`: a
unit starts when its expected cores fit what is left of the budget the
machine's setup sets (`AGENTS.md`, "WHILE IT IS OFF, A FIXED CORE BUDGET HOLDS
THE TESTS").

A new or changed test or suite must do the following so the governor, or the
core budget, can hold it:

1. **Run only as a testrun unit.** A new suite gets a roster entry
   (`tools/test/runner/roster/roster.go`), never a script, hook or helper that runs
   tests outside `zettel test run`. Work outside a unit holds no cores,
   so nothing counts it or holds it back.
2. **Use exactly the cores its width says.** Pin it (Go: `GOMAXPROCS`, `-p`,
   `-parallel`; vitest `--maxWorkers=1`), or give the roster entry the
   measured width (`Slots`) and cap the unit to it on its own command line.
   While the governor is on, the run summary's "it is not pinned to its width"
   line names a unit that uses more; fix that before landing. Its `core costs`
   lines name, either way, the units that used other cores than their history or
   the default gave them, which the next passing run's history corrects. Measured 2026-10-26: `daemon:integration` units holding 2 seats
   used up to 4.5 cores.
3. **Keep all of its work inside its own process tree, and reap it.** A
   daemon, VM or worker a test starts and leaves running, or reparents
   away, uses CPU nothing accounts for.
4. **Runner-side work that is test load must hold its cores too.** testrun's
   planning `go list -deps ... -test ./...` (measured 109% CPU outside any
   unit) holds the cores of each listing (`reuse.HeldGoList`). Adding
   runner-side work that holds none is refused.

A test's own timeouts are unaffected by CPU waits, since the wait happens
before the unit starts; a harness bound that spans a whole run must allow
for "waiting for CPU" (the run's events carry `waiting_for_cpu` and
`cpu_wait_ended`).

## A Go module's test binaries are built by one command

- Every unit-test binary of a Go module pass (its ordinary pass, and its
  tagged integration pass) is built by ONE build unit, `<suite>:build` or
  `<suite>:build[<tags>]`: `testrun build-tests` runs one `go test -exec`
  over every package (`tools/test/runner/internal/gobuild`), held to its width by `-p`
  and `GOMAXPROCS=2`: half the core budget in force while the governor is off
  (`suites.moduleWidths`), `suites.BuildSlots` while it is on.
- Never a build unit per package, and never a hand-written `go test -c` in a
  unit. Each package's tests still run as their own units against its binary,
  so per-package verdicts, bounds, failure output and reruns by path are
  unchanged; a package that does not compile fails only its own units, with
  its compiler output.
- A step that drops units from a suite (a selection's narrowing, per-package
  reuse) ends with `suites.Units.Finish`, so the build names only the packages
  whose units remain.
- Enforced by `TestEveryRosterGoSuitePlansOneBuildPerPass`
  (`tools/test/runner/internal/suites/modulebuild_test.go`), which fails when a roster
  suite plans any other build unit.

## Every suite declares its inputs; reuse is per unit

- Every roster suite (`tools/test/runner/roster/roster.go`) declares `Reuse`, what its units read beyond what the runner derives, or `NeverReused`, a written reason it can never be reused.
  - `roster.Check` refuses a suite with neither or with both, at the start of every run and in `TestEverySuiteDeclaresItsInputs`, so a new suite lands with its declaration.
  - `NeverReused` is only for a suite no profile can confine (a container's daemon reads the checkout outside it) or whose verdict is not a function of its inputs (a latency measurement).
- Reuse is per UNIT: a Go package (unit or integration, a tagged pass named `<package>[<tags>]`), a vitest test file, an ERT test file, a suite-wide check (`typecheck`, the e2e suite's `vet`), or a whole script or e2e suite.
  - A GoModule suite's package owns its own vet verdict: its check unit (`<suite>:<package>:vet`) belongs to the package's unit, and the pass's one vet (`<suite>:vet`) vets only the packages whose units run. A package without test files is a unit of its vet check alone.
  - A unit's inputs are derived by the tools, never kept by hand: a Go package's from `go list -deps -test` (every package its test binary links, their testdata and embedded files, go.mod, go.sum; an integration pass's from the files its test binary and programs compile and its own testdata, never a dependency's test files or prose), a vitest file's from its import graph, an ERT file's from what it and the helpers load.
  - A run skips every unit whose inputs an earlier green run on the host passed it on, from any workspace: a unit's key is its inputs' bytes, never a checkout path, branch or workspace.
  - Three inputs are not read by their bytes:
    - What git ignores (session state, build output) is never part of a key.
    - Generated protobuf code (`src/proto/gen/`) is read by its symbols: a unit's key holds the fingerprint of every message, enum and service its other inputs name (a string counts, but for prose that says a service's bare name in Go; a comment counts outside Go alone), when the unit reads the generated file declaring it, closed over what each holds, so a comment-only `.proto` edit re-runs nothing and a changed symbol re-runs only the units that name it (`tools/test/runner/internal/reuse/bindings.go`). The symbols are read from the generated Go and TypeScript files themselves, never from `src/proto/src`, so a `.proto` edited and not regenerated changes no key; Swift's generated files are read by their bytes. A generated file a test reads as text (`confine.InputSet.AddText`) is read by its bytes.
    - A Markdown document (`.md`) in a directory a suite declares, or that is derived for it, is read by its name and executable bit alone, and the sandbox refuses its contents, so a documentation edit reruns only the tests that check the document.
      - A test that reads one names that file under its own unit in `Reuse.Units`; a file that code embeds or imports is read already.
      - A unit that reads a directory's Markdown as data (`harness/prompts/`, a skill's runbooks) names the directory in `Reuse.Markdown`, whose comment in `tools/test/runner/roster/roster.go` says what stays unkeyed.
      - A refused document is `EPERM`, or looks like a missing file to a test that swallows the error: declare it, never drop the check.
  - What a whole-suite unit hands to a node tool it starts itself (the e2e suite's webapp layer) is named as `Reuse.Imports`, files or directories of them, and derived from their import graphs.
  - A scan of the checkout (`repo-scans`, `Reuse.SourcesOnly`) is refused what git ignores, so it lists files through `src/daemon/reposcans/internal/repofiles`, never `filepath.WalkDir`, `filepath.Glob` or `os.ReadDir`, and reads and parses files through `repofiles.ReadFile` and `sourcescan.ParseFile`, which do each once a process. It goes in the package that already reads its trees (`src/daemon/reposcans/doc.go`).
  - A script suite with `Reuse.Scripts` reads its script and, transitively, every script of those directories one it reads names, never a whole directory. A name counts as a whole word outside whole-line comments and messages printed to stderr. The shell scripts among its `Reuse.Inputs` are read the same way. A script reached by a name built at run time is declared.
  - A unit that passed is recorded though its suite failed, so the rerun after a fix runs only the failed units and those whose inputs the fix touched.
- Each unit runs confined to exactly the inputs its key covers. A test failing with "Operation not permitted" on a checkout file reads an undeclared input.
  - A vitest batch failing with "reads that only another file ... declares" names the file and the path: declare the path under that file in the suite's `Reuse.Units`.
  - Declare it for that unit in `Reuse.Units["<unit>"]`, or in `Reuse.Inputs` only when every unit of the suite reads it. Never widen a profile.
  - A refused read does not always say "operation not permitted": a listing of an undeclared directory comes back EMPTY (`filepath.Glob` drops the refusal), so a scan that globs a directory fails on finding nothing. Its declaration is the directory (a `/`-suffixed subtree).
  - A path that does not exist is refused the same way. When a tool looks for a file, finds it missing and would carry on, declare the path in the suite's `Reuse.Lookups`.
  - A vitest file reads a file of `src/proto/vocab/` by importing it, or by `new URL("<literal path>", import.meta.url)`, so its import graph holds it. A path built from a template is seen by no graph and is refused.
  - A harness never walks the checkout itself: the walk is a repository scan in `src/daemon/reposcans` (`checkoutscans` for one of every file), and the harness tests the script on fixtures with ordinary inputs.
  - What a unit reads of the HOST that no file, tool or keyed variable holds (who is signed in, a CPU clamp) is a `Reuse.HostFacts` entry of that unit: a command of the checkout whose output's digest joins the key.
  - A unit that reads `src/proto/gen/` as text rather than through its symbols is named in `Reuse.BindingBytes`, which keys it on the bytes.
  - A vitest file that imports by a computed path (`import(url)`, a template) is refused as the run is planned, since its import graph cannot hold what it loads. Import a quoted path, or name the call in `roster.ComputedImports` with why it can load nothing of the checkout its graph misses.
  - A vitest config, a setup file, or a module either imports never names a directory by `new URL(...)` or a glob: every test file of the suite would be keyed on it, so it is refused as the run is planned. Resolve the one path it needs from `import.meta.url`, or name the directory in the test that walks it. A helper module that names one goes in a file of its own, since it is an input of every test that imports the helper.
  - A unit whose reads cannot be enumerated goes in `Reuse.Never` with why: it runs unconfined and is never recorded.
  - A targeted run (`-go DIR=Test`, `-vitest FILE=name`) is confined the same way, so a named test that adds an undeclared read fails in it too, though it proves only the reads of the tests it ran.
- vitest and ERT files run in BATCHES, one process per batch (`tools/test/runner/internal/suites/batch.go`): files of one area (a vitest file's most imported `src/` directory, an ERT file's module family), at most the suite's own `Batch.Max` per batch, areas under its `Batch.Min` pooled (`roster.Suite.Batch`, default 48 and 12). A batch is one process, but reuse is per FILE (`reuse.decideBatch`): a batch runs only its files whose own inputs changed since each last passed, confined to those files' inputs together, and regrouping files or changing a suite's batch size never forces a rerun; so a batch's size trades only process starts.
  - Accepted caveat: a file that passed beside some files is taken to pass beside any others; a cross-file leak that hides is a defect fixed at its source (`AGENTS.md`, "Integration tests share one canonical process, each case on its own slice").
  - A file its suite never reuses (`Reuse.Never`) is a batch of its own, and so is an ERT file that declares inputs of its own (`Reuse.Units`): each such declaration costs one more Emacs start when the file reruns.
  - A suite's batch size is tuned by bisecting toward the best batch count: change its `Batch`, then compare the suite's average CPU seconds per merge-gate run over about 10 real merges before and after (`zettel_test_unit_cpu_seconds` through `/zettel-metrics`). A full run's CPU is the starting estimate (with per-file reuse a size trades only process starts); real merges decide.
  - Measured 2026-11-20, before per-file reuse (one full run each, loaded host): webapp 364 CPU-s at 48/12 against 428 at 96/24; at 192/48 one process of 146 files overflowed its stack, from computed-style wrappers stacked file over file (fixed in `test/animations.ts`).
- How keys, profiles and records work is `AGENTS.md`, "A run reuses an earlier pass of each unit's exact inputs".

## Test performance standards (owner rulings, 2026-11-12 and 2026-11-13)

- A change that makes a suite slower or costlier is a defect, fixed before it lands. Report it in numbers: the suite's wall time and CPU before and after.
- vitest and ERT stay batched; one process per file came back once and made `webapp` take 15.6 minutes in the gate (pitfall 15).
- `NeverReused` is the owner's to grant: a new never-reused suite, or a suite becoming one, needs their approval. Today's list is the coverage-only suites and the `e2e-perf` measurements.
- No test needs Docker; the Emacs e2e layer was removed for it (2026-11-13, reviewed 2026-11-20, `tests/e2e/AGENTS.md`). An e2e step proves a real seam and names it (`Seam:`); what one system can prove goes to that system's tier.
- Measuring what the suites cost is done only at the user's explicit request: `-no-reuse -as-user`, fresh then rerun, in High Power Mode (Low Power roughly doubles the times), reported per suite. Reference, 2026-11-13, governed: `webapp`+`shim`+`ert` fresh 4.7 min, rerun 10s.

## E2E coverage is a step of a scenario

- A new top-level e2e test is only for an entirely new, large feature, and it is itself a scenario (`scenario(t, steps...)` in `tests/e2e/scenarios_test.go`).
- Any other e2e coverage is a new step inside the existing scenario whose subject it extends: a `testXxx(t *testing.T)` function in the file of its subject, listed in that scenario's `scenario(...)` call.
- A step takes its world per `AGENTS.md` "Integration tests share one canonical process, each case on its own slice".
- Why (owner ruling, 2026-10-31): the merge gate runs every e2e test side by side under the host's 35% CPU cap; tests that pass alone failed there waiting on a CPU inside their 5-6s bounds (in the 72h before 2026-10-31, `TestEmacsTabsRehydrateFromTheRosterOnConnect` failed 8 gate runs and `TestEmacsKillCloseLeavesTheTabOrderAlone` 6, across unrelated merges). Scenarios cap the concurrent worlds at the number of scenarios. The owner accepted "god tests" for this.
- Layout and how a step reruns: `tests/e2e/AGENTS.md`, "Every world-building test is a step of a scenario".

## Synchronization: events, never time

A flaky test is a test whose verdict depends on timing. Owner ruling,
2026-11-02: the suites carry none. Every rule below applies to test code and
to every harness, fake and fixture a test uses, in every language.

### No sleep stands in for an event

- A test waits for the EVENT it needs: a channel receive, a `sync.WaitGroup`,
  a mutex or condition variable, a process exit, a line on an inherited pipe,
  a stream frame, a promise or deferred the fake resolves, a log record.
- NEVER `time.Sleep`, `setTimeout(r, ms)`, `sleep-for`/`sit-for`, a timed
  `accept-process-output`, or shell `sleep N` to let something happen first.
  A sleep that passes today fails under the gate's load tomorrow.
- A sleep loop is a sleep: polling a condition every few milliseconds is
  allowed only when no event exists, and then the poll obeys the fault latch
  rule below.
- A fixture that must report something (a pid, its readiness, that it
  trapped a signal) reports it over a pipe the test reads, never through a
  file the test polls for.
- A fake whose call a test awaits signals the call (a channel, a resolved
  deferred), so the test never polls a recorder.
- Time itself is the subject only through a fake clock: Go's
  `clocktest.Fake` (`zettel/logging/clock/clocktest`: `Advance` moves it,
  `AwaitArmed` waits until the code under test has armed the wait, `NextAsked`
  answers a loop's waits one by one, `ElapseWhen` runs a whole schedule in no
  time, `ExpireWhen` ends a context as it is made), vitest fake timers, ERT's stubbed `current-time`. No Go file writes a
  clock of its own, in tests or production
  (`TestNoOtherPackageWritesItsOwnClock`), and a test that only needs an
  instant passes a fixed one. A
  `setTimeout(r, 0)` flush is a sleep too when the work it waits for is not
  one macrotask; await that work's own promise.
- A negative assertion ("X never happens") is not a window of time: order it
  against a later positive event that the system emits only after X would
  have happened.

### A wait fails at its dependency's failure, not at its bound

- Every process a harness spawns (the daemon, a shim, the store, the sidecar,
  Emacs, a fake daemon, Xvfb) has ONE FAULT LATCH, owned by the harness that
  spawned it. The latch closes, with its cause, the moment the process:
  - exits when nobody asked it to,
  - writes a record that would fail the test anyway (an ERROR, or a WARN the
    test did not declare with `ExpectWarnings`),
  - reports that it could not start (its boot refusal, its readiness error).
- Every wait selects on the latches of the processes it depends on, beside
  its event and its bound. The test then fails at that instant, naming the
  dependency's own record and its stderr or log tail, instead of failing
  seconds later with "never satisfied".
- A test declares what it provokes BEFORE it provokes it, since a record
  written before its declaration closes the latch. In the daemon harness:
  - a boot's warnings go in `harness.Opts.ExpectWarnings`, never in an
    `ExpectWarnings` call after `StartDaemon` returns (the daemon writes them
    while it boots);
  - a mid-life warning is declared right after its daemon is made, before
    the act that writes it;
  - a failing exit that is the subject is declared with
    `Daemon.ExpectFailedExit` (or `Opts.ExpectEarlyExit` for a refused
    boot); `Daemon.AwaitExit` itself is never ended by the exit it awaits.
- A dependency that initializes asynchronously reports its failed boot at
  once (its exit, its refusal record), and the harness's readiness wait ends
  on that report. A readiness wait that only times out is a defect.
- A failed call inside a polled form is a failure, not a value: a poll that
  gets an error back from the thing it asks (an elisp signal, a refused rpc,
  a 4xx from a fake) fails with that error unless the test declared the
  error an expected intermediate state.
- The bound stays, as the FALLBACK for a hang that writes nothing and does
  not exit. Its size comes from the metaprompt, "Every timeout is two to three times
  the measured expected time of what it bounds", on the granted clock where the harness has one. A timeout is never the
  main channel a failure has.
- Shared wait primitives own this, so a test cannot forget it: the daemon
  integration harness's `Await*` family, the e2e `AwaitEval`/`AwaitView`
  helpers, ERT's `zettel-workspace-itest--wait-until`, and the vitest harness waits.
  A new wait goes through one of them, or adds the latch to its own select;
  a wait loop hand-rolled without the latch is refused.

### A resource that is not the subject is built once

- A test builds fresh only what it tests. A dependency that is not the
  subject (the fake git, a compiled fake, Xvfb, a Doom boot, the store and
  sidecar under a daemon test, a copied fixture tree, a module re-import) is
  built ONCE per test process (`TestMain`, `sync.Once`, `testenv.ProgramOr`,
  `harness.Suite()`, a vitest `globalSetup`) and each case takes its own
  slice of it: a hard link, a key prefix, a fresh workspace, a fresh buffer.
- Our own service under test runs as ONE canonical process per test process
  that every integration case shares on its own slice. A case starts its own
  only for the two reasons AGENTS.md "Integration tests share one canonical process, each case on its own slice" names: process-wide
  state another case touches or the case cannot restore (one process shared by
  every case needing that precondition) and the process's own lifecycle (a
  fresh one). Starting the service per case is the most
  expensive pitfall measured (2026-11-20: per-case daemons were 69% of the
  daemon suite's CPU per merge gate); pitfall 19.
- What a case may share is ruled by AGENTS.md "Integration tests share one canonical process, each case on its own slice".

### Sharing by suite

Each suite's entry names how a new test takes the shared process; its AGENTS.md
section holds the rest.

- **Daemon integration (`src/daemon/integration`)**: a case takes the canonical daemon with `newCanonical(t)`, `newCanonicalRegistered(t)` or `canonicalView(t)`; its slice is its own repository and workspace, and an id it mints (a turn id, a URL a stub records) carries its workspace id, since a turn id is unique across the daemon.
  - A case uses daemon-wide state there only if no other case touches that state and the case restores it; otherwise it joins the group daemon, whose cases run one at a time (`newInGroup(t, groupHostState)`, `viewInGroup`). Only a case whose subject is the daemon's own lifecycle starts a fresh daemon; a view's idle barrier (`ExpectNoPush`, `ExpectFileUnchanged`) waits only for its own workspaces' work.
  - The rest: `src/daemon/AGENTS.md`, "The integration suite's canonical daemon".
  - A helper of its harness is unused only when the `e2e` module also vets without it, plain and with `-tags perf` and `-tags realtest`: `e2e` imports the harness, and a default build sees neither tag's files.
- **webapp integration** (`src/webapp/test/integration/`): `const shared = sharedMount(options)` at a file's top, then `harness = await shared()` in a case; a case's slice is its own turn (its rows, removed at its end), its own fake-daemon script and calls, and its handed panels.
  - The mount is per FILE, not per worker, because the setup resets the page before each file; chrome (footer, topbar, rail) is pushed onto it, and what a case opens through a control is undone by the file's `endCase`.
  - The rest: `src/webapp/AGENTS.md`, "Integration cases share one mounted app".
- **shim** (`src/shim/claude`): a case takes the file's shim with `canonicalSession()` (`test/integration-support/canonical.ts`); a shim hosts ONE session, so a case's slice is its turns.
  - Mint ids with `uniqueTurn()`, hand every one to `endsTurn`, and read the store, log and transcript through `since(...)`; a shared precondition is a `groupShim`/`groupSession` key.
  - The rest: `src/shim/claude/AGENTS.md`, "Integration cases share the canonical shim".
- **ERT integration (`src/emacs/lisp/test-integration-helpers.el`)**: a scenario takes the shared fake daemon through `zettel-workspace-itest--with-fake-daemon`; there is ONE fake daemon per batch Emacs process, started on the first scenario and reaped at exit, and `zettel-workspace-itest--begin-scenario` resets it on the way IN (two `/_fake/reset`s around the subscriber drain, the state root swept, the address re-published), so a case's slice is the whole fake for its own run, since ERT runs one test at a time.
  - Newcomers get wrong: production's process-global tables (workspaces, host names, prompt queue, selection slot, timers, log targets) are let-bound per scenario inside the macro, so a new process-global table a feature adds must join that binding list or it leaks between scenarios; only a case whose subject is a daemon's own lifecycle (a bounce, a second daemon, a cold start) starts another, through `zettel-workspace-itest--with-second-daemon` or `zettel-workspace-itest--with-cold-start`.
  - The rest: `AGENTS.md`, "ONE fake daemon serves a whole suite run".
- **e2e** (`tests/e2e/`): a scenario step takes `stack.SharedWorld(t)` and registers its own workspace (`w.NewWorkspace(t)`); a step whose subject is the daemon's lifecycle (deploy, stop, cold boot) takes `stack.ScenarioLifecycleWorld(t, daemonOpts)`, a fresh daemon and sidecar on its scenario's shared store; only a step that stops or restarts the store builds `stack.NewWorld`.
  - A glob of the account root narrows to the step's own `harness.ProjectDir(w.DefaultConfigDir, ws.GetDir())`, and a provoked warning is declared with `w.ExpectWarningsFor(ws, ...)`; a targeted run puts each step in its own process, so sharing only shows when a scenario runs whole.
  - The rest: `tests/e2e/AGENTS.md`, "Scenario steps share one World per precondition".

### Finding and fixing a flake

- Gate history is the first evidence: every gate archive is under
  `$ZETTEL_HOME/state/merge-logs/`; a test that failed across unrelated
  branches, or failed one round and passed the next, is a flake.
- Reproduce with `zettel test run ... -runs N` on just that test; never
  under added load unless the user asks.
- The fix removes the timing dependency at its source: production first when
  the race is in the product, the harness when the test read an intermediate
  state. Raising a bound, adding a retry, or rerunning is refused.

## Log calls are sites, and their templates are kept stable

Every log call in every runtime passes its helper a literal template with
named placeholders (`"timed out connecting to shim {shim} after {elapsed}"`
with the values named), and every record carries the call's `site` key and
`template`. The rule's one home is `docs/developer/logging-contract.md` "Log sites"; what a
test author needs from it:

- A site's key is the first 12 hex of the sha256 of the runtime, the calling
  function (in TypeScript, the logger's static scope) and the template. It is
  the same for every record the call writes, whatever values they carry.
- Change a template only when it is really necessary. Rewording a template,
  or renaming or moving the function it is written in, gives its site a NEW
  key, which detaches the site from its history: the production checks then
  read it as a site that never fired before.
- A test asserting a record matches on its operation and its rendered
  message, as before; it may also assert its `Template` or `Site`.
- Each runtime has a static scan test over every log call in its source. A
  scan failure names the call: a placeholder its named values lack, two calls
  in one function writing one template (give each its own wording), or two
  colliding keys.

## The rules this builds on

They are owned elsewhere; read them, do not restate them:

- `AGENTS.md`: one test file per source file, one edge
  case per test, every change tested, the test-run cadence, the shared suite
  slot.
- `src/daemon/AGENTS.md`, `src/webapp/AGENTS.md`, `src/emacs/lisp/AGENTS.md`,
  `src/shim/AGENTS.md`, `src/shim/claude/AGENTS.md`, `src/store/AGENTS.md`, `src/sidecar/claude/AGENTS.md`: each suite's exact test and lint invocations.
- Go: table-driven tests in Arrange/Act/Assert.
- No real git in any test (the fake git); mock external dependencies only.
  Owner approval, 2026-10-12: the daemon's TEST logs and TEST state may live
  in memory (the in-memory state seam; the log pipe was tried and rejected,
  pitfall 2). Our own systems
  otherwise run for real.
  - A test found running real `git`, whoever wrote it and however long it has
    stood, is fixed in the same work to use the fake git (`tools/test/fake-git.sh`,
    `src/daemon/integration/fakegit`); finding it is never a reason to leave it
    or to report it as pre-existing (owner ruling, 2026-11-17).
  - This replaces the before-and-after checkout comparison
    `.claude/safe-test-run.sh` used to make, which could not tell a test's
    change from the agent's own edits; the wrapper now checks only the refs
    the run's own git moves.
- Each system's `## Performance lessons (living document)` section in its
  AGENTS.md: that system's own lessons.

## Pitfalls and their fixes (measured)

Each entry: the pitfall, the evidence, the fix, where it landed, and its
coverage impact (always none).

1. **Copying a fixture binary per test.**
   - Evidence: every daemon start copied the 3.3MB fake git into its fakebin: ~3GB written per daemon suite, its largest single writer (2026-10-12).
   - Fix: hard-link the suite's one built binary (`harness.InstallFakeGit`, da3219969). The stray sweep matches by argv, which names the link's path exactly as the copy's.
   - General form: build a fixture ONCE per package (TestMain / `sync.Once`), give each test its own isolated view (a link, a namespace, a key prefix), never a per-test copy.

2. **Funnelling every test daemon's logs through the one test process. REJECTED.**
   - What was tried: the test log pipe (`ZETTEL_TEST_LOG_PIPE`, 49cfaafc6), records over a unix socket into the harness's memory, files only for a failed test. It halved the test binary's writes (553MB -> 283MB), about 0.5MB per test.
   - Why it was reverted (2026-10-12, 4e5d4c563): under load the daemon integration suite failed broadly, a different set of waits timing out each run. The daemons' log writes blocked on a collector that had fallen behind.
   - Why making the daemon's writes non-blocking did not save it (branch `logpipe-v2`, measured with three copies of the integration package at once): the daemons no longer stalled, but each copy still failed 5-8 tests against master's 1 failure in all three, with file logs under the same three-copy load. Every daemon's logs still went through ONE collector in ONE test process; starved of CPU under load, its reads, barriers and log awaits fell behind.
   - Lesson: do not centralize per-process I/O into the test process to save bytes. Files let each daemon write straight to the kernel and each reader read independently; on the RAM disk they cost almost nothing. Cut the record VOLUME instead (pitfall 4).

3. **Test SQLite on disk.**
   - Fix: the in-memory state seam (`ZETTEL_TEST_STATE_IN_MEMORY`, 510ee7408, 0515d102a, 61621f034). ~570 of ~790 integration daemon starts run on memory.
   - Pitfall inside the fix: a test that starts a SUCCESSOR daemon on the same state root (restart, handover, crash recovery) or reads `wsm.db` must start its first daemon with `harness.Opts{DurableState: true}`. The harness refuses loudly otherwise ("was started on in-memory state, so nothing of it outlived its daemon"); never silence that, set the option (6146f4fce).

4. **Debug-logging volume.**
   - Evidence: the integration suite runs its daemons at debug; the sidebar re-logged every workspace's unchanged row decisions on every render, in each of three views (26% of a test daemon's records).
   - Fix: log a decision when it CHANGES, with one record counting what was skipped (40482a061). Prefer that over lowering a record's level: the suite asserts debug records.

5. **Wait bounds sized on an idle host.**
   - Evidence: wait-bound tests run 5-7x slower inside a full run than alone (ERT integration files 3.4s -> 28s; an e2e successor test 1.7s -> 10.5s, past its 5s bound) (docs/investigations/2026-10-11-test-speed.md).
   - Fix: a bound is two to three times the healthy max OBSERVED UNDER REALISTIC CONCURRENCY (a full run), stated at the site with its measurement; a genuinely long wait gets its own explicit bound. Never fix a flaky wait by raising a timeout without that measurement.
   - Sizing rule: the metaprompt, "Every timeout is two to three times the measured expected time of what it bounds".

6. **The macOS RAM disk throttles low-priority I/O.**
   - Evidence: units run at `taskpolicy -d utility`; on the run's RAM disk a 4KB fsync is p50 0.1ms but p90 166ms, p99 330ms during a run, and 86ms per fsync whenever default-tier I/O touches the same volume (the SSD shows no such effect) (test-speed investigation, fourth round).
   - Consequence for test design: every fsync and every small write in a hot test loop can cost tens of milliseconds under load. Write less (pitfalls 2-4), batch, and never fsync in a test unless the fsync is the subject.

7. **Running tests beyond the ones the change added or changed.**
   - Evidence: the host has ONE suite slot shared by every session's full runs and every merge gate; gates waited 64-338s for it before any suite started, and a load average of 25-95 turned timing-sensitive tests red across unrelated merges (docs/investigations/2026-10-12-merge-queue-latency.md).
   - Fix: run only the tests your own work added or changed, through `zettel test run` (see "Running tests"); every other test is the merge queue's gate.

8. **Sequential waits that could overlap.**
   - Fix: `t.Parallel()` with per-test isolation (own temp dirs, own state roots, own sockets); wait-bound packages overlap 8 tests per chunk (df9f409ed; 16 per chunk was slower and failed).

9. **Speculative work that is thrown away.**
   - Evidence: merge-queue gates passed on a tip that then moved, and restart-cut gates re-ran from scratch, including their slot wait (merge-queue latency report).
   - Fix in tests: do not start work whose result the test then discards (a full fixture for a test that asserts a refusal at the first call; a second daemon a test never talks to).

10. **Process spawns and polls in the harness.**
    - Fixes that kept coverage: `isZombie` reads the kernel's state in process instead of spawning `ps` (409602c36); the log reader decodes only what was appended since its last read.

11. **A fixture that costs more than the test it serves, built per test.**
    - Evidence (2026-10-14, solo, steady state): an e2e `World` costs about 2.7s wall to build and tear down, a fresh workspace inside a running one 0.30-0.41s; three tests on three Worlds took 7.80s and 1.33 CPU-s, on one World 2.36s and 0.72 CPU-s. A daemon-integration `newOpened` fixture costs 0.14s, which is not worth sharing (docs/investigations/2026-10-14-test-shared-setup-lzb.md).
    - Fix: share the fixture, never a slice of it: `SharedWorld(t)` (e2e) builds one default World per test process, owned by `harness.Suite()`, and each test takes a `harness.Daemon.View` with its own sweep over the workspaces it registered. The rule is AGENTS.md "Integration tests share one canonical process, each case on its own slice".
    - Coverage impact: none; every test keeps its own case, workspace and failure.

12. **Too many e2e worlds at once in the gate.**
    - Evidence: the 8 and 6 gate failures above, each logging up to about 1s "waiting for a CPU" per wait (2026-10-31, merge-queue-retest-rounds' analysis).
    - Fix: 113 world-building top-level tests became 12 scenarios whose steps run in order (`tests/e2e/scenarios_test.go`); the gate reruns a failed step alone by its path (src/daemon/internal/merge/failingtests.go `deepest`, testrun gotest.PathsPatterns).
    - Measured (2026-10-31, solo): the Go e2e chunk 21.3s -> 16.3s wall; the Emacs layer's `go test` 64.2s -> 74.3s, its longest scenario (`TestEmacsWorkspaces`) 40.9s.
    - Coverage impact: none; every former test runs whole as a step, its body unchanged but for its `t.Parallel()`.

13. **A wait that learns of its dependency's failure only from its bound.**
    - Evidence: every flake in the merge gates from 2026-10-30 to 2026-11-02 was a wait running out its bound while its dependency had already failed: a page that hung on a Vite chunk cycle and never drew (`TestEmacsKillCloseLeavesTheTabOrderAlone`, 5 branches; `TestEmacsTabsRehydrateFromTheRosterOnConnect`, 4), a registration refused in silence (`TestDoom/*`, 4 steps at 5s each), a successor that closed the gap a test meant to read (`TestHandoverTransfersAFreeWorkspaceThroughTheAdoptionRendezvous`, 2). Each read as "slow under load" (docs/investigations/2026-11-02-flaky-tests.md).
    - Fix: the fault latch (see "Synchronization: events, never time"); the dependency's failure ends the wait with its own record.
    - Coverage impact: none; a wait that fails sooner asserts the same thing.

14. **A build unit per Go package, and a whole suite rerun for one package's change.**
    - Evidence (merge gate, `$ZETTEL_HOME/state/merge-logs/abc9582429d943eb-tests-1.log`): 514 units, 960s wall, 1,785 CPU-s; the daemon suite alone planned 340 units, 167 of them `:build` units (230s of unit wall, 281 CPU-s), each a `go test -c` that re-linked what the others had just compiled. A change to any daemon file reran all of it.
    - Fix 1: one build command per module pass ("A Go module's test binaries are built by one command"). Measured (2026-11-11, full `-suite daemon` runs under the CPU governor): the daemon suite plans 175 units; its builds are two units, `daemon:build` 82.7-92.2 CPU-s (49-56s wall at `-p=2`) and `daemon:build[integration]` 4.7 CPU-s.
    - Fix 2: each daemon unit-test package is reused on its own green pass ("Every suite declares its inputs; reuse is per unit"), now every unit of every suite. Measured (2026-11-11): with a one-line change to `internal/runecap` (22 dependent test packages), 114 packages were reused and 61 units ran, 259 CPU-s against 792 CPU-s for the same suite with nothing reused; `daemon:build` built only the remaining packages, 26.4 CPU-s.
    - Coverage impact: none; every package's tests run as their own units against the same binaries, and a reused package's pass is of exactly its inputs.

15. **One process per vitest or ERT file.**
    - Evidence: per-unit reuse (450f3ccd79) ran each file in its own process; a vitest process costs about 12s beyond its tests, so the gate's `webapp` went from 2.3 to 15.6 min and `ert` from 1.1 to 3.8 (2026-11-12).
    - Fix: area batches ("Every suite declares its inputs"), 0.425.8. Governed, High Power, 2026-11-13: `webapp` units sum 2.9 min, longest 0.9.
    - Coverage impact: none; every file still runs, confined to its batch's inputs.
    - 2026-11-20: reuse became per file within a batch (`reuse.decideBatch`), so a batch's size no longer decides what reruns, only how many processes start.

16. **Measuring in Low Power Mode.**
    - Evidence: persistent-wifi mode held the machine in Low Power with the lid open; an ungoverned run's longest units took about twice what the governed High Power run's did (2026-11-13).
    - Fix: check `pmset -g` shows `powermode 2` before any measurement; persistent wifi now changes the energy mode only on lid close and open (0.427.1).
    - Coverage impact: none.

17. **A platform guarantee assumed, not checked.**
    - Evidence: the e2e Emacs teardown's `awaitFindable` (since removed with the Emacs layer) polled `/proc` for a stand-in on the premise "Start returns at the fork". Replaced by a one-shot invariant check, it failed on its first linux run (2026-11-02): linux wakes the vfork parent at `exec_mmap`, before the new environment is published, so `/proc/<pid>/environ` can lag `cmd.Start`.
    - Fix: assert a believed guarantee loudly once, and keep a wait only where it fails; the wait stays a poll (no event exists) that ends at the stand-in's exit.
    - Coverage impact: none.

18. **A fault latch finds the defects a suite was silently carrying.**
    - Evidence: the Emacs e2e layer's elisp record latch (never landed; the layer was removed) failed every scenario on its first run, twice: a sandbox-only bytecode ERROR and a panel-finder record logged with no scope, both written in every scenario for weeks with nobody reading them (2026-11-02).
    - Fix: land a latch only after a run of the whole suite under it, and fix each record it finds at the source; declare one (`ExpectWarnings`) only when the test provokes it on purpose.
    - Coverage impact: none; the latch adds failures, never removes them.

19. **A service process started per integration case.**
    - Evidence (2026-11-20): the merge-queue gate metrics over the 29 merges put the daemon suite at about 920 CPU-s per gate, 637 of it (69%) in daemon:integration units whose ~546 top-level tests nearly each start their own daemon; daemon:integration[integration]#01 used 5.5 CPU-s per wall second.
    - Fix: one canonical process per test process, per AGENTS.md "Integration tests share one canonical process, each case on its own slice"; conversion under way per suite (daemon, webapp, shim).
    - Coverage impact: none; every case keeps its name and assertions, scoped to its own slice.

20. **Build CPU spent on debug information, a re-vetted module, an unpinned program build and a full typecheck.**
    - Evidence (2026-11-20, one run each, warm, at the build unit's width): linking every daemon test binary cost 88 CPU-s with DWARF and 71 without (`-ldflags=-w`), the daemon program 9.6 and 4.8; `go vet` of all 188 daemon packages cost about 16.3 CPU-s, 94 of them 9.5, 47 of them 4.9; a program build held to one slot used 1.17-1.45 cores in the gates; the webapp's full `tsc --noEmit` cost 19-20 CPU-s, the shim's 16.3-16.9.
    - Fix: every run links without DWARF unless `-debug-info`; each package's vet belongs to its own reuse unit, so a gate vets only the packages it runs; a program build holds `BuildSlots`, pinned as the module build is; webapp and shim typecheck incrementally with declaration emit, each worktree seeded from the host's newest passing typecheck (`testrun typecheck`). Seeded from another worktree, the webapp's typecheck cost 5.8 CPU-s with nothing changed and 4.9 after a body edit to a file sixteen files import.
    - Pitfall inside the fix: incremental `tsc` under `--noEmit` keys a file's signature on its text, so a body edit to that file cost 26.1 CPU-s, more than the full check. Declaration emit makes the signature its declarations.
    - 2026-12-23: the typecheck alone moved to TypeScript 7, the native compiler (`typescript-native` in each package; `typescript` 5 stays for eslint, knip and our scans, since 7 answers no such API). At `GOMAXPROCS=2` the webapp cost 23.6 CPU-s with no state and 4.0 unchanged under 5, 3.8 and 0.9 under 7; the shim 13.0 and 3.1, then 2.7 and 0.7. A seed is kept per compiler version (`tools/test/runner/internal/typecheck`).
    - Coverage impact: none; every binary, package and file is still built, vetted and typechecked, and tsc compares every source by the hash of its text.

21. **Every vitest process re-transforming the same modules.**
    - Evidence (2026-11-20): on vitest 2.1.9 a 48-file webapp batch cost 25-34 CPU-s, about a third of it transforming modules every earlier process of the run had already transformed; the gate's webapp suite cost 269.3 CPU-s and the shim's 197.8 (gate 06af8b3d47e14195, nothing reused).
    - Fix: vitest 5.1.1 (vite 7.3.8; vite 8 would have replaced the production bundle's Rollup) and its persistent module cache, kept per worktree (`vitestModuleCacheDir` in `src/webapp/vite-cache.ts` and in the shim's own `vite-cache.ts`; the shim's lay in the shared `node_modules` until 2026-12-24, where it reached 676 MB). Each entry is keyed by the module's path and its text's hash, so a confined unit never reads one for a changed source. Measured unit by unit in full `-suite` runs: webapp 176.3 CPU-s, shim 140.3 (cache cold).
    - Pitfalls the upgrade surfaced, each a fix at its source: a second `vi.spyOn` of the same method returns the spy already installed, so a spy per fixture recursed; a getter spy and a setter spy on one accessor restored the mocked getter for every later file; files that left the root element's attributes or the document's own properties behind failed others once vitest 5 reordered the files (`src/webapp/test/setup-shared-worker.ts` now starts every test on a bare root element and the document as the environment made it); a module reading an import at its top level inside an import cycle read `undefined` (`src/sidebar/section-classes.ts`).
    - Coverage impact: none; every test runs with its assertions unchanged.

22. **One wait bound spent on a sequence of waits.**
    - Evidence (2026-11-24): `TestSubagents/BashDetachedStartAndComplete` took one `w.WaitCtx()` and spent it on six waits in a row; under the gate's load its settle wait ran the 5s bound out (5.001s granted of 6.731s wall, 2.004s waiting for a CPU), though it passes alone and its gate passes took 0.84-2.62s for the whole step. `TestSubagents/DetachedLostWentSilent` and `TestTurns/InterruptAfterTextDelta` chained their waits the same way.
    - Fix: a wait helper bounds its own wait (`w.WaitCtx()`, or `grantedclock.WithBound` for a named window) and takes no context from its caller, so a step cannot stretch one bound over several waits (`tests/e2e/detachedbash_e2e_test.go`'s `dbAwait*`). `harness.DefaultTimeout`'s doc already says it bounds ONE wait; a longer chain gets its own named, measured bound, as `harness.HandoverChainTimeout` does.
    - Coverage impact: none; every wait asserts the same event.

23. **A migration fixture rebuilt for every case, one raw connection per statement.**
    - Evidence (2026-11-25, `-profile` of `src/daemon/internal/wsm`, High Power): the package's units cost 77.3 CPU-s, 30 of them in `fixtureAt`, which rebuilt the layout-3 file and replayed every step's DDL and version stamp on a fresh raw connection per statement, for every case and table row; each new connection re-read the whole schema.
    - Fix: `fixtureFor`/`builtFixture` (`src/daemon/internal/wsm/migrate_test.go`) build each chain of steps ONCE per test binary, on one connection, from a copy of its longest chain already built, keyed by every step's target and DDL (so a test that swaps the migration list never reads another list's file); every case gets its own copy of the file. Measured after: 48.4 CPU-s.
    - What remains is not setup: the migrations the tests are about (17.5 CPU-s), schema creation on fresh files (14), and, under both, `modernc.org/memory` unmapping a shared page the moment its last slot frees, so SQLite's allocations pay an `mmap` and a `munmap` each time they cross one (63% of the remaining CPU; fixed in pitfall 25).
    - Coverage impact: none; every case opens the same file it did, through the same migrations, with every assertion unchanged.

24. **A test binary relinked when nothing it links changed.**
    - Evidence (2026-11-25, the go command's `-debug-actiongraph` over all 208 daemon test binaries at the build unit's width): warm, compiling took 1.3s and linking 55s, so a warm `daemon:build` is almost all linking; cold, 86s compiling and 53s linking. In the latest gate, 40 of the 44 daemon units that ran did so only because they declare the whole `src/daemon/` tree (or `src/daemon/internal/`) for their source scans (`daemonUnitInputs` in `tools/test/runner/roster/roster.go`); only 3 binaries linked the package whose test file changed.
    - Fix: a source scan lives in `src/daemon/reposcans`, never in a package whose binary the scan's tree input would then rerun and relink on every daemon change.
    - Coverage impact: none; a scan moved keeps every check.

25. **SQLite's allocator mapping and unmapping a page on every turnover.**
    - Evidence (2026-11-25, `-profile`): modernc.org/memory v1.11.0, the allocator under modernc.org/sqlite, unmapped a shared page the moment its last slot freed and gave every allocation above 16 KiB its own mmap and munmap, so SQLite's per-statement buffers and schema parsing (`sqlite3InitCallback`, `yy_reduce`) paid a system call pair each time. Profile samples under `(*Allocator).mmap`/`unmap`: `src/daemon/internal/wsm` 33.5 of 78.3 CPU-s (43%; 64% on a quieter host), `src/daemon/internal/merge` 3.1 of 14.8 (21%), the integration suite's daemon under three concurrent-workspace tests 0.33 of 1.06 (31%), the live daemon in use 0.26 of 8.2 over 25s (3%), the live store 6%.
    - Fix: modernc.org/memory v1.12.1 in every Go module, which keeps emptied regions for reuse (up to 4 MiB plus the live high-water mark) and rounds large requests to power-of-two classes. Every modernc.org/sqlite release since v1.58.0 pairs with it, but those need Go 1.25+, which the workspace's `go 1.24.0` keeps out; v1.13.0 changes the size classes later libc builds rely on. No SQLite connection setting was needed: the state database already holds one long-lived connection.
    - Measured after, same host, before and after runs interleaved: mmap/munmap samples fell to 0.14% of `wsm` and under 2% of `merge`, 1.2% of the integration daemon (0.81 CPU-s). The runner's per-unit CPU, the number to trust: `wsm` 82.0 CPU-s mean (3 runs, 80.1-83.2) to 76.8 (4 runs, 74.9-81.5), `merge` 16.5 (15.5-17.5) to 13.1 (12.1-14.5).
    - Pitfall inside the measurement: `wsm` gained back much of what its profile said mmap cost, as Go scheduler wakeups (`runtime.pthread_cond_signal` under `closechan`, +9.3 CPU-s) and slower parser samples. Judge a change by the runner's unit CPU across interleaved runs, never by one profile's share, and never by a single before and after pair: the same unchanged build took 51.1 and 82.6 CPU-s an hour apart on one host.
    - Schema parsing (`sqlite3RunParser`) was then about a third of `wsm`'s CPU, from creating fresh databases (fixed in pitfall 27) and running the migrations.
    - Coverage impact: none; no test or assertion changed.

26. **The inherited PATH as part of every reuse key.**
    - Evidence (2026-12-18 to 2026-12-22, about 192 gates): 807 of 3,511 missed `daemon` units differed from their record in `PATH` alone; the daemon's and the tests service's `PATH` differ, and any reorder or unrelated entry changes the string.
    - Fix: the runner sets its own fixed `PATH` and keys each tool it holds by resolved path and version (`AGENTS.md`, "A run reuses an earlier pass of each unit's exact inputs"). A new tool a suite runs is added to `hostTools` (`tools/test/runner/internal/reuse/toolchain.go`).
    - Coverage impact: none; every input a test observes is still keyed.

27. **A fresh database created by replaying its schema's whole history.**
    - Evidence (2026-12-23, 20 creations each, unsynced writes, CPU per creation): replaying the state database's 216 layout steps cost 298 ms, because SQLite re-parses the whole schema at each of their 279 `ALTER TABLE` statements; it was 64% of the samples in two profiled daemon boots, and every fresh boot, file-backed unit test and test process's in-memory template paid it.
    - Fix: the file is created from its final statements, generated from the replay and committed (`src/daemon/internal/wsm/freshschema.sql`; `src/daemon/AGENTS.md`, "Adding a layout step"). Measured after: 8.4 ms for the statements, 8.7 ms for the whole `Open`, against 1.5 ms to open an existing file.
    - Not taken: copying a ready-made 1.1 MB file image costs 1.9 ms with its `Open`, about 7 ms less, but two branches cannot merge a binary image, and it would freeze the instant each file stamps at its creation.
    - Pitfall inside the fix: a schema dump is not the whole file. Three steps seed rows, and one row holds the instant it was written; compare the rows, the numbering and the header as well as `sqlite_master`.
    - Coverage impact: none; the replay still runs in the tests, which fail when the committed statements would create any other file.

28. **Each Go module compiling its own copy of the packages it shares.**
    - Evidence (2026-12-23): a module's own packages carry no version and a replaced dependency's do, so the same source had another build id under each module that imported it; about 42 packages were compiled more than once per merge gate, and the shared Go build cache grew by about 1 GB a minute.
    - Fix: every module is a module of one workspace, `go.work`, held to building what each module alone would (`AGENTS.md`, "The Go modules build as one workspace, which decides nothing a module compiles").
    - Coverage impact: none; every module still builds and tests the same source at the same versions.

29. **Compiling debug information no link keeps.**
    - Evidence (2026-12-23, compiling and linking every daemon test binary into an empty build cache, one run each): 311 CPU-s and 1,957 MB with DWARF, 276 CPU-s and 1,446 MB without; every link of a run and of a deploy already dropped it (pitfall 20).
    - Fix: every build of a run, a deploy and the handover check compiles with `-gcflags=all=-dwarf=false` (`gobuild.NoDWARF`). They MUST agree, or each compiles its own copy of every package.
    - Coverage impact: none; stack traces and file:line come from the line table, which stays.

30. **Every migration case carrying its own file through the whole chain.**
    - Evidence (2026-12-24, one targeted probe): the chain from layout 3 costs 430 ms of CPU, 139 of them in one step's 38 dropped columns, and SQLite parses the whole schema again at each `ALTER TABLE`. The cases of `src/daemon/internal/wsm` ran it, or most of it, about 150 times: 42 of the package's CPU-seconds in a merge gate, over 183 tests, against 25 for the other 1,915 in memory.
    - Measured after (merge gates, 2026-12-25): the package's tests went from 108 to 34 CPU-seconds a run, together with pitfall 27's fix.
    - Fix: each distinct old file is carried once per test binary, and cases with rows of their own write them at their own layouts onto one shared chain (`internal/wsm/carryforward_test.go`; `src/daemon/AGENTS.md`, "Testing a layout step"). Every case reads its own copy.
    - Not taken: making the production chain cheaper. A user pays about 1 ms a step once; dropping step 222's columns through a rebuilt table would cascade into its children, and editing `sqlite_master` in place is unsafe.
    - Coverage impact: none; every step still runs on the rows its case wrote at the layout before it, and the assertions still read this build's layout. `TestAFileCarriedForwardHoldsWhatAFreshOneDoes` still compares the oldest file, carried through every step, with a fresh one.

31. **A test's in-memory database left open.**
    - Evidence (2026-12-24, read from the source): each of about 1,000 `internal/merge` harnesses opened a state database at its start, needed or not, and none closed it, so the test binary held every one, about a megabyte each, until it ended.
    - Fix: `wsmtest.MemoryOnDemand` opens it at the first call that needs it and closes it with the test; every test and test-helper package outside `internal/wsm` opens a writing state database through `wsmtest`, held by a rule test.
    - Coverage impact: none.

32. **A process's CPU taken off its parent before the parent held it.**
    - Evidence (2026-12-24, a day's gates): `internal/merge` read 617 CPU-seconds of `test_binary`, minus 152 of `testrun`, minus 42 of `other` and 255 of `unsampled`, and looked as if it started many short children. It starts none. A large test binary leaves the process scan while it tears its memory down, and the sampler took its use off its wrapper there; when the unit ended before the next read, the use was lost and came back as `unsampled`.
    - Fix: what a gone process was counted for is a debt of its nearest ancestor still alive, paid out of the growth of that ancestor's children's CPU whenever it comes, so no program reads below zero (`tools/test/runner/internal/cores/testcpu.go`). Read a negative program in a sample from before this fix as the same amount of `unsampled` too many.
    - Coverage impact: none.

33. **A process and a module graph per vitest file.**
    - Evidence: vitest isolates by default, and with `--maxWorkers=1` it starts a node process for every file of a batch, so each of the shim's 205 unit files evaluated the shim's modules again.
    - Fix: `isolate: false` in the package's config, and `--isolate` on its coverage runs alone. A setup file hands each file the worker as it started (`src/shim/claude/test/worker-hygiene.ts`). Before, by the gates' records of 2026-12-20 to 2026-12-23: 74 CPU-s a run by the units' means, 105 by their highest. After: 44 CPU-s in one named run of every file; the gates' figure is still to come.
    - Pitfalls inside the fix: a module mock without `vi.resetModules()` before and after it either does nothing or outlives its file, so hand the code its dependency instead. A logger shared by the worker outlives its 300 s debug window, so the setup gives it a clock that stands still.
    - Coverage impact: none; every file runs with its assertions unchanged.

34. **Source scans grouped by where they were written, each reading and parsing the tree again.**
    - Evidence (2026-12-23): one package of 42 unrelated tests declared the whole repository, so each of the last 100 landings on master reran all of them, 15.7 CPU-s; `daemonrules` cost about 19.9 CPU-s a gate that ran it, since about 45 rules each walked and parsed the whole daemon, and every chunk began again.
    - Fix: scans are packages by what they read, each its own unit with its own inputs (`src/daemon/reposcans/doc.go` says where a new one goes), and a process reads, lists and parses each file of the checkout once (`reposcans/internal/repofiles`, `reposcans/internal/sourcescan`). A pattern run over every line looks for its literal text first: the wait-doubling rule went from 1.36s to 0.12s.
    - Measured after (one run, 2026-12-23, load average 23 to 34, seven `daemonrules` chunks): the scans once in the one package 5.3 CPU-s together, `daemonrules` 11.7, and the suite's longest unit 3.8s of wall against 10.9s. Of the same 100 landings, `.` reruns at 100, `selection` at 67, `goscans` at 58, `wiredecoders` at 35 at most, `agreements` at 18.
    - Not done: cutting `daemonrules` by the area each rule reads. A rule over one package costs milliseconds, the rules over the whole daemon rerun on any daemon change however they are grouped, and each package more is one more binary to link.
    - Coverage impact: none; every scan keeps its name and assertions, and a scan that reads nothing now fails.

35. **A shared harness loaded again by every test file of one process.**
    - Evidence (2026-12-23, full ERT runs): every ERT file `load`ed `test-helpers.el`, and with it all of `src/emacs/lisp/`, 0.70s at the median; 83s of the 162s the files cost was loading. Each process also compiled a native trampoline for every built-in its tests stub (0.24-0.34s each) and deleted them as it exited.
    - Fix: every file `require`s the helpers, held by a rule test (`src/emacs/lisp/test-rules-suites.el`), and the driver keeps native code in `$ZETTEL_HOME/test-eln-cache`. The files cost 79s in the first run after, which itself compiled 94 trampolines.
    - Coverage impact: none; every test runs, and the 115 files passed with no test depending on the reload.

36. **A test that sleeps through another program's startup.**
    - Evidence (2026-12-23): the two terminal tests that interrupt a real shell read its pty for fixed windows of 1.5s, 1s and 2s, 4.7s each, with the user's own startup files loaded.
    - Fix: read until the prompt, the running command's own word and the finish escape appear (`src/emacs/lisp/test-terminal.el`): 0.07s and 0.14s.
    - Coverage impact: none; the same command is interrupted and the same escape asserted.

37. **Every process of one run loading the same program from source.**
    - Evidence (2026-12-23): after pitfall 35 each of a run's 11 to 21 ERT processes still loaded every module once, 0.7 to 1.2s of CPU each, about 20s a run.
    - Fix: the run loads them once and dumps that Emacs (`tools/test/runner/ert/image.el`), and each chunk starts from the image in 0.01s. Making it costs 2.3s, so a run of fewer than three chunks loads as before (`UsePrepared` in `tools/test/runner/internal/suites/suites.go`).
    - What the image may carry of the process that made it is `src/emacs/lisp/test-helpers.el`'s, "The preloaded image": every value naming the maker's own directory is put back per process, and one it cannot put back fails the dump.
    - Coverage impact: none; the image is never kept for another run, and its unit reads only what its chunks' keys cover.

38. **Shell stubs started through `/usr/bin/env bash`, and a fixture rebuilt per case.**
    - Evidence (2026-12-24, loaded host, pairs run in turn): thirty starts of an empty stub cost 0.21 CPU-s through `/usr/bin/env bash` (a Homebrew bash 5) and 0.07 through `/bin/bash`; one build-frontend fixture (some sixty commands, a commit and seven source ids) cost 0.58 CPU-s, and a clone of it 0.04, about sixty times a run.
    - Fix: a stub that a harness starts often is `#!/bin/bash`, written for bash 3.2; a fixture is built once per run and each case takes a clone (`cp -cR` on macOS), as `copy_pristine` in `tools/build/test-build-frontend.sh` does; anything in it that names its own path is written again.
    - Also: `shasum` is a perl script at about 18 CPU-ms a call, and macOS's own `/sbin/sha256sum` about 5; a function that leaves its answer in a variable starts no process, where `$(...)` starts one per value.
    - Pitfalls inside the fix: bash drops `set -e` inside `$(...)`, so the shared fixture is built at the harness's top level, never by the first case to ask. And a `$((...))` moved out of `$(...)` must match its input first: a number bash cannot read there leaves the enclosing loop and carries on with status 0, which once would have passed the deployment gate (`load_proc_start` in `tools/diagnose/readiness-report.sh`).
    - Coverage impact: none; every case keeps its fixture's contents and its assertions.

39. **A shell script's CPU read from its processes' own accounting on macOS.**
    - Evidence (2026-12-24, macOS, two programs written apart): a process that calls `exec` loses the CPU of the children it has already reaped; a child that used 0.121s counted as 0.002, and 0.30s as 0.002. bash 5 does such an `exec` by itself for the last command of a `$(...)`: one lookup ending in `dirname` took 39 ms of wall and showed 3 CPU-ms under bash 5, 27 under `/bin/bash`.
    - Consequence: a shell suite's CPU figure is a lower bound, and a change can save time that no CPU figure shows. `tools/build/build-frontend.sh` went from 196 to 157 ms of wall a call with the same CPU figure.
    - Fix: give wall time beside CPU in every before and after of a shell suite or script, and say which of the two the claim rests on. Compare wall by timing the two versions in turn, some 40 pairs, since the host's load moves it.
    - Coverage impact: none; it is about measuring.

40. **A harness that pays at every change for everything it follows.**
    - Evidence (2026-12-23, `-profile` of 25 canonical and 7 boot-heavy daemon integration cases, High Power, governor off): the test binary itself used about a third of its units' CPU, 7.8 of 23.7 CPU-s and 6.1 of 20.8, and 88% of that was the harness: each kernel report closed and reopened every followed path, every wait and every fault latch re-listed the logs directory and re-read each log, every open bound listed the host's processes on its own ticker, and every repository and daemon hard-linked the 79 prompt files (17.4 ms, against 0.04 ms for one symlink).
    - Fix, one owner per kind of cost:
      - a followed path keeps its registration, and a plain write opens nothing (`kernelevent.Follower`);
      - a wait holds one follow until it ends (`harness.awaitChange`), and one process's warnings are read once for every test that shares it (`harness.recordLatch`), from its warnings files alone;
      - a log's decoded records belong to the file, so a read with nothing appended costs one `stat` (`src/daemon/integration/harness/logreader.go`);
      - every open bound of a test process shares one ticker and one reading of its process tree, whose members report their own forks and exits (`src/daemon/integration/grantedclock/beat.go`, `tree.go`);
      - the prompts are one symlink to one read-only copy (`harness.LinkPrompts`).
    - Measured after (merge gates, 2026-12-26): the daemon integration units went from 46 to 61 CPU-seconds a run to 36 to 39.
    - General form: what a wait costs must grow with what CHANGED, never with what is followed, how many tests share the process, or how long the wait is.
    - Coverage impact: none; every wait still sees every change, a write through the shared prompts still fails, and no assertion changed.

41. **A key holding symbols its unit never loads.**
    - Evidence (2026-12-26): the webapp's lint test, which uses no message, cost 44 CPU-s in each of 3 gates in 4 hours, two of its last four reruns for a change to messages alone. Its key held 4,065 of them: the runner counted a generated name in any input, and the service is called `Zettel`, which comments name; and the setup file every test loads imported the feed's messages.
    - Fix: a name counts only in a unit that reads the generated file declaring it (`addBindings` in `tools/test/runner/internal/reuse/bindings.go`), and `src/webapp/test/setup.ts` no longer imports the feed's messages. The median webapp unit file's key went from 4,075 symbols to 117.
    - General form: what a setup file imports is an input of every test file of its package, so it imports nothing it does not use on every test.
    - Coverage impact: none; code cannot use a symbol whose generated file it never loads. An import by a computed path, which no graph sees, is refused as the run is planned (`roster.ComputedImports`).

42. **A tool that lists directories to run the one file it was named.**
    - Evidence (2026-12-26): vitest walks its whole package to find even one named file, so each webapp file's key held the listing of every directory, and 14 of the 43 landings that touched the webapp in three days reran all of it for a file added or removed.
    - Fix: the runner hands vitest its files (`tools/test/runner/vitest/named-files.mjs`), and what else listed a directory to find an import (Vite's default config loader, esbuild) asks for its path instead. A key lists the package's top directory alone.
    - Coverage impact: none; the same files run, a file whose test walks a directory still declares it, and one that a confined run refuses a listing fails.

43. **A gate that throws away the cache it was built to fill.**
    - Evidence (2026-12-26): `compiled-modules` compiled all 97 elisp modules into a cache of its own and deleted it, 18 to 21 CPU-s at the start of each gate that touched `src/emacs/lisp/`, where most landings change two modules or fewer.
    - Fix: the suite names a directory of Zettel's home that outlives the run (`Suite.Keeps` in `tools/test/runner/roster/roster.go`, `ZETTEL_UNIT_KEPT` to the script). With one module edited: 1.9 s of wall and 1.8 CPU-s.
    - Pitfall inside the fix: a cache made for use keeps what a gate must refuse. The editor's keeps a module that compiled with a warning, so the gate's second run would have passed it. Keep an entry only once its verdict was clean, put every file that decides the verdict in the key, and let a run copy what it uses, so another's pruning cannot fail it.
    - Coverage impact: none; every module is still loaded, and a warning is said at every run until it is fixed.

44. **A config that named its own directory, and so put the package in every key.**
    - Evidence (2026-12-26): each vitest config imports its package's `protobuf-runtime-aliases.ts`, which said `new URL(".", import.meta.url)` only to join a path onto it. The runner takes a directory a file names so for one it walks, so from 2026-12-14 every file of `webapp`, `webapp-webkit` and `shim` was keyed on its whole package, documents included: 1,369, 1,358 and 1,813 files at the median. Pitfalls 41 and 42 and three rows of the scoreboard cut the keys meanwhile, and the whole package hid that they saved less than was computed.
    - Fix: the helper takes the calling module's own URL, a directory in anything every test file reads is refused at planning (`refuseTrees` in `tools/test/runner/internal/reuse/tsimports.go`), and a test reads the keys of one small file per suite off the real tree (`tools/test/runner/internal/reuse/rosterinputs_test.go`). The medians are 66, 47 and 120, and an average landing reruns 11.7% of the 788 files, from 23.0% (`docs/optimization/scoreboard/reuse.md`).
    - General form: check a cut in the keys on the real tree, by what a named small file's key holds, never by what the declarations or a made-up package say.
    - Coverage impact: none; a file that reads what its key lacks is refused the read.

## Before optimizing

Read what root `AGENTS.md`, "Performance lessons", says to read first.

## Changes that LOOK faster and are refused

- Skipping a test, or moving it behind a flag nobody sets: coverage loss.
- Weakening an assertion (checking less of the result, matching a prefix): coverage loss.
- In a UNIT test, sharing state that more than one case reads or changes: hides order-dependent failures. Integration cases share the canonical process and assert only on their own slice, per AGENTS.md "Integration tests share one canonical process, each case on its own slice".
- Raising a timeout instead of fixing the wait: hides the race and makes every failure slower.
- Replacing one of our own systems with a mock outside the owner-approved list above: loses integration coverage.
- One state database for many cases: opening one in memory costs 2.4 ms and closing it nothing measurable (2026-12-24), so sharing would give up every case's isolation for almost nothing.
- One world for the e2e performance tests: no gate runs them (they build only under the `perf` tag), and a world of its own keeps one measurement's load out of the next.

## Measuring a test change

- Whether a test is REDUNDANT (may be deleted): `zettel test redundancy`
  proposes it, and a reader of the test and of what catches its faults instead
  decides; see AGENTS.md, "Which tests are redundant".

- Wall and CPU: `/usr/bin/time -p <command>` (user+sys is CPU), before and after, same host load. For a shell script on macOS the CPU is a lower bound (pitfall 39).
- Where a suite's CPU goes in the merge gates, with no run of your own: each unit's CPU by program (the test binary, the daemon, fakeshim, covdata...) and the daemon harness's phases (each daemon's boot until it serves, shared or fresh, and the test binary's setup and teardown) are pushed with every gate, `zettel_test_unit_program_cpu_seconds` and `zettel_test_unit_phase_cpu_seconds` (`/zettel-metrics` CATALOG.md). A daemon's serving is its program's CPU less its boots.
  - Read these figures ONE GATE RUN AT A TIME: `sum by (unit)(last_over_time(zettel_test_unit_cpu_seconds{trigger="merge_queue",unit=~"..."}[2m]))` over `--range` with a 2m step, then add up the units of one instant. A plain `sum` also adds the last samples of the runs before it, and showed 53 to 88 CPU-seconds for runs that cost 46 to 61 (2026-12-26).
  - Compare runs split into the same number of units. Each unit pays its package's setup again: `internal/wsm` costs 34 CPU-seconds in two units and 43 in four.
- Which timers and timeouts a Go suite's passing tests sit through, by the function that armed each, in the test binary and every process it starts: `zettel_test_unit_timer_seconds` and `zettel_test_unit_timer_fires`, pushed with every gate. The ranking recipe is in `/zettel-metrics` CATALOG.md ("The timer census").
- Bytes written: sample each process's `proc_pid_rusage` `ri_diskio_byteswritten` (per process; short-lived processes and root processes are invisible to it), and the SSD's cumulative counter (`ioreg -c IOBlockStorageDriver -r -l`, "Bytes (Write)") with a quiet baseline before and after. Other sessions' runs contaminate the system counter: say so.
- Flakes: repeat with `zettel test run ... -runs N` (for a flaky test,
  repeat just that test) and report pass counts; add load only with
  `zettel test run ... -cpu-load N -as-user`, and only when the user
  asks for it, never a hand-written busy loop. A flaky test is root-caused
  and fixed, never retried.
- Report numbers (bytes, seconds, counts), never "less" or "faster".

## Living document

This file is updated whenever a session finds an important test-performance
improvement or pitfall. Add or update an entry under "Pitfalls and their
fixes" with:

- the pitfall,
- the evidence, with numbers and the date,
- the fix,
- the commit or investigation file,
- its coverage impact (none, or the change is refused).

A lesson specific to one system also goes into that system's AGENTS.md
`## Performance lessons (living document)` section.
