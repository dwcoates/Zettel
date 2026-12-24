# Area 8: the Elisp, TypeScript and shell suites

Led by `script-suites`. The program's rules are in `LEAD-BRIEF.md` and `PLAN.md`.
This file holds what area 8 measured, how it is split into teams, and what each
team is to weigh. Paths are relative to the repository's root.

## The baseline

Merge gates in the three days up to 2026-12-23: 18 main gates, 20 rule gates and
8 reruns. Source: `zettel_test_unit_cpu_seconds` and `zettel_test_cpu_seconds`.
CPU-seconds in total. "In tests" is what the runner attributes to a running test.
The rest is process start, module loading, builds and teardown.

| Suite | CPU-s | In tests | Outside tests |
| --- | --- | --- | --- |
| ert | 2,567 | 1,129 | 1,438 |
| webapp | 1,843 | 1,218 | 625 |
| shim | 1,795 | 1,637 | 158 |
| webapp-webkit | 719 | 348 | 371 |
| webapp-rules | 695 | 565 | 130 |
| ert-rules | 274 | 113 | 161 |
| byte-compile | 184 | no tests | 184 |
| launcher | 351 | not split | |
| the shell harnesses and shell lint suites | about 2,300 | not split | |

- vitest loads a file's modules inside the first test that needs them, so part of
  a vitest suite's "in tests" is module loading too.
- Few gates are in the window. Compare a change over at least ten later gates, or
  by one run of the same units before and after.

## The area's goal

- Cut the CPU these suites use per main gate by at least 70%, with every injected
  fault still caught. Each team sets its own goal, and raises it as it learns.
- No test waits for time to pass.

## Files this area edits

- The tests under `lisp`, `webapp` and `agent-shim/claude/shim`, and the shell
  harnesses.
- `testrun/ert`, `testrun/vitest`, and the files of `testrun/internal/suites` that
  plan ERT and vitest units. `PLAN.md` gives them to nobody.
- For `testrun/roster`, batching values and `testrun/internal/reuse`, prompt
  `test-reuse`. For `testrun/internal/typecheck`, prompt `test-builds`. For
  production code, prompt `production-performance` before a change that is more
  than a seam for a test.

## The teams, ranked by cost

### 1. `ert-suite`: ert, ert-rules, byte-compile (3,025 CPU-s)

- 56% of `ert` is outside any test. A gate runs up to about 20 batch Emacs
  processes. Each loads `lisp/test-helpers.el`, which loads the whole module from
  `.el` source. Many units cost 7 to 10 CPU-s, whatever tests they hold. That
  loading is the cause is likely, not yet proven: profile one unit first
  (`zettel test run -profile`).
- To weigh: one build unit that loads the module once, as compiled files or as a
  dumped Emacs image, which every chunk starts from; loading only the modules a
  file tests; fewer processes. Tests that replace functions behave differently
  against compiled or inlined code, so prove nothing is hidden.
- `bin/byte-compile.sh` starts one Emacs per source file, about 15 CPU-s a run.
- `ert-rules` spends about 3 CPU-s of six scans re-reading the same sources, and
  more on building a fake daemon that its rule tests may not need.
- Five files hold 2,963 of the tests: `test-wire-verbs.el` (830), `test-core.el`,
  `test-input.el`, `test-verbs.el`, `test-host.el`.
- Real waits remain in `test-daemon.el`, `test-test-helpers.el` and
  `test-integration-helpers.el`.

### 2. `shell-harnesses`: every shell harness, shellcheck, logging-density, launcher (about 2,650 CPU-s)

- Mean CPU-s per run: launcher 50, requirements 36, build-frontend 35, readiness
  27, realtest 18, install 14, logs 14, logging-density 9 for its harness and 8
  for its report, deploy-stamp 9, personal-values 8.
- Four were never reused because they walked the whole module, so they ran in every
  gate that selected them: `requirements`, `background`, `home-lib` and
  `personal-values`. The `proto` suite was a fifth, for its isolation check.
  `reuse-harnesses` ended that for all five. The two logging-density suites ran as
  often, since they read every system's sources.
- To weigh: split the walk from the cases, so the cases are reused; move logic out
  of bash into Go where a unit test costs microseconds, starting with
  `bin/requirements.sh` (3,044 lines) and `bin/build-frontend.sh`; build one
  fixture and copy it, rather than one per case.
- Nothing measures redundancy for shell. Where logic moves to Go, use the Go tool.
  Where it stays in bash, show by injected faults which cases catch what.

Ranked, as of 2026-12-24. Wall and CPU are of one gate unit unless said otherwise.

1. **The two longest units of a full gate**, `build-frontend-harness` (134 to 302 s
   of wall, 77 to 86 CPU-s in five gates of 2026-12-23) and `requirements-harness`
   (82 to 174 s of wall, 48 to 55 CPU-s).
   - The runner put all of build-frontend's groups in one unit in each of those five
     gates. Its planner (`testrun/internal/sched/plan.go`, `PlanRun`) takes the plan
     with the least work among those within 2% of the shortest predicted run, so it
     splits a suite only when that suite sets the prediction.
   - The prediction was also too long, which hid every other suite: tests that run
     side by side in one Go process were counted one after another.
     `daemon:integration[integration]#03` was predicted at 338 s and 266 s and took
     69 s and 56 s. `gate-longest-work-first` fixes that. With its fix alone,
     simulated, build-frontend still got one unit and requirements at most two.
   - Fix: `requirements-harness` in 16 groups, build-frontend's largest
     group in two, and a floor of four units each (`roster.Suite.MinUnits`). A
     harness refuses to run while a case is in no group, in two, or defined twice.
2. **`bin/requirements.sh` starts a process for almost every question.** Fixed on a later branch:
   a check of one program 111 to about 45 CPU-ms; one real skill link's check 3.4 to
   0.6 CPU-s, because every one of 165 linked worktrees was resolved in a subshell of
   its own for each link (two runs of each in turn, on a loaded machine).
3. **The launcher's Swift suite** (50 to 56 CPU-s): `swift-build-reuse` has it.
4. **No tool shows redundancy for shell.** `shell-fault-injection` is building one.
   No case goes, and no harness is rewritten, before it can check the result.
5. **`readiness-harness`** (43 to 64 s of wall, 30 to 33 CPU-s), then
   `bin/build-frontend.sh` itself, which waits for seven unlanded branches.
6. **`realtest-harness` and `logs-harness`** (57 and 28 s of wall in one gate).

### 3. `webapp-suite`: webapp unit and integration (1,843 CPU-s)

- 687 files and 13,272 cases. The two integration units cost 30 and 25 CPU-s a
  run, more than any unit batch.
- To weigh: what module loading, jsdom and stylesheet processing cost per process
  and per file; files that need no DOM; integration cases a unit test can prove.
- Dozens of files flush with `setTimeout(resolve, 0)`. Settle one way to await the
  work itself, following `test-waits`.
- `zettel test redundancy vitest` exists. `test-pruning` is validating it.

### 4. `shim-suite`: shim unit and integration (1,795 CPU-s)

- The integration units are 718 CPU-s of it, about 48 a run for the largest.
- The coverage check relies on per-file isolation, so coverage runs pass
  `--isolate`, as the webapp's do.
- To weigh: a bundle spawned per case; restarts that are not the subject;
  generated goldens replayed by several files.

The team's baseline, from the gates' own records of the four days up to
2026-12-23 (`zettel_test_unit_cpu_seconds`, suite `shim`, CPU-seconds a run):

| Units | Runs | Sum of the units' means | Sum of their highest |
| --- | --- | --- | --- |
| The eight unit batches (205 files) | 13 to 20 each | 74 | 105 |
| The integration files, run as one unit in all but two gates | 18 | 52 | 64 |
| knip, typecheck and the integration build | 18 to 20 each | 13 | 21 |

- A batch runs only the files whose inputs changed, so the means hold some
  partial runs, and a full run costs more than their sum.

The ranked list, largest saving first:

1. **Integration: a node process per shim.** A run starts about 160 shims, and
   most cases never look at the process. Only about 8 kill it with SIGKILL, and a
   few more read its descriptors, signals or exit. The plan is to run the shim
   inside the test process: the same `src/main.ts`, its own copy of every module
   that holds state, the real sockets, files and lock holder. The generated
   protobuf modules, which hold no state, are shared. Cases about the process
   itself keep a real one, and one whole conversation runs through the real
   bundle.
2. **Units: a process and a module graph per file.** vitest gave each of the 205
   files its own. They now share one per worker (`isolate: false`). The leaks this
   exposed are closed at their source: `test/worker-hygiene.ts` hands every file
   the environment, the clock, the globals and the log sink as the worker started
   them, and `test/fake/turn-gate.test.ts` no longer mocks `node:fs`. One named
   run of every file on the finished change cost 44 CPU-s (2026-12-23, load 25 to
   47). The figure to compare with the baseline is still to come, from the gate
   that lands the change and the ones after it.
3. **The golden replays.** `convert/goldens`, `fake/goldens` and
   `fake/golden-conformance` replay the same recordings, and `carry-shape` runs a
   TypeScript program per case. Prune with fault evidence, once
   `zettel test redundancy vitest` is validated.
4. **Waits for real time.** Five cases of `test/integration/record.test.ts` wait
   out the store's retry delay, whose last step is 300 ms and repeats.

### 5. `webapp-webkit-rules`: webapp-webkit, webapp-rules, knip (about 1,470 CPU-s)

- One eslint run of the whole webapp costs 31 CPU-s, more than half of
  `webapp-rules`, and repeats whenever any source changes.
- `webapp-webkit` spends half its CPU outside tests. Each file bundles its page
  with vite and starts a page. One bundle and one browser per run may serve all.
- Every rule and webkit unit is keyed on all of `webapp/src/` and `webapp/test/`,
  so one changed file reruns them all.

### 6. `ert-redundancy`: showing that an ERT test is redundant

- Nothing injects faults into elisp. The redundancy study of 2026-10-14 proposed
  an in-process mutator that evaluates a changed function in place of the
  original.
- It records which tests catch which faults, and feeds the minimizer the Go and
  vitest measurements already use (`testrun/internal/redundancy`, which belongs to
  `test-pruning`; agree the interface with it first).
- Then it prunes the 10,508 ERT tests, largest files first. It tells `ert-suite`
  before editing a file that team is changing.

# Team 2: `shell-harnesses`

## What was measured

Merge gates only. "Week" is the old repository's last seven days (49 main gates,
`test_unit_cpu_seconds` under the product's old prefix). "Now" is the first day here (18 main gates,
`zettel_test_unit_cpu_seconds`), a day of unusually many script changes.

- The week: 14,624 CPU-s, 14% of all gate CPU, about 298 per main gate.
- Now: 3,330 CPU-s, 12% of all gate CPU, about 185 per main gate.

| Suite | Week, CPU-s | Runs | Now, CPU-s | Runs | Mean now |
| --- | --- | --- | --- | --- | --- |
| launcher | 2,196 | 40 | 351 | 7 | 50 |
| proto | 2,027 | 68 | 330 | 16 | 21 |
| requirements | 1,876 | 68 | 575 | 16 | 36 |
| build-frontend | 1,695 | 26 units | 526 | 11 units | 75 a run |
| logging-density, both suites | 1,404 | 130 | 278 | 32 | 9 |
| shellcheck | 956 | 55 | 155 | 10 | 16 |
| realtest | 859 | 41 | 124 | 7 | 18 |
| readiness | 712 | 23 | 191 | 7 | 27 |
| deploy-stamp | 578 | 52 | 64 | 7 | 9 |
| background | 387 | 68 | 73 | 16 | 5 |
| logs | 380 | 25 | 98 | 7 | 14 |
| install | 373 | 25 | 99 | 7 | 14 |
| wifi-helper | 156 | | 41 | 7 | 6 |
| personal-values | 138 | 68 | 119 | 16 | 8 |
| the other 38 together | about 890 | | about 306 | | under 4 each |

## Harnesses that hold a test seat while they wait

Mean wall and CPU seconds of a unit, over the merge gates of the five days to
2026-12-23. Every harness was ranked. These are the ones that sat idle for a second
or more and used under two thirds of a core.

| Harness | Wall | CPU | Cores | What it waited for |
| --- | --- | --- | --- | --- |
| bounce | 21.3 | 2.5 | 0.12 | A look once a second for a process to exit, a 2 s grace run out on purpose, and stand-ins that answered a signal only between two `sleep 1` |
| runtime | 8.6 | 1.2 | 0.14 | The same look, two 2 s bounds, and a pause of 1 s between launches |
| store-reset | 6.1 | 1.6 | 0.25 | Two 2 s bounds |
| deploy-hook-probe | 3.1 | 0.1 | 0.02 | The probe's own `sleep 1`, three times |
| doctor | 6.0 | 3.2 | 0.54 | Two probes of 1 s each against a store that never answers |
| second-install | 2.1 | 0.1 | 0.03 | Two 1 s bounds |
| precommit | 4.8 | 2.6 | 0.55 | Nothing: it has no sleep. Its idle time is process starts and files |
| profile-zettel | 3.7 | 2.0 | 0.55 | Looks every 0.05 s to 0.5 s for a process and an Emacs stub. Left as it is |
| merge-queue-hook | 2.8 | 1.5 | 0.55 | The same |

The large harnesses (requirements, build-frontend, readiness, logs, realtest,
install) are idle for 4 to 8 seconds each at 0.7 to 0.84 cores. They start
processes one after another, so that shrinks with their process count.

After (one run of the changed harnesses, 2026-12-23 at 21:59, load 27 to 34, on a
busier machine than most of the gates above): bounce 10.1 s of wall, runtime 3.2,
store-reset 4.2, deploy-hook-probe 0.2, doctor 7.4, second-install 0.2. The sum fell
from 47.2 to 25.4. CPU reads higher than in the table, for the unchanged work too,
so the gates after the landing are the comparison to trust.

How the waits end now:

- `bin/lib-poll.sh` holds the one wait for what no event tells of. It looks every
  tenth of a second, so a real bounce, hard bounce and store reset also end sooner.
  Their bounds have not changed.
- A case about what follows a bound gives the script a bound of 0.
- A stand-in process sleeps in the kernel until its signal, and is ready when the
  harness learns its pid.

## The causes

Proven:

1. **Suites rerun for changes that cannot affect them.** This is the largest
   cost. In the 288 first-parent merges since 2026-12-09, `bin/requirements.sh`
   changed in 9, `bin/build-frontend.sh` in 6, `bin/background.sh` in 2 and
   `proto/gen/swift` in 2.
   - Fixed: `addScriptGraph` (`testrun/internal/reuse/scriptgraph.go`) counted a
     script as an input when its file name was a substring of another's text,
     comments included, so every harness depended on 65 to 92 scripts. It now
     matches whole names outside comments: 22 scripts for `requirements`, 23 for
     `build-frontend`, 18 for `readiness`.
   - Fixed: `requirements`, `background`, `home-lib`, `personal-values` and `proto`
     were never reused, each for one walk of the module beside its cases. The walks
     are scans of their own now.
2. **The density report starts `wc` and `tr` once per source file.** Over the
   whole tree the report took 16.4 CPU-s, and 1.2 with one `cat | wc` for each
   component, with the same output (2026-12-23 at 21:28, two runs of each in turn,
   load 34 to 58).
3. **A run of `requirements.sh` is 40 or so subshells and 10 `jq` processes**,
   about 0.08 CPU-s for one entry, and the harness makes about 300. Sourcing the
   script once and calling it in a subshell saves only about 10% to 15%
   (1.66 to 1.51 CPU-s for 20 checks), so running the cases in one shell is NOT the
   fix. Fewer processes inside the script is, which speeds up installs too.
   These times are unreliable: they were taken between 20:35 and 21:20 on
   2026-12-23, when the machine was overloaded. Whoever takes the piece measures
   them again. The process counts do not depend on the load.

Likely, to be proven by whoever takes the piece:

4. The Swift suites compile `swift-protobuf` in each new worktree. `launcher` cost
   14 CPU-s at least and 96 at most, `proto` 8 and 76. No worktree but the main one
   and two others holds a `.build`.
5. `launcher` is keyed on `conversation.v1` symbols, which it never uses, because a
   word in its Swift sources equals a Go or TypeScript binding's name.
6. `build-frontend`, `readiness` and `deploy-stamp` rebuild a repository fixture and
   recompute every system's source set for each case, with a process per step.
   - `readiness-report.sh` starts a subshell for nearly every value it prints, for
     16 systems. Its harness starts one `python3` for each value it reads.

## The goal

- Under 30 CPU-s of shell suites per main gate, from about 298: a cut of 90%.
- No suite is never reused. True of every shell harness since `reuse-harnesses`.
- Every case that goes, and every harness that is rewritten, is held to the faults
  the old one caught.

## The ranked work

| # | Piece | Decision | Who | Expected |
| --- | --- | --- | --- | --- |
| 1 | The script graph and the launcher's key | Narrow both. Done for the script graph. | `reuse-key-names`, a child of `test-reuse` | Most reruns of 43 harnesses |
| 2 | The walks of the five suites that were never reused | Done: each walk is split from its cases, so the cases are reused | `reuse-harnesses`, a child of `test-reuse` | About 4,000 a week |
| 3 | The density report | One process counts the lines | this team | 1,300 a week |
| 4 | `launcher`, the `proto` plugin, `wifi-helper` | Keep one compiled `swift-protobuf` for the host | `swift-build-reuse` | About 3,000 a week |
| 5 | Faults injected into shell | A measuring tool (below). Every later piece needs it. | `shell-fault-injection` | Safety |
| 6 | `build-frontend`, `readiness`, `deploy-stamp` | Cheaper in place: one fixture copied per case, fewer processes in the shared library. Deploys run the same code. | next | 70% of each run |
| 7 | `requirements`, `install` | Fewer processes in the script. It must run before Go is installed, so it stays bash. | next | Half of each run |
| 8 | `realtest`, `logs` | Move the log reader's cases to its Go tests, which exist. Decide for `realtest` after piece 5. | later | 70% of each run |
| 9 | `shellcheck` | One verdict per script | `test-builds` | About 900 a week |
| 10 | The harnesses that wait: bounce, runtime, store-reset, deploy-hook-probe, doctor, second-install | End each wait on its event, or give the script its bound | this team | 36 s of held seats a full gate |
| 11 | The other 32 | Not worth a rewrite. Piece 1 stops nearly all their runs. | | |

## How redundancy is shown for bash

- The tool changes one thing in a script at a time: turns a condition around, drops a
  command, swaps `&&` and `||`, changes an exit status or a literal.
- It first records which cases run which lines, from bash's own trace, and runs only
  those cases against each fault. The rest cannot catch it.
- Its answers go to the minimizer the Go and vitest measurements already use.
- Two uses: a case goes only when the others catch all it caught, and a rewritten
  harness must catch every fault the old one caught.
- A faulted script can delete or stop real things, so it runs only inside the fence
  `test-pruning` is building (`testrun/internal/redundancy/fence`), and never without it.
