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
- The faults are put in by hand, beside each rewritten or removed case. No tool will
  measure ERT, shell or CSS: section 6 of the teams says why.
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

What the team measured on 2026-12-23, and its ranked work:

| Rank | Cause, proven | Cost | Fix | State |
| --- | --- | --- | --- | --- |
| 1 | 109 test files each `load` the helpers, and so every module again, 0.70 s at the median | 83 s of the 162 s a full run's files cost | `require` them, once per process | with this change |
| 2 | Every process compiles a native trampoline for each built-in its tests stub, 0.24 to 0.34 s each, and deletes them | 94 of them in a run | keep them in `$ZETTEL_HOME/test-eln-cache` | with this change |
| 3 | Two terminal tests sleep through fixed windows | 9.4 s | wait for the shell's own output | with this change |
| 4 | Each of 11 to 21 processes still loads the module once from source, 0.7 to 1.2 s, about a third of it expanding log macros | about 20 s | one Emacs of the run loads it and dumps an image, 2.3 s; each chunk starts from that in 0.01 s | with this change |
| 5 | `test-elisp-build.el` scans every symbol for retired functions after each reload, even when none can be retired | 9.3 s, 2.7 s after | skip the scan where nothing can be retired | with this change |
| 6 | `byte-compile` starts one Emacs per source file, 0.2 CPU-s each and 0.17 of it Emacs starting, for all 96 whenever anything in `lisp/` changes | about 20 CPU-s a run | each source has its own verdict, reused while it, what it requires and the prelude are unchanged. One Emacs for all would hide a missing `require`. Over the 192 commits since 2026-12-09 that touched these files, a commit compiles 4 sources on average, 1 at the median and none in 44 of them. Every source compiled alone inside its own sandbox profile (2026-12-24) | with this change. Each compiles in a sandbox of its own, so none reads a file its key does not name |
| 7 | `ert-rules` parses the same sources in six scans and builds a fake daemon | about 5 s a run | the two costly scans run once each; no build where no file takes its harness | with this change |
| 8 | Integration files, 18 s of tests, with real waits in the link, daemon, host and connect ones | 18 s | the link's four bounce tests step a still clock. The others bring a deadline forward or cut a held call, and one arrangement carries its assertions together: the daemon file's 31 scenarios are 18 | with this change |
| 9 | Writing log records is 41 to 57% of the CPU of the three largest integration files (profile, 2026-12-23): each record checks its log's path again and makes a lock file | about 12 s of a full run's 58 s | `core.el` proves a log file once, and again only when it changes underneath, and makes no lock file. A record costs 44 µs centrally and 60 µs in a workspace's log, from 120 and 155; three integration files take 5.9 s, from 16.9 s in an earlier run under other load. The live editor gains too. | with this change |
| 10 | Every ERT file is keyed on the names in `lisp/`: its command line lists all test files, and its inputs hold the directory's listing. A file added or removed there reruns all 115 | 15 of about 194 commits since 2026-12-09 did that | each chunk is given its own files only, and no file is keyed on the listing: Emacs starts in a directory it may not list (tried in a sandbox, 2026-12-24), and of the test files only those that declare `lisp/` whole list it | with this change |
| 11 | `compiled-modules` compiled all 97 modules one at a time into a cache it then deleted, whenever anything in `lisp/` changed | 18 to 21 CPU-s and 21 to 28 s of wall at the start of each gate that touched `lisp/`, 35 of them in a day | what compiled clean is kept in `$ZETTEL_HOME/test-elisp-cache`, and two compile at once (figures below) | with this change |

Rank 11, measured 2026-12-26 in the suite's own sandbox, one run each, load 15
to 23 (the script before the change was run by hand):

| Run | Compiled | Wall | CPU-s |
| --- | --- | --- | --- |
| before: the script, every run | 97 | 24.0 s | 19.3 |
| after, nothing kept | 97 | 12.9 s | 19.3 |
| after, one module edited | 1 | 1.9 s | 1.8 |

- A module that compiled with a warning is never kept (`bin/compiled-modules.el`),
  so no later run, killed run or run beside it can read it as clean. The
  editor's own cache does keep one, and is unchanged.
- A run copies the kept modules it uses into a cache of its own before it
  compiles, so another run may delete any of them at any moment.
- Faults put in by hand in the real sources were each caught with the rest kept
  and with nothing kept, the same eight files named both times: a warning, a
  macro of a file not required, a macro changed in `deferred-quit.el` that broke
  the five others that use it, and compiled code that does not load. A warning
  left standing is said again at the next run. `bin/test-byte-compile.sh` holds
  each case, with two gates compiling at once, entries half written, deleted
  under a gate and old.
- The width is two, the widest a unit may hold on the core seats
  (`cores.FirstUnitSeats`). Four at once compiled everything in 5.7 s of wall by
  hand, but a landing seldom finds nothing kept: `lisp/elisp-cache.el`,
  `lisp/home.el`, the gate's own file or Emacs must have changed.
- One set of the 97 is 4.6 MB. An entry no run used for two weeks is deleted.

Weighed and left alone, against the gates' own records (three days up to
2026-12-24, 26 runs of `ert`: 3,840 CPU-s, 148 a run, of about 61,000 for
every suite):

- Moving integration scenarios to unit tests for speed. Once a record's cost and
  the waits are gone (ranks 8 and 9), the three largest integration files take
  5.9 s together, so all of them moved would save well under 1% of the gates'
  CPU. A scenario goes only when faults put in by hand show that a unit test
  catches what it catches: no measurement of ERT is coming (section 6).
- Rerunning only the test files a changed module can reach. Each file runs with
  every module loaded, so a change to one source reruns all of them: 45 of the
  last 150 merges changed a source, 2 at the median. Ranks 1 to 9 should leave a
  full run at 20 to 40 CPU-s, so it could save at most about 1,000 CPU-s of
  those 61,000. It would need each file to load only what it tests, and a file
  that reached a module by a path nobody declared would pass untested. To be
  weighed again once the landings are measured.

The leads this list started from:

- 56% of `ert` is outside any test. A gate runs up to about 20 batch Emacs
  processes. Each loads `lisp/test-helpers.el`, which loads the whole module from
  `.el` source. Many units cost 7 to 10 CPU-s, whatever tests they hold. That
  loading is the cause is likely, not yet proven: profile one unit first
  (`zettel test run -profile`).
- To weigh: one build unit that loads the module once, as compiled files or as a
  dumped Emacs image, which every chunk starts from; loading only the modules a
  file tests; fewer processes. Tests that replace functions behave differently
  against compiled or inlined code, so prove nothing is hidden.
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
  often, since they read every system's sources; now only the report does ("Why they
  run" below).
- To weigh: split the walk from the cases, so the cases are reused; move logic out
  of bash into Go where a unit test costs microseconds, starting with
  `bin/requirements.sh` (3,044 lines) and `bin/build-frontend.sh`; build one
  fixture and copy it, rather than one per case.
- Nothing measures redundancy for shell, and nothing will (item 4 below). Where logic
  moves to Go, use the Go tool. Where it stays in bash, put faults in by hand.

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
2. **`bin/requirements.sh` started a process for almost every question.** Fixed (figures below):
   a check of one program 111 to about 45 CPU-ms; one real skill link's check 3.4 to
   0.6 CPU-s, because every one of 165 linked worktrees was resolved in a subshell of
   its own for each link (two runs of each in turn, on a loaded machine).
3. **The launcher's Swift suite** (50 to 56 CPU-s): `swift-build-reuse` has it
   ("The Swift suites" below).
4. **No tool shows redundancy for shell, and none will.** `shim-suite`'s measurement
   for vitest cost more than its removals could save, so `shell-fault-injection` was
   closed. A rewritten case is proven by faults put in by hand.
5. **`readiness-harness`** (43 to 64 s of wall, 30 to 33 CPU-s). Fixed (figures
   below). These are pairs run in turn by hand, on a machine at load 30
   to 90.
   - One report on the harness's fixture: 1.5 to 0.65 CPU-s. It prints values in
     place, asks go once for the daemon module's seven commands, and digests with
     macOS's own `sha256sum`.
   - One report over the real checkout: 5.5 to 3.2 CPU-s, the same bytes.
   - One fixture: 0.20 to 0.04 CPU-s, cloned instead of rebuilt.
   - What is left in a real report: git, 1.0 CPU-s. The daemon's 1,846 literal
     paths cost 0.28 for a status and 0.09 for an index listing, where the whole
     index lists in 0.006. One status and one listing for all systems would save
     about 0.5. A deploy asks the same questions through `bin/build-frontend.sh`.
6. **`build-frontend-harness`'s fixtures**: 0.58 to 0.04 CPU-s each, about sixty a
   run. Fixed (figures below). Two unlanded branches still change
   `bin/build-frontend.sh`: `deploy-config-in-binary` and `app-open-timing`.
7. **Stubs that start through `/usr/bin/env bash`** cost about 7 CPU-ms a start,
   and through `/bin/bash` about 2.3. Changed in the four files that start the most.
8. **`realtest-harness` and `install-harness`** (57 s of wall for `realtest` in one
   gate). `bin/realtest.sh` started a process for each field of its table, about 45 in
   a run of all nine at some 3 CPU-ms each; it now starts none. Both harnesses build
   their stubs or their repository once and clone them per case. Fixed (figures
   below).
9. **`logs-harness`** (28 s of wall in one gate). Six unlanded branches change it or the
   scripts it tests, so it waits for them.

What items 2 and 5 to 8 changed, in CPU-s of a whole suite. "Before" is the median of
each suite's last ten merge gates up to 2026-12-24 at 04:12, a day of heavy load.
"After" is one confined run at 04:35 that day (the 1-minute load was about 20 four
minutes before it), so later gates must confirm it.

| Suite | Before (range) | After | Longest unit after |
| --- | --- | --- | --- |
| `build-frontend-harness` | 82.2 (65.9 to 102.4) | 38.7 | 19 s |
| `requirements-harness` | 55.0 (47.7 to 62.5) | 34.4 | 15 s |
| `readiness-harness` | 31.4 (27.1 to 37.9) | 15.5 | 17 s |
| `realtest-harness` | 20.4 (17.8 to 22.9) | 11.4 | 20 s |
| `install-harness` | 16.9 (14.1 to 19.3) | 10.3 | 20 s |
| `deploy-stamp-lib-harness` | 11.4 (9.2 to 13.8) | 10.4 | 11 s |

The first two also ran at 04:24 that day, split but without these changes: 97.5 and
50.1 CPU-s. `deploy-stamp-lib-harness` gained cases and its difference is within the
range, so nothing is claimed for it.

**These CPU figures are lower bounds on macOS.** A process that runs `exec` loses the
CPU of the children it has already reaped: a child that used 0.121 s counted as 0.002
(2026-12-24). bash 5 does that `exec` by itself for the last command of a `$(...)`, so
one lookup that took 39 ms of wall showed 3 CPU-ms there and 27 under `/bin/bash`.
Compare wall time too before judging a change to a shell script by its CPU.

What is left in the two longest, as of 2026-12-24. "Measured" is one call, timed by
hand at load 28 to 60. "Saves" is an estimate for a whole suite: that cost times the
calls counted in its source, about 150 of `bin/build-frontend.sh` and at least 284 of
`bin/requirements.sh`.

| # | What | Measured | Saves | State |
| --- | --- | --- | --- | --- |
| 1 | `bin/lib-home.sh` answers in variables and digests with macOS's `sha256sum` | the applications folder of a named home, 27 to 4 CPU-ms; one build call, median 196 to 157 ms of wall (40 pairs in turn) | about 3 CPU-s of build-frontend, most of which its CPU figure does not show; under 1 of requirements, whose check costs the same | with this change |
| 2 | Requirements' packages cases: each of 9 rows installs from scratch | a first install 382 CPU-ms, one with nothing to do 109, a check 108, a plain check 27 | about 3 CPU-s | done: the rows share one installed world. Six of the check's questions broken by hand were reported by the seven rows that ask them |
| 3 | `bin/lib-node-store.sh` keys each package several times | `deps` into an empty store 662 CPU-ms, with 13 `shasum`, 34 `basename` and 29 `dirname` | 2 to 3 CPU-s | done: an entry's name is asked in a variable. 360 of them, a sweep's over 120 worktrees: 5.7 to 0.6 CPU-s |
| 4 | `bin/build-frontend.sh` asks git for the revision once per target | 14 CPU-ms on the fixture, 90 to 260 on this checkout | about 1 CPU-s, and 1.5 to 4 of a real deploy | open. Reading it once a run saves a deploy nothing: the daemon starts the script once for each target (`daemon/internal/deploy/builder.go`), so it would have to hand the revision in. Seventeen stamps of this checkout cost 2.6 CPU-s, and 0.2 read once. `deploy-config-in-binary` changes that file, so this waits for it |
| 5 | `bin/requirements.sh` starts `jq` three times a run | 3.4 CPU-ms each | about 1 CPU-s for one start fewer | not worth it: about 4 a day, and only a manifest with no `includes`, which is a fixture's, could skip one |

Measured and not worth doing:

- One run for the twelve services that are staged one at a time: about 1 CPU-s, and
  it loses the proof that each target stages alone.
- Fewer units for build-frontend: fixtures cost 0.5 to 0.8 CPU-s a unit. Four units
  instead of six save 1 to 1.6 and lengthen the longest one.
- Cheaper fixtures per case: 54 CPU-ms for a fresh build tree, 41 for a stubbed one,
  3.3 for a requirements case.
- The floor of a run: starting bash and parsing `bin/requirements.sh` is 5.6 CPU-ms,
  and the check that every case is in a group 11 a unit.
- Running cases in one shell: 10 to 15% (2026-12-23), for cases that share state.

#### Why they run

Read from the reuse lines of the 69 test logs merge gates wrote in the 24 hours to
03:50 on 2026-12-26. "Runs" are the gates a suite was not reused in. A key moved by
"names" is one whose first change was a generated message (`@proto`) that no harness
reads; one moved by "tree" held over a thousand changed files, from a branch cut
before the key was narrowed.

| Suite | Runs | Names | Tree | A tool | Its own files | Landings a week that move it now |
| --- | --- | --- | --- | --- | --- | --- |
| `build-frontend-harness` | 22 | 16 | | 2 | 4 | 22 |
| `requirements-harness` | 5 | | | 1 | 4 | 27 |
| `proto` | 10 | | | | 10 | 69 |
| `launcher` | 18 | 16 | | | 2 | 10 |
| `shellcheck` (as one unit) | 40 | 21 | 10 | 2 | 7 | 44 |
| `readiness-harness` | 22 | 16 | | 2 | 4 | 17 |
| `realtest-harness` | 22 | 16 | | 2 | 4 | 20 |
| `logging-density-harness` | 40 | 18 | | 2 | 20 | 14, from 226 |
| `logging-density` | 40 | 18 | | 2 | 20 | 226 |
| `install-harness` | 22 | 16 | | 2 | 4 | 35 |
| `logs-harness` | 21 | 16 | | 1 | 4 | 16 |
| `personal-values-harness` | 5 | | | | 5 | 28 |
| `deploy-stamp-lib-harness` | 23 | 12 | 4 | 1 | 6 | 26 |
| `background-harness` | 4 | | 1 | | 3 | 13 |
| `home-lib-harness` | 4 | | | 1 | 3 | 17 |

- The last column replays the 254 landings of the week to 2026-12-26 against the
  files each suite's newest pass was keyed on.
- `test-reuse`'s landing of 01:01 that night ended the names and the tree: in the 19
  test logs from then to 04:05, no key of these suites moved for either.
- `logging-density-harness` declared every system's sources for one case, the report
  over the repository. That case is now the `logging-density` suite's
  (`bin/test-report-logging-density.sh repository`), and the harness is keyed on
  `bin/` scripts alone. Its 2.9 CPU-s run about 2 times a day, not 32.

**`shellcheck` has a verdict per script** (2026-12-26). It was one unit over 141
scripts, about 22 CPU-s a run and 64 gate runs in the day before. Each script is now
a unit keyed on itself, `bin/shellcheck.sh`, every file it sources and shellcheck's
version (`SourceCheck`, the kind `byte-compile` is; `testrun/internal/reuse/shellsources.go`).

- All 141 at once: 24.4, 26.3, 26.2 and 28.2 CPU-s in four runs on a busy host, the
  process starts included. The last two took 6.1 and 5.7 s of wall from the first
  unit, against 22.3 s as one unit. The second took 10.1 s: each unit was still
  costed at two cores, and is costed at one now, so six run where three did.
- Replayed over the 58 commits of the week that touched a script or what one
  sources: median 3.4 CPU-s and 14 scripts, nine in ten under 17, 294 in all. One
  whole run each would be about 1,300. An edit to `bin/lib-home.sh` or
  `bin/lib-harness-report.sh` still reruns every script that sources it.
- `bin/test-build-frontend.sh` alone took 5.6 CPU-s: it sourced the node store
  library in eleven places, and shellcheck analyzes a sourced file again at each. It
  sources it in one now, and takes 2.3.
- A source that shellcheck cannot follow is only a note, below the level the gate
  reports, so a file missing from a key and refused by the sandbox would have passed
  with less checked. `bin/shellcheck.sh` fails on that note, in the script or in a
  library it sources, and on a directive that would hide it.
- Proven on a copy of the tree by the old gate and the new: no finding from either
  on the tree as it is, and the same 11 from both with faults put in by hand (in a
  script, in a library whose fault shows in the scripts that source it, in new
  scripts, one of them unparsable).

What is left, not done:

- **The listing of `bin/`.** Every harness is keyed on it, so a script added there
  reruns them all: 10 landings in that week. It costs about 105 CPU-s a day over all
  of them. Without it a harness that lists the directory would be refused the read,
  and a glob hides that refusal.
- **`launcher`**: 58 and 67 CPU-s in two gates, nearly all of it compiling
  `swift-protobuf` and itself in a new worktree ("The Swift suites" below). About 95
  a day at 10 landings a week.
- **`proto`** runs on nearly every contract change, which it must. It took 49 CPU-s
  in the gate that compiled its generator, and 8.5 in one that did not have to.
- `launcher` and `proto` together cost 6 CPU-s a gate in the afternoon of 2026-12-26,
  from 25 (`scoreboard/script-suites.md` says how that is counted).

#### The Swift suites: `swift-build-reuse`

##### What changed

- `protoc-gen-swift` is compiled once for the host, by `bin/swift-store.sh`, and
  every worktree and deploy uses that copy. Its header says how it is keyed,
  published and removed. One confined run each on 2026-12-24: the `proto` suite
  took 49.1 CPU-s where the store had no copy and 9.7 where it had one. The build
  alone took 42.1 CPU-s and 58.7 s of wall. A changed pin, toolchain, SDK or
  `bin/swift-store.sh` costs the host one build.
- That brings two harnesses, each run only when its inputs change:
  `swift-store-harness` (11.4 and 12.9 CPU-s in two runs) and
  `bounded-lib-harness` (1.2 s of wall in one).
- Both suites' keys name what they read, the macOS SDK included. A change to the
  launcher's prose or installer files no longer runs its cases.
- Open: the launcher still compiles the library in a new worktree. Its choices are
  a prebuilt library, `swiftc` without SwiftPM, or a cloned build directory, and
  choosing needs measurements.

##### Why they cost what they do

Proven from the merge gates' own logs of 2026-12-22 to 2026-12-24. One gate's log
(`74bb1c1375f34f48-tests-1.log`) shows both suites fetching and compiling
`swift-protobuf` from nothing: the plugin's release build took 33.8 s, and the
launcher's debug build compiled 95 of the library's files before its own.

| Suite | Runs in 3 days | Mean CPU-s | In a new worktree | Where it was built before |
| --- | --- | --- | --- | --- |
| launcher | 13 | 45 | 53 to 58 | 15 to 24 |
| proto | 28 | 20 | 45 to 50 | 9 to 11 |
| wifi-helper | 13 | 6 | 6 | 6 |

- The launcher's 206 cases take 0.2 s of wall together. The rest of its run is
  compiling, linking and SwiftPM's own work.
- Its inputs change seldom: `launcher/Sources` in 8 of the 310 merges since
  2026-12-09, `launcher/Tests` in 9, `proto/vocab` in 7, `proto/gen/swift` in 2.
  Most of its 13 runs were therefore for something else, likely the bindings it does
  not use, which `reuse-key-names` stops.
- `proto/src` changed in 52 of those 310 merges, so the plugin is the larger gain
  that remains: about 37 CPU-s each time a new worktree regenerates.

##### Not worth doing

- **Sharing the launcher's release build with deploys.** The deploy's launcher step
  took 47.7 s over 45 deploys, 1.1 s each, because it is skipped unless its sources
  changed and its build directory is kept.
- **Keeping the launcher's compiled tests across worktrees.** A run whose inputs did
  not change is already not run at all. Kept tests would serve only a run whose
  sources are unchanged and whose key moved for a file that is not compiled, such
  as `launcher/AGENTS.md` or an unread file of `proto/vocab`. Naming the suite's
  inputs exactly stops those runs altogether.
- **A tool that injects faults into Swift.** It would save nothing: all 206 cases
  together run in 0.2 s, and one fault costs a compile and a link of the launcher
  and its tests. It would need a mutator over SwiftSyntax (conditions turned
  around, statements dropped, literals changed), one rebuild for each fault or one
  build holding every fault behind a switch, and each case's coverage from
  `llvm-cov` to choose which cases to run.

##### Launcher cases that seem to repeat others

By reading alone. None is deleted, since no fault was injected to show that the
other case catches all it does. Together they take a few milliseconds.

| Case | Seems covered by | Why |
| --- | --- | --- |
| `ScanWindowsTests.testAWindowThereForEveryReadShowsItsNotifications` | `testANotificationOnScreenIsFoundWithItsActions` | The same window and the same answer. It differs only in proving the tearing fake itself |
| `DismissActionTests.testCloseDismissesANotification`, `testClearAllDismissesAStackOfferingNoClose`, `testNeitherOfferedDismissesNothing` | The closer's cases for Close, Clear All and neither | Those run the same choice through its one caller and check the action taken |
| `IsIdleOnScreenTests.testTheOnScreenWindowHoldingABareGroupIsIdle` | `ScanWindowsTests.testAWindowOnScreenHoldingNoNotificationIsIdleWithItsLayout` | The same window, one call higher |
| `LayoutOutlineTests.testAnElementWhoseRoleReadFailedCarriesTheError` | `ScanWindowsTests.testAWindowWhoseRoleCannotBeReadIsUnreadableWithItsError` | The same element and the same text |
| `NotificationCloserTests.testEachRecordNamesTheNotificationsApp` | `testAZettelNotificationIsClosedAfterItsTime` | Only in part: the two read the app from different records |
| `ClicksTests.testARefusedClickIsAnError` | `testAClickTheDaemonHandedOnIsReportedToItsSuccessorOnce` | Only in part: the same record, reached by another refusal |
| `ClicksTests.testAClickWithNoDaemonAdvertisedSelectsNothing` | `testAWithdrawnAdvertisementLeavesAClickNowhereToGo` | Only in part: never advertised and withdrawn end in one state |
| `FramingTests.testAMessageRoundTripsThroughTheDelimitedForm` | `testALengthPastOneByteIsAVarint`, `BannerServerTests` | Both make the same round trip with a longer message, or over a socket |
| `LogSiteTests.testATemplateWithoutPlaceholdersRendersAsItIs` | `testAnExtraValueStaysAFieldWithoutChangingTheText` | The same template rendered through the logger |
| `LogSiteTests.testATemplateRendersItsNamedValues` | `testARecordCarriesItsSiteAndTemplate` | Only in part: that one has a single text value, this one a number too |

### 3. `webapp-suite`: webapp unit and integration (1,843 CPU-s)

- 687 files and 13,272 cases. The two integration units cost 30 and 25 CPU-s a
  run, more than any unit batch.
- To weigh: what module loading, jsdom and stylesheet processing cost per process
  and per file; files that need no DOM; integration cases a unit test can prove.
- Dozens of files flush with `setTimeout(resolve, 0)`. Settle one way to await the
  work itself, following `test-waits`.
- `zettel test redundancy vitest` is validated, and one measurement costs more than
  its removals could save: see "Measuring vitest's redundant cases" below.

**Which cases look redundant (2026-12-24).** This list was the order for a
measurement by injected faults, which was tried and dropped ("Measuring vitest's
redundant cases" below). Rows 1 and 2 were judged by hand instead. Rows 3 to 8 stay
as they are: a case goes only when faults put in by hand show that the others catch
what it catches.

What removal can save sets the order:

- All 14,591 unit cases take about 26 s of wall inside tests in a full run, 1.8 ms
  a case. 87 files (4,187 cases) were timed again after an overloaded run of the
  whole suite, and took 9.2 s against 102.2 s in it. The files not timed again are
  scaled by that 11.2. They are marked `~`.
- So removing a third of the unit cases saves at most about 9 s in a run that
  reuses nothing, and less in a gate, which runs only the files a change reaches.
  Starting processes and loading modules, which costs more, does not shrink with a
  case count.
- The integration cases cost more each: 21 files, about 2,100 cases, and the two
  largest take 15 s alone. A run of theirs drives the real modules in the test's
  own process, so a fault in `src/` reaches them.

| Order | Tests judged together | Seconds | Faults in | Why it looks redundant |
| --- | --- | --- | --- | --- |
| 1 | `test/integration/refusals` (358 cases), with `test/sidebar/verbs` (277), `test/link` (149), `test/composer/composer` (122) and `test/feed/asks/{cold-gate,permission,question}` (289) | 7.7, then ~0.3, ~0.2, 0.3 and 0.8 | `src/rpc/refusal.ts`, `src/rpc/refuse.ts`, `src/link.ts`, `src/sidebar/verbs.ts`, `src/composer/composer.ts`, `src/feed/asks/` | One case per refusal arm, through the whole app, where a unit table words the same arms. 107 pairs of cases have near-equal names between `composer` and `link`, 78 between `cold-gate` and `permission`. |
| 2 | `test/integration/feed-kinds` (460), with the files of `test/feed/cards/` and `test/feed/rows/` (1,287) | 7.7, then ~2.4 | `src/feed/cards/`, `src/feed/rows/`, `src/feed/renderers.ts` | One feed row of each kind, drawn by the drawers the unit files test. |
| 3 | `test/sidebar/{roster,sidebar,row,subsections,band-fit}` (952) | ~6.0 | `src/sidebar/` | A roster case draws whole rows and a sidebar case a whole roster. `band-fit` spends 69% of its time in 26 cases of one function. |
| 4 | `test/feed/{feed,feed-view,bubble}` (722) | 3.1 | `src/feed/feed.ts`, `src/feed/feed-view.ts`, `src/feed/bubble.ts`, `src/scroll.ts` | The feed mounts the view the second file tests alone. Both `feed` and `bubble` re-open a tail, with near-equal case names. |
| 5 | `test/feed/cards/response` (222) | 1.0 | `src/feed/cards/response.ts`, `src/bubble/` | 15 cases of the one-line cap take 38% of it. |
| 6 | `test/status-mark` (249), with `test/footer/expanded` (297) and `test/sidebar/row` | 0.5 and 0.5 | `src/status-mark.ts`, `src/footer/expanded.ts`, `src/feed/child.ts`, `src/sidebar/row.ts` | Two tables of 78 cases take 90% of the file: each compares a child's mark with its sidebar row's, for every status. |
| 7 | `test/footer/strip` (587) | ~0.6 | `src/footer/strip.ts` | 362 cases draw each step as the status, 64% of the time. |
| 8 | `test/held/held-prompt` (284) | ~0.7 | `src/held/held-prompt.ts` | 8 cases of the folded prompt take 29% of it. |

Rows 1 and 2 are done (2026-12-25). Faults were put in by hand, and the old and new
files ran under each.

- `refusals`: about 295 acts became 79. Each control is refused with one shared arm
  and one of its own, which proves its wiring, and the arms that move the page are
  drawn at six controls. The words of every arm are the unit tables', now checked
  against the schema. Two arms (`notAChild`, `notSiblings`) had no unit case and
  have one.
  - The proof: with every arm's words broken, each of the 123 arms the old file
    caught by name fails a unit case. With each control cut off from its own
    words, every control the old file caught fails in the new one.
  - Old and new side by side in one run at load 15: 7.3 to 4.2 CPU-s, 6.7 to 3.5 s.
- `feed-kinds` stays as it was. Its read-only cases were made to share one page that
  draws each different row once, with the cases that act on a row in a second file.
  The same faults failed the same cases in both (338 rows drawn empty, 333 drawn
  with what a case forbids), and every row drew alike alone and together, but it
  saved nothing: 5.2 CPU-s in one file, 5.8 in two (the same run). A pushed row costs
  about 3 ms since `settle` stopped reading the markup. Drawing 153 rows in one hook
  also took 862 ms, and once over 3 s on a host with no core to spare. Do not
  build it again.

Not worth looking at:

- `test/main.test.ts` was the costliest unit file. Its modules are kept between
  boots now, and its 51 cases take 1.6 s in all, 32.8 s before.
- Every unit file not named here takes about 0.5 s or less.

One thing for whoever judges a row by hand: a table with one case for each arm of a
contract holds that every arm is drawn. A fault in code all arms share makes the rest
of the table look redundant, so each arm's own words must be among the faults, or the
table is pinned.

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

The ranked list, largest saving first. Items 1 to 4 are done.

1. **Integration: a node process per shim.** A run starts about 160 shims, and
   most cases never look at the process. Only about 8 kill it with SIGKILL, and a
   few more read its descriptors, signals or exit. The others now run the shim
   inside the test process: the same `src/main.ts`, its own copy of every module
   that holds state, the real sockets, files and lock holder. The generated
   protobuf modules, which hold no state, are shared. Cases about the process
   itself keep a real one, and one whole conversation runs through the real
   bundle. One named run of all 11 files on the finished change cost 25.8 CPU-s
   over five processes (2026-12-23), against 49 to 59 for the unit in the day's
   gates. In the gates of 2026-12-26 from 10:26 to 16:51: 34 by the units' means.
2. **Units: a process and a module graph per file.** vitest gave each of the 205
   files its own. They now share one per worker (`isolate: false`). The leaks this
   exposed are closed at their source: `test/worker-hygiene.ts` hands every file
   the environment, the clock, the globals and the log sink as the worker started
   them, and `test/fake/turn-gate.test.ts` no longer mocks `node:fs`. One named
   run of every file on the finished change cost 44 CPU-s (2026-12-23, load 25 to
   47). In the gates of 2026-12-26 from 10:26 to 16:51: 34 by the units' means,
   against the baseline's 74.
3. **Units: a process per batch.** In that run 13 processes cost 44 CPU-s, and
   only about 13 s of it was inside tests. With one module graph per process a
   larger batch costs nothing more, so a batch holds up to 256 files and areas under
   64 are pooled (`testrun/roster/roster.go`).
4. **Units: setup repeated per case.** Each of these did the same work for every
   case, and now does it once: `carry-shape` made a
   TypeScript program per case (2.1 s of the 13, now 0.5); `profiling` took a real CPU and heap profile per case
   (1.6 s, now 0.2), and keeps two real ones; `capture` ran the same refused command
   several times (1.9 s); the golden suites folded each vendor capture about ten
   times.
5. **The golden suites' overlap.** `convert/goldens`, `fake/goldens` and
   `fake/golden-conformance` cost about 2 s of the 13. Not worth a measurement:
   see "Measuring vitest's redundant cases" below.

Weighed and left alone: five cases of `test/integration/record.test.ts` wait out
the store's retry delay, whose last step is 300 ms. The wait uses no CPU, and a
shorter step leaves less time to restore the store before the retries run out.

#### Measuring vitest's redundant cases

`zettel test redundancy vitest` (`AGENTS.md`, "Which tests are redundant") holds,
and is not worth its CPU as a way to make gates cheaper.

- THE VALIDATION, 2026-12-25: `src/highlight.ts` with `test/highlight.test.ts` and
  `test/markdown.test.ts`, 206 tests under 137 faults, against vitest itself run in
  fresh processes for each fault. No difference. The measurement cost 137 CPU-s and
  89 s of wall time, and with the oracle 461 CPU-s and 414 s. Another area measured
  beside it, so its wall times are high.
- THE VALIDATION IS OWED AGAIN: how a verdict is reached changed on 2026-12-26 (tests
  that catch a fault only together, and a second look at weak proofs). A run that day
  was stopped after 19 minutes, still tracing: a worker asks for its cores anew for
  each visit, and beside two other measurements each wait took 2 to 4 minutes. Run
  it while no other measurement runs, and before any case is removed on one.
- THE REAL MEASUREMENT, 2026-12-26: the feed (`feed`, `feed-view` and `bubble`, with
  the four integration files that cover them), 806 tests under the 5,825 faults of
  `src/feed/feed.ts`, `feed-view.ts`, `bubble.ts` and `src/scroll.ts`. It was
  stopped after 77 minutes and at least 5,573 CPU-s, before any proof, so it says
  nothing of which cases are redundant.
- WHAT IT COULD SAVE: those files cost the gates about 604 CPU-s in the week before,
  61 runs, so about 2,600 CPU-s a month if EVERY case of them went. The part it ran
  cost over twice that. So no further measurement is worth starting to save gate
  CPU, neither the rest of `webapp-suite`'s list nor the shim's golden suites.
- What would change that: a measurement whose groups of faults cost much less. Once
  each fault had been asked of the tests likeliest to catch it (14 minutes), an hour
  went on small groups of the faults left, eight at a time.
- Before a case is removed on one: name a few test files and leave `-mutate` wide,
  since a narrow one licenses no removal. The measurement above was narrow, to
  learn the cost.
- Left undone:
  - the removals in the shim that a measurement would decide wait on
    `OWNER-TODO.md`;
  - a measurement killed outright leaves its `/tmp/zettel-fence-*` and `/tmp/z?????`
    directories, and nothing sweeps them.

### 5. `webapp-webkit-rules`: webapp-webkit, webapp-rules, knip (about 1,470 CPU-s)

Goal: from about 125 CPU-s in a gate that selects all of it to 25 or less, with
every rule still enforced on every file and every layout fault still caught.

Measured 2026-12-23. "Gates" is the mean of the 12 gates in the window. "Script" is
one run of a standalone script between 20:35 and 21:20 on 2026-12-23, when the
machine was overloaded: those rows are unreliable until measured again.

| Cost | CPU-s | Source |
| --- | --- | --- |
| `webapp-webkit`, 40 files in two processes | 60 a gate | gates |
| of it, WebKit's own processes | about 13 a gate | gates, program `other` |
| `webapp-rules`, seven processes | 58 a gate | gates |
| of it, the eslint case | 31 a gate | gates |
| of it, `styles.rules.test.ts` | 5.2 a gate | gates |
| webapp knip, shim knip | 5.0 and 3.6 a run | gates |
| one vite bundle of a webkit page | unreliable: 1.4 to 2.6 | script, four pages |
| eslint: the type program and what a change reaches | 4.4 of 39.7 | script, 21:45 to 21:55 |

The work, ranked by what it should save:

1. **eslint lints only what a change can reach.** Built. Nearly all of its cost is per
   file, over 1,217 files. A file is linted again when its text changed or when
   anything it imports, however far, changed in what another file can see of it.
   TypeScript's own builder state was tried first and rejected in review: it does
   not name a file that sees a changed type through one that only names it, so an
   error could pass. Measured 2026-12-23 at 21:55, load 35, one run each: 39.7
   CPU-s for every file, 4.7 with nothing changed, 5.2 after an edit to one
   function's body. Replayed over the last 60 webapp changes on master, half
   would lint 146 files or fewer and the mean is 285 (counts, not CPU).
2. **Webkit pages are bundled once each, by esbuild.** Built. Vite's own
   bundling was never the subject.
3. **One browser serves every webkit file of a process.** Built. About 40 were
   launched before. Each file keeps its own page. With items 2 and 4 the suite's
   45 files cost 25.1 CPU-s in one run at load 21.
4. **A webkit file is keyed on its own import graph**, not all of `webapp/src/`
   and `webapp/test/`. Built. A file names what it reads as a literal `new URL`,
   and each file a bundle was made from counts as read by the test that uses it.
   Checked by script 2026-12-24: all 3,557 files esbuild read are in the graph.
5. **The stylesheet is parsed once per process.** Built. `styles.rules.test.ts`
   called `rulesOf` at 142 places, each parsing the whole sheet again.
6. **The rules run as one batch.** Built. All 191 files pass in one process at
   13.9 CPU-s (one run at load 40, the lint aside), against about 24 in four
   processes. The scheduler still chooses how many processes a run takes.
7. **vitest starts without `npx`**: done, for every vitest suite.
8. **No webkit case moves to jsdom.** Judged 2026-12-23: six cases in two files
   (`click-expand`, `merge-paused`) measure no layout, and both read the
   computed paint of `:has()`, `var()` and pseudo-elements, which jsdom does not
   resolve. On the shared browser each file costs one page.
9. **knip is version 6**, built, which parses with oxc and builds no type program.
   Measured 2026-12-23 at load 20 to 30, one run each: 1.8 CPU-s for the webapp
   and 1.5 for the shim. Version 5 had also been missing every unused export of
   the webapp: six rule files loaded `src/` through `import.meta.glob`, and it
   counted a globbed file's every export as used. Version 6 does so only for a
   glob with no raw query spelled in the call. It named 14 unused exports, now
   gone. The rules read the sources from disk, once per process (`textUnder`,
   `webapp/rules/files-under.ts`), and a rule refuses a module glob.

Not measured: esbuild's and WebKit's CPU in the bundling script, which counted only
its own process.

### 6. `ert-redundancy`: showing that an ERT test is redundant

**Built, and dropped. No ERT test was removed, and none is proven redundant.**
The tool is on the branch `ert-redundancy-linear` (`e657d650fd`), not on master.
Its last validation did not end cleanly, and even a clean tool would hardly pay.
Where another section still waits for a fault measurement of ERT, shell or CSS, none
is coming.

What it would cost and save:

| What | CPU-s | Known how |
| --- | --- | --- |
| Measuring every unit file once | 15,000 to 28,000, over 30 hours | ESTIMATE: a pilot took 589 for 413 tests in 72 minutes, the last validation 300 for 113 |
| The whole `ert` suite, when every file reruns | 29 a run | Figure from `script-suites`, 2026-12-26 |
| The `ert` suite in a merge gate | about 10 a run | MEASURED: 374 in 38 runs over the 6 hours to 02:35, 2026-12-26. At that rate, 1,500 a day |
| The tests the pilot found removable, 167 of 413 | well under 1 a run | MEASURED |

Even if removals saved 40% of what the gates spend on ERT, about the share of tests
the pilot found removable, a whole measurement would take a month or more to break
even. `lisp/` changes several times a night, so its answers would be about old
sources by the time it ended. Removing tests here means fewer tests to keep, not less
CPU.

How the tool works, for whoever takes it up:

- `testrun/ert/faults.el` rewrites every production form of `lisp/` as it loads.
  One batch Emacs then holds every fault behind a switch, and nothing on disk
  changes: 105,532 faults, loaded in about 6 CPU-s.
- A trace of each test, twice, says which faults can change anything for it. Only
  those pairs are asked. A fault that acts while the modules load is asked of every
  test, in an Emacs loaded with it on.
- Three checks follow. Faults of kinds the search does not use are tried, and past
  fixes are undone one by one: either can put a test back. A sample of the answers is
  asked again in another process, and one that differs fails the whole measurement.

The last validation (2026-12-26) took 113 tests of four files, 19 minutes and 300
CPU-s:

- **It failed.** Of 1,564 answers asked again, 1 differed:
  `zettel-workspace-test-pu-a-piece-whose-page-the-verdict-let-go-loads-nothing`
  under the fault `stall-culprit.el:188:37:negate`. That fault is in
  `zettel-workspace-stall-culprit--add`, which adds to a unit's running totals, so the
  likely cause is that the answer turns on what the process charged before. That is
  not proven.
- 34 tests looked removable, 29 ms of CPU a run between them. Held-out faults had
  put a 35th back.
- Undoing 5 past fixes: a test that stays failed for 4. No test failed for the
  fifth, `88be3dcb72` in `threads.el`. For one of the 4, `04588f92ba`, all 113
  failed, which shows nothing about which tests are needed.
- **Load-time faults were only sampled**: 16 of 8,702. All 16 needed a fresh load
  of Emacs. So whether the tests that stay catch every fault of that kind is
  unproven, and that alone keeps every test.

To take it up:

- Check out `ert-redundancy-linear`, and rebase it on master before a measurement,
  never during one. `zettel test redundancy ert` needs a daemon built from it.
- Find why that answer differed, and measure again until none does.
- Make load-time faults cheap. They are loaded in groups, and one fault that keeps a
  module from loading fails every test, so its whole group is halved and loaded again.
- Keep its Emacs tests out of the gates first. `ertfault/emacstest` took 2.2 CPU-s a
  run (measured, 2026-12-26). It can never be reused, because it runs a sandbox and
  the kernel refuses one inside another, so every gate that selects `testrun` would
  pay it. The roster has no plain way to leave one package of a suite out.
- A measurement that is killed leaves its `/tmp/zettel-fence-*` directory behind.
- The integration files need the built fake daemon, which the request to the tests
  service (`testrun.v1.RedundancyErt`) has no field for.

One fix came out of it and landed. A fake compile worker in
`lisp/test-elisp-cache.el` hung on any source holding the letters "hang", and one
test's source says "changed". That test waited out a limit of 30 s, for 28 CPU-s in
each of 4 gates in 48 hours. It now takes 19 ms.

What else area 8 measured or weighed, and dropped:

- **Fault measurement of the shell harnesses** (branch `shell-fault-injection`,
  `f5d2240816`, built and reviewed, never run). ESTIMATE: several thousand CPU-s for
  `build-frontend-harness` alone, against about 3,000 a month if a fifth of its cases
  went. A rewritten case is proven by faults put in by hand instead.
- **Fault measurement of CSS and layout.** Not begun, for the same reason.
- **The stylesheet rule file.** 7 CPU-s in 4 hours of gates (MEASURED, 2026-12-26),
  not worth a change.

## `webapp-suite`: what is measured, and the ranked list

Source: the metrics store's merge gate series over the three days to 2026-12-23,
and vitest's own time breakdown in the archived gate logs. The host was
overloaded from 20:35 to 21:20 on 2026-12-23, and its timings are not to be
trusted: at most the last six minutes of the three days fall in that stretch.

Where the suite's 1,843 CPU-s go:

| Part | CPU-s |
| --- | --- |
| Integration, two units | 542 |
| Unit, fourteen batches with the typecheck and knip left out | about 1,098 |
| Typecheck | 143 |
| knip | 60 |

Where a vitest process's wall time goes, over 524 archived processes: test bodies
71%, importing modules 14%, transforming them 8%, standing jsdom up 5%, setup
files 1%. So the bodies come first, and process count second.

- The CPU charged to a single test is not reliable for the first test of a unit.
  `sidebar/section-classes.test.ts` compares three constants and is charged 7.7
  CPU-s a run, which is its process's loading. Rank by unit, then by profile.
- `failures`, `lifecycle`, `streams` and `merge-queue-offer` boot a whole app for
  nearly every case. The shared mount made `feed-kinds` 2.5 times cheaper.

A CPU profile of the test bodies (one run, 2026-12-23 at 21:23, the first that
recorded vitest's worker) shows where they go:

- Five integration files: 2.3 of 7.8 CPU-s compute a whole style for every
  element of the sidebar at every draw, to read that it runs no animation.
- `sidebar/row.test.ts`: 0.8 of 3.0 CPU-s parse the stylesheet, once a case.
- `main.test.ts`: 1.6 of 4.0 CPU-s decode the generated protobuf descriptors
  again for each case.
- Every process pays about 0.5 CPU-s to load jsdom.

The list:

1. Integration cases that boot the app each: done (`failures`, `merge-queue-offer`,
   `lifecycle`, `streams`, `refusals`, `feed-routing` and `page-mux`). What is left is
   moving what a unit test proves out of the integration files.
2. The computed styles, the stylesheet parse and the protobuf descriptors above: done.
   A draw on a page with no stylesheet computes no style for them, and the sheet and
   the descriptors are read once a process.
3. Fewer processes: a batch size of the webapp's own, at most 72 files and areas
   under 24 pooled. That is 8 unit batches in place of 14 and 1 integration batch
   in place of 2, and nearly every gate runs all of them. At 2.9 CPU-s a process
   that is an estimated 20 CPU-s a gate at most, and less where the runner cuts a
   batch into several processes to end sooner. One run each on a loaded host once
   put 96/24 above 48/12 (428 against 364 CPU-s, 2026-11-20, before reuse was per
   file), so it is judged by the gates' CPU and goes back if that is not lower.
   Done.
   - A failure seen only in a gate, which holds the most files in one process, is most
     likely one file leaking into another. It is fixed where the leak starts, never by
     isolating files.
4. No DOM for the files that need none: not worth doing. 332 of 428 unit files ask
   for jsdom and 53 of those never name it, though many of the 53 reach it through
   an import. Loading jsdom is 5% of a process's time and is saved only when every
   file of a process does without.
5. Redundant cases, by injected faults: measured once, on the feed, and dropped.
   See "Measuring vitest's redundant cases" below.
6. The guessed waits: done. 80 unit test files waited
   through a zero-delay timer or 2 to 40 empty turns; they share one `settle()`
   (`test/settled.ts`), which waits for the work itself, and a rule refuses a
   hand-made one. What it saves is small: a turn costs 0.01 CPU-ms under a fake
   clock, and 1.4 ms of wall on a real timer.
7. `vite-config.test.ts` built the whole production app three times, twice only to
   prove that its recorder sees a warning: done, those two build a two-module page.
   The file cost 2.9 CPU-s a gate.
8. Integration cases a unit test can prove: not worth doing. On a shared page a case
   costs a few milliseconds, as it would in a unit test, so the process it runs in
   weighs more than the case.
9. Booting the app again for each case, which evaluates every module afresh.
   `main-boot-logger.test.ts` booted the same failing page four times, 1.3 s of
   cases, to read four facts off it: done, it boots once. `main.test.ts` boots 49
   times in 1.8 s of cases, 36 ms each: set aside. About 16 of its cases read the
   same ordinary page, so sharing that boot would save about 0.5 s a gate, and each
   case would stop arranging its own page.
10. The app's stylesheet left on the page the files of a process share: done. The file
   that boots the real app put it there, and every later file computed its styles
   against it, 3.9 ms a read against 0.42. Each file now starts with an empty head.
11. What a file of a shared process leaves for the next, read for before the larger
   batches: done. A booted page's listeners on the window
   and the document, its link to Emacs, mounted topbar layers and a changed window
   size outlived their files. The boot's teardown now ends its own, and each file
   starts from a page torn down.

**`test/lint.test.ts` is cheap, and a change to a message reruns fewer webapp files
(2026-12-26).** The file was measured and left alone at 40.2 CPU-s, on the expectation
that it reran only when the lint's scripts or settings change, 3 of 316 landings. The
gates showed 44 CPU-s in each of 3 runs in 4 hours.

- Why it reran: its key held 4,065 messages, and it uses none. Of its last four
  passes, two followed a change to messages alone, one a change to messages and to the
  runner, and one a change to `eslint.config.js`. There were two causes.
  - The runner counted a generated name in any input, comments included, and the
    service is called `Zettel`: a comment naming the product keyed a file on all of it.
    A name now counts only in a unit that reads the generated file declaring it.
  - `test/setup.ts`, an input of every file, imported the feed's messages to reset the
    fixtures' order keys. It now imports their registry alone (`test/order-keys.ts`).
- After both, its key holds 9 messages, the client log's. The median of the 458 unit
  files went from 4,075 to 117, and 229 hold fewer than 100, where none did (computed
  from the import graphs, no run). The gates' figure is still to come.
- What still moves every file's key: what the setup and the configs do import (the
  logger and the link among them).
  A webapp file added or removed did too, until the next landing (below).
- What a run cost: nearly every case linted under the webapp's own config, each lint
  typing its program over TypeScript's whole library. One case still does. What a change
  reaches is shown on programs over a library of a few lines
  (`test/lint-reach.test.ts`), and what the lint keeps and refuses under small configs.
  Each of 39 faults put in by hand fails a case.

**A file added, a comment in a `.proto`, and an import nothing follows (2026-12-26).**

- A webapp file added or removed reran every webapp file: 14 of the 43 landings that
  touched the webapp in three days. Vitest walks the whole package to find even the one
  file it is named, so every key held every listing.
  - The runner now starts vitest through `testrun/vitest/named-files.mjs`, which hands it
    exactly the batch's files, so nothing walks. Vite's config loader and the WebKit
    pages' bundler listed directories to find an import; both now ask for its path.
  - A key lists the package's top directory alone, because node reads the directory it
    starts in. A name was added to it once in 14 days, in the shim.
  - A file that an importer would find ahead of the one it finds now is still an input
    of that importer.
- The lint cost 91 of the 155 CPU-s its suite took in the gates of 05:00 to 06:05, and
  its saved state was there each time. What it linted was the fault: a generated
  `_pb.ts` was judged by its whole text, so any `.proto` edit, a comment included,
  reached the 622 files that lead to it, about 30 CPU-s.
  - It is now judged by the declarations each file uses, and by their types: a comment
    counts only where a rule reads it (`@deprecated`). `webapp/bin/lint-reach.mjs`.
  - Files reached at ten real landings, before to after (computed, no lint run): five
    from 622 or 624 to none, one from none to none, and the four that changed messages the page uses
    622 to 528, 609 to 546, 546 to 518 and 512 to 484.
  - Not cut: those four. Most of the page leads to the message that holds every feed
    entry, and a type-aware rule may read any type it leads to.
- No key can follow a call that loads a module by a computed path, so the runner refuses
  to plan a test file whose imports hold one. `roster.ComputedImports` names the thirteen
  calls that are allowed, each with why it can load nothing the key misses.
- `@stryker-mutator` is gone from both packages: 516 to 365 packages in the webapp's
  lock, 600 to 476 in the shim's.

**What is left, and is not worth its own piece (2026-12-26).** The stylesheet's rule
file, `webapp/rules/styles.rules.test.ts`, holds 656 `it` calls over `src/styles.css`.
It cost 5.2 CPU-s a gate when each case parsed the sheet, and the sheet is parsed once a
process since. A measurement of CSS faults was planned to judge its cases, and is
dropped with those of ERT and shell (section 6 of the teams says why).

Measured and set aside: a gate transforms modules another worktree already
transformed, because vitest keys its module cache by the worktree's path.
Transforms are 9% of vitest's wall over 39 gates, and between 4% and 19% of any one,
so a cache shared by every worktree could save about 5% at most, and vitest offers
no way to key it otherwise.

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
3. **A run of `requirements.sh` was 40 or so subshells and 10 `jq` processes**,
   about 0.08 CPU-s for one entry, and the harness makes about 300. Sourcing the
   script once and calling it in a subshell saves only about 10% to 15%
   (1.66 to 1.51 CPU-s for 20 checks), so running the cases in one shell was NOT the
   fix. Fewer processes inside the script is, which speeds up installs too.
   These times are unreliable: they were taken between 20:35 and 21:20 on
   2026-12-23, when the machine was overloaded. The later ones are in my section
   above, item 2.

Likely, to be proven by whoever takes the piece (4 is proven: "The Swift suites"):

4. The Swift suites compile `swift-protobuf` in each new worktree. `launcher` cost
   14 CPU-s at least and 96 at most, `proto` 8 and 76. No worktree but the main one
   and two others holds a `.build`.
5. `launcher` was keyed on `conversation.v1` symbols, which it never uses, because a
   word in its Swift sources equals a Go or TypeScript binding's name. Fixed: a name
   counts only in a unit that reads the generated file declaring it.
6. `build-frontend` and `readiness` rebuilt a repository fixture and recomputed every
   system's source set for each case, with a process per step. `deploy-stamp` still
   rebuilds its fixture for each case.
   - `readiness-report.sh` started a subshell for nearly every value it printed, for
     16 systems, and its harness one `python3` for each value it read.
   - Proven and fixed for `readiness` and `build-frontend` (items 5 and 6 of my
     section above).

## The goal

- Under 30 CPU-s of shell suites per main gate, from about 298: a cut of 90%.
- No suite is never reused. True of every shell harness since `reuse-harnesses`.
- Every case that goes, and every harness that is rewritten, is held to the faults
  the old one caught.

## The ranked work

| # | Piece | Decision | Who | Expected |
| --- | --- | --- | --- | --- |
| 1 | The script graph and the launcher's key | Narrow both. | `reuse-key-names`, a child of `test-reuse` | Most reruns of 43 harnesses. Done |
| 2 | The walks of the five suites that were never reused | Done: each walk is split from its cases, so the cases are reused | `reuse-harnesses`, a child of `test-reuse` | About 4,000 a week |
| 3 | The density report | Done: one process counts the lines | this team | 1,300 a week |
| 4 | `launcher`, the `proto` plugin, `wifi-helper` | Done: one compiled `swift-protobuf` is kept for the host | `swift-build-reuse` | About 3,000 a week |
| 5 | Faults injected into shell | Dropped (section 6 of the teams): faults are put in by hand, beside each rewrite | nobody | |
| 6 | `build-frontend`, `readiness`, `deploy-stamp` | Cheaper in place: one fixture copied per case, fewer processes in the shared library. Deploys run the same code. Done for the first two and the library; `deploy-stamp`'s fixture is still rebuilt per case, and `bin/build-frontend.sh` itself waits for unlanded branches. | this team | 70% of each run |
| 7 | `requirements`, `install` | Fewer processes in the script. It must run before Go is installed, so it stays bash. Done. | this team | Half of each run |
| 8 | `realtest`, `logs` | Move the log reader's cases to its Go tests, which exist. `realtest` starts no process for each field any more. | later | 70% of each run |
| 9 | `shellcheck` | Done: one verdict per script | this team | About 1,000 a week |
| 10 | The harnesses that wait: bounce, runtime, store-reset, deploy-hook-probe, doctor, second-install | Done: each wait ends on its event, or the script is given its bound | this team | 36 s of held seats a full gate |
| 11 | The other 32 | Not worth a rewrite. Piece 1 stops nearly all their runs. | | |

## How a rewritten shell case is proven

By faults put in by hand: a condition turned around, a command dropped, an exit status
or a literal changed. The rewritten harness must catch every one the old harness caught.
A tool to do it was planned and is dropped (section 6 of the teams says why).
