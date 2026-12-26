# Zettel Optimization: the scoreboard

Every area posts here the goals it chose, what it landed and what it measured.
A row lands with the change it reports, or with the lead's next change. Numbers
come from the metrics store or from a named test run, with the date and the
window. Say when a number was taken under different conditions.

## The baseline

Old repository: the `*_test_*` series under the product's former name, main gates
of the merge queue, 49 runs in the store's 30 days up to 2026-12-22. New repository: `zettel_test_*` series,
17 main gates of 2026-12-23. Read on 2026-12-23, after the move.

| Main gate, one run | Old p50 | Old p90 | New p50 | New p90 |
| --- | --- | --- | --- | --- |
| Wall, seconds | 168 | 379 | 199 | 388 |
| CPU, CPU-seconds | 954 | 1,929 | 765 | 1,891 |

- The two are consistent, so the old numbers stand as the baseline.
- The CPU governor was on for the old runs and is off for this whole program.
  Compare CPU across that change, never wall time.
- 17 gates are few. Read a longer window before crediting any change with a
  difference this small. The three changes of 2026-12-23 are inside it and are
  not yet separated out.

CPU by suite over the new repository's first day of gates, CPU-seconds in total:

| Suite | CPU-s | Suite | CPU-s |
| --- | --- | --- | --- |
| daemon | 11,873 | webapp-rules | 695 |
| e2e | 3,000 | requirements-harness | 575 |
| ert | 2,567 | build-frontend-harness | 526 |
| webapp | 1,843 | launcher | 351 |
| shim | 1,795 | proto | 330 |
| repo-scans | 888 | testrun | 299 |
| webapp-webkit | 719 | ert-rules | 274 |

Heaviest daemon units in the same window, CPU-seconds: the five integration units
together 7,563, the build unit 1,561, `internal/wsm` 826.

Size on 2026-12-23:

| What | Count |
| --- | --- |
| Daemon packages | 273 |
| Daemon production Go, lines | 392,051 |
| Daemon test Go, lines | 672,136 |
| Go test functions, daemon | 21,862 |
| Daemon integration tests | 275 |
| Unit tests of its harness and fakes, in the same folder | 612 |
| Test and step functions in `e2e` | 464 |
| Webapp test files and cases | 687 and 13,272 |
| Shim test files and cases | 215 and 7,365 |
| ERT tests | 10,508 |
| Shell harnesses, files and lines | 59 and 20,529 |

Production, one day's average on 2026-12-23. Cores: daemon 0.66, tools run by the
daemon 0.86, tools run by shims 0.41, shims 0.08, sidecar 0.03, Emacs 0.02.
Memory, corrected: the first figures here added up sessions that never ran
together. The sum at each instant, averaged over 7 days of the old repository:
shims 1.7 GB, shim tools 2.3 GB, web content 1.4 GB, daemon 0.66 GB, Emacs
0.44 GB, store 0.21 GB, daemon tools 0.13 GB.

## Goals and results

| Area | Goals the lead chose | Landed | Measured before and after |
| --- | --- | --- | --- |
| Record store (`STORE.md`) | Database 3.6 GB to under 1.2 GB; ledger 7.6 million rows and 2.1 GB to under 100,000 rows and 20 MB; written to disk 10.5 GB a day to under 1 GB a day; WAL at its largest 788 MB to under 64 MB | The ledger stops growing: a shim numbers its batches, and the ledger keeps a stream write only once another write replaces it, unless it was progress. Fewer checkpoints and a log that restarts, streamed fragments delivered and not stored, the file rewritten while it serves, long frames compressed, and the run index cut to the rows of runs | 2026-12-26, before compression: database 5.30 GB to 2.83 GB in one rewrite of 3 min 36 s, writes held 31 ms; ledger 1.32 million rows and 0.34 GB; a commit 350 KB to 178 KB; WAL at most 61 MB in that rewrite. The database, the ledger and a day's writes are short of their goals or not read yet (`STORE.md`, "Where it stands") |
| 3 Shared setup | Daemon integration units, CPU-seconds a gate run, from the day before 2026-12-23: boots 72 to under 15; the test binary 165 to under 50; all five units 398 to under 150. `internal/wsm` 43 to under 20. Since 2026-12-26, all the integration units together under 20. | 2026-12-25: a fresh state database is created from its generated final statements (`daemon/internal/wsm/freshschema.sql`), not by replaying 216 layout steps. The same day: the migration tests carry each distinct old file forward once, every case on its own copy (`carryforward_test.go`); every other package opens its state through `wsmtest`, which closes it with the test; the CPU sampler no longer loses a test binary's use as it exits. 2026-12-26, the harness (`cheap-test-harness`): it pays for what changed. Followed files keep their registrations (production's follows too), one follow a wait, one reading of a daemon's warnings and of each log, one tick for every open bound, one linked copy of the prompts; a profiled run keeps a killed daemon's profile. The same day, the serving daemon (`cheap-serving-daemon`): a service's start, a boot's look at its services and a deploy read an unchanged installed binary's hash from the cache beside it, and a boot asks the service manager about each service once, not twice. Sixteen integration tests keep a daemon of their own, each listed with its reason by a rule that refuses a new one; the three that move what a host holds once share one. | CPU per fresh database, 20 creations each in one targeted run on the shared machine, unsynced writes, measured twice: 298 and 300 ms replayed, 8.4 and 9.0 ms from the statements. The whole `Open` of a new file is 8.7 and 9.1 ms, of an existing one 1.5 and 1.7 ms. A ready-made file image would save about 7 ms more, and was refused: it cannot be merged and would freeze a creation instant. Before the carried files, 2026-12-24: over 20 gate runs in 24 hours on the loaded shared machine, all of `internal/wsm`'s tests took 82.8 CPU-seconds a run, and 103 of the 107 tests changed 37.7. After, merge gates of 2026-12-25, CPU-seconds a run: `internal/wsm` 108 to 34, before and after the landing at 17:50; fresh daemon boots in the daemon integration units about 72 to about 40 (half-hourly readings, 65 to 126 before, 29 to 56 after, one of 97 beside it). All the integration units together show no clear change yet: 490 to 780 before, 427 to 784 after and one hour at 1,733. The planner also moved from five units to one or two that evening. The harness before, 2026-12-23, `-profile`, High Power, governor off: 25 canonical cases 23.7 CPU-s in 5 units, the test binary 7.8 of them; 7 boot-heavy tests 20.8 in 4 units, the test binary 6.1. Merge gates of 2026-12-26, all the integration units together, CPU-seconds a run: about 390 before the moved tests landed, 53 to 88 after, and 39 in the first reading after `cheap-test-harness`. Most of that fall belongs to `test-tier-moves`. Asking the state database before every operation whether the Watcher's file is attached was 12% of the CPU of the 8 daemons in one profiled run that day; `state-reads-own-connections` ended it. The gates after the serving daemon's second landing are not yet read. |
| 1. Admission (`test-admission`) | See "Admission" below | The planner's estimates and the seats it plans on | Real gates of 2026-12-26 under the core budget: the main run of a gate of about 1,000 units took 226 to 231s, from 355 to 373s, partly because its tests used about half the CPU. At 6 cores the goal for core use is nearly met; at 12 cores it is not met over a whole gate ("The core budget" below) |
| Record store (`STORE.md`) | Database 3.6 GB to under 1.2 GB; ledger 7.6 million rows and 2.1 GB to under 100,000 rows and 20 MB; written to disk 10.5 GB a day to under 1 GB a day; WAL at its largest 788 MB to under 64 MB | The ledger stops growing: a shim numbers its batches, and the ledger keeps a stream write only once another write replaces it, unless it was progress | To be read after the rollout |
| 3 Shared setup | Daemon integration units, CPU-seconds a gate run, from the day before 2026-12-23: boots 72 to under 15; the test binary 165 to under 50; all five units 398 to under 150. `internal/wsm` 43 to under 20. Since 2026-12-26, all the integration units together under 20. | 2026-12-25: a fresh state database is created from its generated final statements (`daemon/internal/wsm/freshschema.sql`), not by replaying 216 layout steps. The same day: the migration tests carry each distinct old file forward once, every case on its own copy (`carryforward_test.go`); every other package opens its state through `wsmtest`, which closes it with the test; the CPU sampler no longer loses a test binary's use as it exits. 2026-12-26, the harness (`cheap-test-harness`): it pays for what changed. Followed files keep their registrations (production's follows too), one follow a wait, one reading of a daemon's warnings and of each log, one tick for every open bound, one linked copy of the prompts; a profiled run keeps a killed daemon's profile. The same day, the serving daemon (`cheap-serving-daemon`): a service's start, a boot's look at its services and a deploy read an unchanged installed binary's hash from the cache beside it, and a boot asks the service manager about each service once, not twice. Sixteen integration tests keep a daemon of their own, each listed with its reason by a rule that refuses a new one; the three that move what a host holds once share one. | CPU per fresh database, 20 creations each in one targeted run on the shared machine, unsynced writes, measured twice: 298 and 300 ms replayed, 8.4 and 9.0 ms from the statements. The whole `Open` of a new file is 8.7 and 9.1 ms, of an existing one 1.5 and 1.7 ms. A ready-made file image would save about 7 ms more, and was refused: it cannot be merged and would freeze a creation instant. Before the carried files, 2026-12-24: over 20 gate runs in 24 hours on the loaded shared machine, all of `internal/wsm`'s tests took 82.8 CPU-seconds a run, and 103 of the 107 tests changed 37.7. After, merge gates, CPU-seconds a run, each run read on its own: `internal/wsm` 108 to 34 at the landing of 2026-12-25, about 43 when a gate splits it over four units; the goal of 20 is not met, and what is left is spread over some 2,500 tests. The harness before, 2026-12-23, `-profile`, High Power, governor off: 25 canonical cases 23.7 CPU-s in 5 units, the test binary 7.8 of them; 7 boot-heavy tests 20.8 in 4 units, the test binary 6.1. Merge gates, all the integration units together, CPU-seconds a run: about 510 on 2026-12-25 before the fresh schema, about 490 after it, 390 before the moved tests landed on 2026-12-26 and 46 to 61 after, 36 to 39 after `cheap-test-harness`, 23 to 27 in the first three after the serving daemon's second landing. The largest fall belongs to `test-tier-moves`, and gates already read 27 to 28 shortly before that last landing, so its own share is not separable. Of those three, fresh daemon boots are 1.2 to 1.4, the test binary 5 to 8 and the daemon processes, boots included, 13 to 16. Asking the state database before every operation whether the Watcher's file is attached was 12% of the CPU of the 8 daemons in one profiled run that day; `state-reads-own-connections` ended it. |
| 1. Admission (`test-admission`) | See "Admission" below | The planner's estimates and the seats it plans on | Simulated: a gate that reruns the daemon side, 199s to 121s of unit time at 8 seats. No gate with the governor off had run when this was written |
| 7 Reuse precision (`test-reuse`) | See "Reuse precision" below | The shim's root read (2026-12-23) | 19 shim units, about 75 CPU-s in all, reran on 284 of 286 landings |
| 1. Admission (`test-admission`) | See "Admission" below | The planner's estimates and the seats it plans on | Simulated: a gate that reruns the daemon side, 199s to 121s of unit time at 8 seats. No gate with the governor off had run when this was written |
| 7 Reuse precision (`test-reuse`) | See "Reuse precision" below | The shim's root read (2026-12-23). The webapp's and the shim's test files are keyed on what they read, and no longer on their whole package (2026-12-26) | 19 shim units, about 75 CPU-s in all, reran on 284 of 286 landings. The 785 webapp, WebKit and shim test files: 23.0% of them rerun by an average landing to 11.7% |
| 9 Production performance | Repeated switch p95 0.40 to 0.10 s; first switch 1.49 to 0.30 s; open 7.2 to 1 s; prompt echo 0.22 to 0.05 s; a tenth of the editor and page stalls; memory per open session halved; the full list is in `PRODUCTION-PERFORMANCE.md` | Nothing yet | Baseline read 2026-12-23. The daemon group's 0.66 cores above is mostly short-lived test tools: the daemon's own process used about 0.08 in a 45 s sample |
| Tier moves (`test-tier-moves`) | Daemon integration tests: from 274 to 31, each naming what only it proves (`tier-moves/STAY.tsv`). Their CPU per gate: from about 400 CPU-s to under 100. The e2e steps from 59 to 6, the store from 188 to 10, the sidecar from 138 to 4. No test goes before a fault injected in the code it guards fails a named unit test. | Every group, by 2026-12-26: the rows below. Each count reached its goal; the daemon's stands at 33 with two tests master gained since (`tier-moves/README.md`). | CPU-seconds of a gate that runs every test: the sum of each top-level test's mean over the passing merge gates (`zettel_test_cpu_seconds`). Before is the two days to 2026-12-24 00:00, after seven hours on the morning of 2026-12-26. `daemon/integration`: 386 to 45. The after figure still counts 12 tests that left during those hours; the 33 that stand took 29 of it, read once more at 08:16, and the 30 of them that stood before took 38 then. e2e without its perf phase: 68 to 8. The daemon's unit tests: 146 to 117, so they did not get dearer as tests moved into them. `cheap-test-harness` (area 3) landed on 2026-12-26 too and lowers the after figures, so its savings and these must not be added. The store's, the sidecar's and learn's after figures: not measured yet. |
| Tier moves, feed and streams (`feed-tests-to-units`) | Its 60 daemon integration tests: from 60 to 12, three of the 12 left with later changes. | 48 integration tests removed; 11 unit tests added and 6 turned into tables over what they proved. | Before, 2026-12-23, mean over the gates of 3 days (`zettel_test_cpu_seconds`, passing merge gates): 38.5 CPU-s a gate in the 47 removed tests macOS runs. After: the area's row. |
| 9 Production performance: editor stalls (`perf-emacs`, `EDITOR.md`) | stalls 5,922 in 14 days to under 300; none over 0.1 s in use, 0.25 s at startup; reload freeze 0.9 to 9.6 s to under 0.05 s; under 5% of stall time without a name; input wait p95 0.47 s to 0.1 s | item 1, the elisp reload (`precompiled-elisp-reload`, 2026-12-23)<br>every stall named by what held the editor (`attribute-editor-stalls`), the host's sleep taken out<br>roster and host pushes (`cheap-roster-pushes`): a push costs what it changed, tabs and pages are made in later turns, a dial never holds the editor<br>second round (2026-12-24): a key in the composer (`cheap-composer-keystrokes`), the idle editor (`quiet-idle-editor`), opening a workspace (`workspace-open-latency`), the first idle run of a start (`first-hooks-in-pieces`) | In an isolated batch Emacs, both on 2026-12-23 at 22:20, host load 30: the piece that holds the editor, 880 ms, 203 MB and 7 collections, then 480 ms of compiling in slices, to 17 to 23 ms, 1.7 MB and none. Reading the compiled code before it, slices of 10 to 16 ms, one of 34 ms with a collection in it. A push that changes nothing, the same 880 ms to 2 ms. A start's module load, 860 ms of CPU and 205 MB to 214 ms and 30 MB. Not yet read from production<br>before: 1,280 of 1,697 s had no true name (2026-12-15 to 2026-12-23). After: not measured until a day of use; read `bin/logs.sh --stalls --since 24h`. Cost: 1.6 to 2.2 us for each timed piece of work, from 0.6 us<br>isolated byte-compiled batch, 2026-12-23, load near 25, 91 rows and 67 tabs. One row changed, bytes to hooks: 0.4 ms and 146 KB to 0.15 ms and 22 KB. Whole roster: 2.6 ms and 2.0 MB to 2.2 ms and 1.4 MB. A call to a daemon that accepts nothing: 7.8 s held to 1 ms. Live numbers after the deploy: not read yet<br>batch Emacs, 2026-12-24. A key in a 10,000-character line: 2.47 ms and 167 KB to 0.20 ms and 9.8 KB. A tab bar render: 1,092 us and 465 KB to 379 us and 238 KB, and none on a clock. A workspace torn down: 7.2 ms to 2.1 to 2.4 ms. The first idle run held the editor 0.6 to 1.8 s in one piece at each of 16 starts, now one function a turn. Not yet read from production |
| 4 Waits, `test-waits` | No Go unit test waits 0.15 s or more (51 did); no one-shot timer of 10 ms or more fires in a passing test without a declared reason; no polls of our own processes in Go test code (35 sites, now 7, each with a reason). A daemon integration test that stays sits through no one-shot timer of 10 ms or more, but for two named in the first census. The design is `WAITS.md` | Landed by 2026-12-26: one shared clock for every Go system (`zettel/logging/clock`) with one fake that tests drive, rules that refuse any other clock or wait, and a census of the timers that run out, pushed per unit with each gate; every wait in `WAITS.md`'s unit table gone or driven by the fake; service stop bounds sized from what a loaded host measured; the sidecar reading a transcript when the kernel says it changed, no longer once a second (`WAITS-SIDECAR.md`). Landing last, from `test-waits`: the polls of the tests that stay end on events, the reaper's integration test asks for its sweep, one follow of a service's watch in place of four, and an outage the daemon observed ends when the network returns, not up to 5 s later | Waiting in the tests of the unit table: 46.9 s before, about 0.35 s after. The reaper's test: 5.6 s in a gate before, 0.66 s after. Files that write a clock of their own: 62 before, none after. From the vendor's stamp on a line to the store holding it, live: median 0.52 s before (p90 0.99 s), 0.09 s after (p90 0.15 s, 9,440 pickups on 2026-12-26). The goal of 0.05 s cannot be met so counted: the vendor itself writes half of its lines about 0.09 s after stamping them |
| Tier moves (`test-tier-moves`) | Daemon integration tests: from 275 to 31, each naming what only it proves (`tier-moves/STAY.tsv`). Their CPU per gate: from about 400 CPU-s to under 100. The e2e steps from 59 to 8, the store from 185 to 10, the sidecar from 134 to 4. No test goes before a fault injected in the code it guards fails a named unit test. | The lists and the audits of every Go integration and e2e test. The first group's landing is the next row. | Before, 2026-12-23, mean over the new repository's gates (`zettel_test_cpu_seconds`): 405 CPU-s in the integration package's tests, 50 of them in the 32 that stay. After: not measured yet. |
| Test tiers: daemon merge and workspace group | Move every test of the group that needs no running daemon down to unit tests, each replacement proven by injected faults | 2026-12-23, workspace `merge-tests-to-units` | Integration tests in the group: 40 before, 6 after. The 34 removed cost 59.5 CPU-seconds per merge gate that ran them (each test's median passing `zettel_test_cpu_seconds` over the 7 days to 2026-12-23, summed). |
| Tier moves, the daemon's last two (`merge-tests-to-units`) | What was left of the daemon's integration tier: the vendor block hold and the row's bring-up walk, proven on the turn path (`internal/turnpath`). The exit's order as one declared list. The test-only variables nothing sets, gone from production. | Audited integration tests: 34 before, 32 after, and 31 once the held-prompt ingress's case joined the handover test, each in `tier-moves/STAY.tsv`. | The 2 removed cost 1.39 CPU-seconds per merge gate that ran them (each test's median passing `zettel_test_cpu_seconds` over the 7 days to 2026-12-24, summed). |
| Test tiers: daemon deploy, handover and session group (`deploy-tests-to-units`) | Move every test of the group that needs no running daemon down to unit tests, each replacement proven by injected faults | 53 of 62 integration tests and one e2e step removed; 9 stay | Before, 2026-12-23, mean over two days of gates (`zettel_test_cpu_seconds`): 92.7 CPU-s per gate in the 53 removed, 12.9 in the 9 that stay. After: the area's row; the 9 now carry the folded cases. |
| Tier moves, e2e (`e2e-tests-to-units`) | From 59 e2e steps to 6, each naming the crossing only it proves (`tier-moves/STAY.tsv`). No step goes before a fault injected in the code it guards fails a named unit test. | 53 steps deleted or folded, seven new vendor goldens that all three systems' unit tests read, and the harness's own tests moved beside the helpers they test. | Before, 2026-12-23, mean of 24 samples over two days of gates (`zettel_test_cpu_seconds`): 65 CPU-s in the suite's tests, 10 of them in the 6 steps that stay. The kept landing step now also drives the page, which cost 4 to 5 in a world of its own. After: the area's row. |
| Tier moves, sidecar (`e2e-tests-to-units`) | From 138 integration tests to the 4 that need a real process or socket (`tier-moves/STAY.tsv`), and the harness's own unit tests. No test goes before a fault injected in the code it guards fails a named unit test. | 117 tests replaced, folded or gone with a helper nobody used; 17 harness self-tests stay beside their helpers. The program's flags are parsed by `parseOptions`, which a test can call. | Before, 2026-12-24, mean over the passing merge gates of 7 days (`zettel_test_cpu_seconds`): 6.7 CPU-s a gate in the package's tests, 0.2 of them in the 19 that stay. After: not measured yet. The first run of every test this changed, 2026-12-26: 1.1 s in the five units of unit tests and 0.6 s in the package that stays, wall. |
| 9 Production performance, `perf-webapp-memory` | Zettel's web pages together under 0.7 GB on average, from 1.4 (p95 2.6, over 6,060 samples of 2026-12-17 to 2026-12-23), with no switch slower. A page not shown under 125 MB. | Every document frees the children it redraws over, which the installed WebKit otherwise keeps for the page's life | A 50-row page after 1,200 pushes, after a full collection: 226 MB to 165 MB and 75,498 listeners to 522, for 8.0 and 8.1 s of CPU. Isolated runs on 2026-12-24, on a loaded machine. Not yet read from the live pages, whose largest hold few leaked nodes: most of their size is garbage a hidden page never gives back. |
| 9 Production performance, `perf-shim` | One idle session (shim, vendor process and helpers) under 100 MB, from about 210, and 5 processes, from 8. Its part that is ours, everything but the vendor process, under 45 MB, from about 125. A shim under 40 MB idle, and under 55 MB after a day's work. All sessions together, `avg_over_time((sum(zettel_process_footprint_bytes{process=~"shim\|shim_tools"}))[7d:5m])`: under 1.5 GB, from 3.8. | The shim's launch settings and an ASCII bundle; the shim holds its own locks; the vendor holder reuses its buffers; no reading of a transcript holds the whole file; a turn's backup compares its copy's end; a changed skill loads into the running session | A shim with the agent SDK loaded, idle: 86 MB to 38 MB. After 160 turns on the mocked vendor, then idle: 160 MB to 51 MB, for 3.35 s and 3.49 s of CPU. Two `shim-lock` processes a session (3 MB each) to none. A `vendor-holder` after 5,000 messages: 8.6 MB to 3.9 MB. Reading a 202 MB transcript: a compaction's peak 829 MB to 7 MB, the index each session builds 632 MB to 26 MB, a fork 1,264 MB to 547 MB. Isolated runs on 2026-12-23. Live on 2026-12-23 at 23:12 over 62 sessions, with only the lighter shim deployed: a new shim 58 MB (median and mean), an old one 102 MB; a session 164 MB and 7.2 processes. The vendor process, 65 to 126 MB live, is the vendor's own heap: no runtime setting or launch flag tried lowered it, and at 85 MB on the mean it alone nearly fills the 100 MB goal. Disk, over the day to 2026-12-24 01:00: the shims read 59.5 GB, up to 45.7 of it comparing backups at 1,788 turn ends; comparing the whole once per shim and then the end leaves 14.6. Restarts over the same day: 124 shims replaced for a changed skill, of 576 starts, to none (a reload in place takes 7 to 99 ms, isolated). Live figures after the landing are still to be read. |
| 9 Production performance, `perf-workspace-open`: truthful timings | An open in 1 s at p95 and a create in 0.5 s, each step of either readable from the store. This change moves no time; it says where the time went | `session_start`'s phase `compaction` and cause `compacted`; `zettel_workspace_step_seconds`, one observation per step of a create or open and one for the total they add up to | The same 36 resumes of the 7 days to 2026-12-23 20:35, 4 of which compacted. `vendor` for `resume`, p90: 22.3 s before; at most 3.6 s with those 4 summaries (18.2 to 25.4 s each, from their log records) taken out as the new phase does, leaving 2.8 to 3.1 s in each; the daemon's own reads around the call, which leave `vendor` too, were not stored apart before. `total` for `resume`, p90: 22.3 s before; 6.6 s after, only because the 4 that compacted now count under the cause `compacted`; no start got faster. Steps of a create or open: none stored before; read `zettel_workspace_step_seconds` from this change's deploy on |
| 9 Production performance, `perf-shim` | One idle session (shim, vendor process and helpers) under 100 MB, from about 185. A shim under 40 MB idle, and under 55 MB after a day's work. All sessions together, `avg_over_time((sum(zettel_process_footprint_bytes{process=~"shim\|shim_tools"}))[7d:5m])`: under 1.5 GB, from 3.8. | The shim's launch settings and an ASCII bundle | A shim with the agent SDK loaded, idle: 86 MB to 38 MB. After 160 turns on the mocked vendor, then idle: 160 MB to 51 MB, for 3.35 s and 3.49 s of CPU. Isolated runs on 2026-12-23, not yet read from the metrics store. |
| 6 Builds, `test-builds` | Compile, link and vet of Go per main gate: under 50 CPU-s, from 117 (average of 45 gates, 5,248 CPU-s in all). Linking in a full gate: under 20 CPU-s, from 77. A package compiled twice in one gate: never, from 42 times. A warm typecheck: under 1 CPU-s each. The host's Go build cache: never far over 64 GiB, and growing under 10 GB an hour with 60 worktrees building, from 33. | Typecheck of the webapp and the shim on TypeScript 7; the Go build cache held to its bound every hour instead of once a day; a changed lockfile links its own shared `node_modules` instead of installing a private copy | Typecheck, CPU-s, webapp: cold 23.6 to 3.8, warm 4.0 to 0.9. Shim: cold 13.0 to 2.7, warm 3.1 to 0.7. Single runs on 2026-12-23, not yet read from the metrics store. The cache had grown from 69 to 110 GB in 75 minutes that evening; its size after landing is still to be read. |
| 9 Production performance, `perf-shim` | One idle session (shim, vendor process and helpers) under 100 MB, from about 185. A shim under 40 MB idle, and under 55 MB after a day's work. All sessions together, `avg_over_time((sum(zettel_process_footprint_bytes{process=~"shim\|shim_tools"}))[7d:5m])`: under 1.5 GB, from 3.8. | The shim's launch settings and an ASCII bundle | A shim with the agent SDK loaded, idle: 86 MB to 38 MB. After 160 turns on the mocked vendor, then idle: 160 MB to 51 MB, for 3.35 s and 3.49 s of CPU. Isolated runs on 2026-12-23, not yet read from the metrics store. |
| 6 Builds, `test-builds` | Compile, link and vet of Go per main gate: under 50 CPU-s, from 117 (average of 45 gates, 5,248 CPU-s in all). Linking in a full gate: under 20 CPU-s, from 77. A package compiled twice in one gate: never, from 42 times. A warm typecheck: under 1 CPU-s each. The host's Go build cache: never far over 64 GiB. | Typecheck of the webapp and the shim on TypeScript 7; the Go build cache trimmed as it grows, checked every minute, instead of once a day; Go compiled without the debug information every link dropped; a changed lockfile links its own shared `node_modules` instead of installing a private copy; all 18 Go modules build in one workspace, so a shared package compiles once; a finished shared `node_modules` is read-only, and vitest's cache lives in the worktree; calls between daemons, and every unary call of the generated clients, go through one shared client instead of one per rpc; the compiler, linker and vet collect garbage less often in a run's build units | Typecheck, CPU-s, webapp: cold 23.6 to 3.8, warm 4.0 to 0.9. Shim: cold 13.0 to 2.7, warm 3.1 to 0.7. Single runs on 2026-12-23. In the merge gates, before and after it landed on 2026-12-24, means: webapp 11.6 (25 runs) to 4.3 (21), shim 5.2 (31) to 1.9 (31). The cache had grown from 69 to 110 GB in 75 minutes that evening; on 2026-12-25 at 22:03, five hours after the last of it landed, it held 64 GiB. Compiling all 18 Go modules into an empty cache: 320 to 242 CPU-s, and 3.4 to 2.5 GB written. Compiling and linking every daemon test binary into an empty cache without debug information: 311 to 276 CPU-s, and 1,957 to 1,446 MB written. One compile without debug information, three alternating runs on a loaded host, 2026-12-24: the generated `zettel.v1` client 78.5 to 38.0 MB and 6.7 to 3.8 CPU-s; `daemon/internal/server` 88.7 to 41 MB and 9.1 to 5.7 CPU-s (single runs, 2026-12-23). The `zettel` command: 79.1 to 72.1 MB. Compiling and linking five of the heaviest daemon test binaries under the runner's pins, means of three alternating runs, 2026-12-24: 59.6 to 51.8 CPU-s. **In the gates the Go goal is not met.** Compile, link and vet in a full gate (900 units or more), means, 2026-12-25: 389 CPU-s in the 11 gates before the landing, 322 in the 6 after. Six gates are few and each merge changes other packages, so take it as about a sixth less, not as settled; over the 25 full gates since 2026-12-23 the mean before was 324, which shows no saving. The units that share packages fell most (e2e build 17 to 6, the `zettel` program 24 to 12, the repository scans' build and vet 21 to 3); `daemon:build` is still about 156 of the 322, because a contract change recompiles and relinks nearly every daemon package. The same package compiled side by side by two units: at most 18 CPU-s a gate before (42 gates, 2026-12-21 to 2026-12-24), at most 8 after, median 1.8 (23 gates). Measured and not worth doing: running the Go units one after another (saves at most those 8 CPU-s a gate); one Go build for a whole run (saves the same, and a gate is bound by its seats, so tests that start earlier gain it nothing); fewer, grouped daemon test binaries (linking was 77 CPU-s of a full gate, so at best under 4% of its 2,146, and a change to one package would rerun its whole group); linking without symbols (about 5% of link CPU, and a profile loses its names); reading shell scripts and compiling elisp per file instead of whole (about 16 CPU-s each per run, together about 1% of gate CPU); a newer Go toolchain (compiling the daemon and the standard library into an empty cache: 70 CPU-s on 1.24.6, 76 on 1.26.11, 85 on 1.27.4, and a bigger binary on both; single runs, 1.24.6 twice, 2026-12-24); combining a deploy's Go builds (each takes 1 to 4 s of a deploy's 30, 39 deploys, 2026-12-25). Protobuf generation costs about 9 CPU-s a run, and 47 where Swift's generator is compiled first; `swift-build-reuse` shares that compile. |
| 9 Production performance, `perf-webapp-memory` | Zettel's web pages together under 0.7 GB on average, from 1.4 (p95 2.6, over 6,060 samples of 2026-12-17 to 2026-12-23), with no switch slower. A page not shown under 125 MB. | Every document frees the children it redraws over, of which the installed WebKit otherwise keeps up to 100,000 nodes while the page's window is not the active one | A 50-row page in an inactive window after 1,200 pushes, after a full collection: 226 MB to 165 MB and 75,498 listeners to 522, for 8.0 and 8.1 s of CPU. In the active window it changes nothing. Isolated runs on 2026-12-24, on a loaded machine. Not yet read from the live pages, whose largest hold few leaked nodes: most of their size is garbage a hidden page never gives back. |
| 9 Production performance, `perf-shim` | One idle session (shim, vendor process and helpers) under 100 MB, from about 185. A shim under 40 MB idle, and under 55 MB after a day's work. All sessions together, `avg_over_time((sum(zettel_process_footprint_bytes{process=~"shim\|shim_tools"}))[7d:5m])`: under 1.5 GB, from 3.8. | The shim's launch settings and an ASCII bundle | A shim with the agent SDK loaded, idle: 86 MB to 38 MB. After 160 turns on the mocked vendor, then idle: 160 MB to 51 MB, for 3.35 s and 3.49 s of CPU. Isolated runs on 2026-12-23, not yet read from the metrics store. |
| 9 Production performance, `perf-switching` | At the 95th percentile: a repeated switch under 0.10 s, from 0.40; a first switch under 0.30 s, from 1.49; a page load under 0.25 s, from 0.84. Read from `zettel_latency_seconds` for `switch_repeat`, `switch_first` and `page_boot`; the starting figures are 14 days to 2026-12-23. | The feed's boxes measured in one pass a frame; the four pages left last keep their drawn layers for at most three minutes (about 22 MB of graphics each, so at most about 88 MB); what comes into view counts only on a page being shown; one spare page, loaded for no workspace, which the next first switch takes (`SPARE-PAGE.md`; about 57 MB) | In the switch bench (WebKit without Emacs, four served pages, load about 15, 2026-12-25), p50 / p95: a first switch 461 / 535 ms to 321 / 419 (20 each), its rows placed to painted 244 / 278 to 116 / 154; a repeated switch 52 / 72 ms to 33 / 50 (40 each). The spare page, 20 first switches a case, without and with one ready: before it was built (2026-12-25) the whole switch 296 / 356 to 165 / 200; as built (2026-12-26, on a locked screen, so nothing painted) the switch to its rows placed 212 / 347 to 48 / 62. Not kept: descriptors built on first use, which only moved the work. Not yet read from the metrics store. |
| 6 Builds, `test-builds` | Compile, link and vet of Go per main gate: under 50 CPU-s, from 117 (average of 45 gates, 5,248 CPU-s in all). Linking in a full gate: under 20 CPU-s, from 77. A package compiled twice in one gate: never, from 42 times. A warm typecheck: under 1 CPU-s each. The host's Go build cache: never far over 64 GiB, and growing under 10 GB an hour with 60 worktrees building, from 33. | Typecheck of the webapp and the shim on TypeScript 7; the Go build cache trimmed as it grows, checked every minute, instead of once a day; Go compiled without the debug information every link dropped; a changed lockfile links its own shared `node_modules` instead of installing a private copy; all 18 Go modules build in one workspace, so a shared package compiles once; calls between daemons, and every unary call of the generated clients, go through one shared client instead of one per rpc; the compiler, linker and vet collect garbage less often in a run's build units | Typecheck, CPU-s, webapp: cold 23.6 to 3.8, warm 4.0 to 0.9. Shim: cold 13.0 to 2.7, warm 3.1 to 0.7. Single runs on 2026-12-23, not yet read from the metrics store. The cache had grown from 69 to 110 GB in 75 minutes that evening; its size after landing is still to be read. Compiling all 18 Go modules into an empty cache: 320 to 242 CPU-s, and 3.4 to 2.5 GB written. Compiling and linking every daemon test binary into an empty cache without debug information: 311 to 276 CPU-s, and 1,957 to 1,446 MB written. One compile without debug information, three alternating runs on a loaded host, 2026-12-24: the generated `zettel.v1` client 78.5 to 38.0 MB and 6.7 to 3.8 CPU-s; `daemon/internal/server` 88.7 to 41 MB and 9.1 to 5.7 CPU-s (single runs, 2026-12-23). The `zettel` command: 79.1 to 72.1 MB. Compiling and linking five of the heaviest daemon test binaries under the runner's pins, means of three alternating runs, 2026-12-24: 59.6 to 51.8 CPU-s. |
| 9 Production performance, `perf-workspace-open`: truthful timings | An open in 1 s at p95 and a create in 0.5 s, each step of either readable from the store. This change moves no time; it says where the time went | `session_start`'s phase `compaction` and cause `compacted`; `zettel_workspace_step_seconds`, one observation per step of a create or open and one for the total they add up to | The same 36 resumes of the 7 days to 2026-12-23 20:35, 4 of which compacted. `vendor` for `resume`, p90: 22.3 s before; at most 3.6 s with those 4 summaries (18.2 to 25.4 s each, from their log records) taken out as the new phase does, leaving 2.8 to 3.1 s in each; the daemon's own reads around the call, which leave `vendor` too, were not stored apart before. `total` for `resume`, p90: 22.3 s before; 6.6 s after, only because the 4 that compacted now count under the cause `compacted`; no start got faster. Steps of a create or open: none stored before; read `zettel_workspace_step_seconds` from this change's deploy on |
| 9 Production performance, `perf-shim` | One idle session (shim, vendor process and helpers) under 100 MB, from about 185. A shim under 40 MB idle, and under 55 MB after a day's work. All sessions together, `avg_over_time((sum(zettel_process_footprint_bytes{process=~"shim\|shim_tools"}))[7d:5m])`: under 1.5 GB, from 3.8. | The shim's launch settings and an ASCII bundle; the shim holds its own locks; the vendor holder reuses its buffers | A shim with the agent SDK loaded, idle: 86 MB to 38 MB. After 160 turns on the mocked vendor, then idle: 160 MB to 51 MB, for 3.35 s and 3.49 s of CPU. Two `shim-lock` processes a session (3 MB each) to none. A `vendor-holder` after 5,000 messages: 8.6 MB to 3.9 MB. Isolated runs on 2026-12-23, not yet read from the metrics store. The vendor process, 65 to 126 MB live, is the vendor's own heap: no runtime setting or launch flag tried lowered it. |
| 6 Builds, `test-builds` | Compile, link and vet of Go per main gate: under 50 CPU-s, from 117 (average of 45 gates, 5,248 CPU-s in all). Linking in a full gate: under 20 CPU-s, from 77. A package compiled twice in one gate: never, from 42 times. A warm typecheck: under 1 CPU-s each. The host's Go build cache: never far over 64 GiB, and growing under 10 GB an hour with 60 worktrees building, from 33. | Typecheck of the webapp and the shim on TypeScript 7; the Go build cache trimmed as it grows, checked every minute, instead of once a day; Go compiled without the debug information every link dropped; a changed lockfile links its own shared `node_modules` instead of installing a private copy; all 18 Go modules build in one workspace, so a shared package compiles once; a finished shared `node_modules` is read-only, and vitest's cache lives in the worktree; calls between daemons, and every unary call of the generated clients, go through one shared client instead of one per rpc; the compiler, linker and vet collect garbage less often in a run's build units | Typecheck, CPU-s, webapp: cold 23.6 to 3.8, warm 4.0 to 0.9. Shim: cold 13.0 to 2.7, warm 3.1 to 0.7. Single runs on 2026-12-23. In the merge gates, before and after it landed on 2026-12-24, means: webapp 11.6 (25 runs) to 4.3 (21), shim 5.2 (31) to 1.9 (31). The cache had grown from 69 to 110 GB in 75 minutes that evening; on 2026-12-25 at 22:03, five hours after the last of it landed, it held 64 GiB. Compiling all 18 Go modules into an empty cache: 320 to 242 CPU-s, and 3.4 to 2.5 GB written. Compiling and linking every daemon test binary into an empty cache without debug information: 311 to 276 CPU-s, and 1,957 to 1,446 MB written. One compile without debug information, three alternating runs on a loaded host, 2026-12-24: the generated `zettel.v1` client 78.5 to 38.0 MB and 6.7 to 3.8 CPU-s; `daemon/internal/server` 88.7 to 41 MB and 9.1 to 5.7 CPU-s (single runs, 2026-12-23). The `zettel` command: 79.1 to 72.1 MB. Compiling and linking five of the heaviest daemon test binaries under the runner's pins, means of three alternating runs, 2026-12-24: 59.6 to 51.8 CPU-s. **In the gates the Go goal is not met.** Compile, link and vet in a full gate (900 units or more), means, 2026-12-25: 389 CPU-s in the 11 gates before the landing, 322 in the 6 after. Six gates are few and each merge changes other packages, so take it as about a sixth less, not as settled; over the 25 full gates since 2026-12-23 the mean before was 324, which shows no saving. The units that share packages fell most (e2e build 17 to 6, the `zettel` program 24 to 12, the repository scans' build and vet 21 to 3); `daemon:build` is still about 156 of the 322, because a contract change recompiles and relinks nearly every daemon package. The same package compiled side by side by two units: at most 18 CPU-s a gate before (42 gates, 2026-12-21 to 2026-12-24), at most 8 after, median 1.8 (23 gates). Measured and not worth doing: running the Go units one after another (saves at most those 8 CPU-s a gate); one Go build for a whole run (saves the same, and a gate is bound by its seats, so tests that start earlier gain it nothing); fewer, grouped daemon test binaries (linking was 77 CPU-s of a full gate, so at best under 4% of its 2,146, and a change to one package would rerun its whole group); linking without symbols (about 5% of link CPU, and a profile loses its names); reading shell scripts and compiling elisp per file instead of whole (about 16 CPU-s each per run, together about 1% of gate CPU); a newer Go toolchain (compiling the daemon and the standard library into an empty cache: 70 CPU-s on 1.24.6, 76 on 1.26.11, 85 on 1.27.4, and a bigger binary on both; single runs, 1.24.6 twice, 2026-12-24); combining a deploy's Go builds (each takes 1 to 4 s of a deploy's 30, 39 deploys, 2026-12-25). Protobuf generation costs about 9 CPU-s a run, and 47 where Swift's generator is compiled first; `swift-build-reuse` shares that compile. |
| 8, team 5: webkit, rules, knip (`webapp-webkit-rules`) | Cut webapp-webkit, webapp-rules and the two knip units from about 125 CPU-s in a gate that selects them all to 25 or less. Every lint rule stays enforced on every file, type-aware rules included. | Nothing landed yet; built on `webkit-on-reuse`: the ranked list's items 1 to 6 and 9 | |
| 10 Daemon decomposition | Median test packages a daemon commit reruns 34 to 9 or fewer, 90th percentile 77 to 45 or fewer, median unit-test CPU 67 to 32 CPU-s. Integration rerun by component instead of whole on 96% of commits: half or less of it on average. No import cycle between the 12 components. Design: `decomposition/PLAN.md` | The component map, the first boundary rules, and `decomposition/blast_radius.py`, which replays four weeks of commits in 5 s | Baseline: 340 commits, 2026-12-23. The state rows are split from `internal/wsm` (2026-12-26), which saves nothing by itself: 39 packages and 172 CPU-s at the median, the CPU up because integration tests became unit tests. Merge, deploy and rollout stopped linking the views, the prompt queue and drain (2026-12-26): 34 packages and 133 CPU-s at the median, the mean 184.1 to 163.2, and `internal/merge` reruns on 58% of commits instead of 78%. Every package names the rows by their own packages (2026-12-26): 32 packages import `internal/wsm` instead of 77, 75 test packages at the 90th percentile instead of 88 and 42.8 on average instead of 48.2, with the median (34) and the CPU (134.1 CPU-s on average) unmoved. No package but the composition imports the store in production, each declaring the methods it calls (2026-12-26): 32 packages at the median instead of 34, 41.0 on average instead of 43.0, 77 at the 90th percentile instead of 75 since two packages gained tests, and 131.8 CPU-s on average instead of 134.6. The tests that still open the store cost 6.5 CPU-s a commit, 4.3 of them `internal/merge`'s. The server links none of the packages it answers for (2026-12-26): it reruns on 50% of commits instead of 90%, 25 packages at the median instead of 32, 37.8 on average instead of 41.0, 79 at the 90th percentile instead of 77 since the new contracts have tests, and 116.9 CPU-s on average instead of 128.4 (median 92 instead of 107), both on the same later costs. Next, `internal/merge` split into packages of its own, its deploy checks first |
| 9 Production performance, `perf-webapp-feed` | A tenth as many page stalls, none over 0.25 s from the feed; feed drawing on unshown pages a twentieth; one push of a long response under 4 ms; every stall over 0.1 s names its cause. See `WEBAPP-FEED.md` | A composer edit that does not move the highlighted branch touches no row and writes no INFO record. A push of a growing tree draws only what it changed. Only the mentions whose targets moved are linked again. A page stall says what blocked the page | Before, three days to 2026-12-23: 335 stalls, 151 s blocked, 11.4 s at worst; feed drawing 227 s, 186 s of it unshown, 4.7 ms a push; 102,073 composer pushes in 7 days. In headless WebKit, one run each: a push of a 78-branch tree 12.1 ms to 2.2, a push of mention targets 740 to 900 ms to 1 to 7. After, on the live system: not read yet |
| Production performance, `perf-workspace-open` | No session start waits on another's summary | `short-chats-skip-summary`, 2026-12-24: a start that compacts first gives its vendor-start slot to the next in line once its summarizer's process is up, and takes it back before its own session starts | A summary's slot was held for the whole summary: 13 to 24 s (p50 17.0 s over 32 recorded one-part summaries). It is held now only until the summarizer's process opens: 0.25 to 0.5 s in probes, at a host load of 42 to 76. In 28 days of daemon logs before (2026-11-26 to 12-24), 61 starts waited 2 s or more for a slot, and 4 of them overlapped another workspace's summary, for 10.5 to 19.0 s; one of the four slots was the most summaries ever held at once, so this is the most those 4 could have gained. Live starts after the landing are still to be read from `the summarizer's process is up` in the daemon's logs. Not covered: the second and later parts of a conversation over 360,000 characters start their process outside the slot. Turning the summarizer's thinking off was measured and left alone: 3.6 to 6.1 s faster on five short conversations, but the kept summary was 9 to 26% shorter and never the better one of six pairs judged blind |
| 9 Production, `perf-workspace-open` | Worktree step of a create or open: p50 under 0.1 s, p95 under 0.7 s. Create with a given name: p95 under 1 s. Open: p95 under 0.5 s. Resume: our own part under 0.25 s at 199 MB, and 0.35 s in all under 5 MB. | Nothing yet | Before, 2026-12-21 to 23, from the logs: worktree 0.9 to 6 s over 76 creates (9.1 s once); naming call 1.0 to 2.5 s; the rest of a create about 0.85 s; an ordinary resume 0.35 s under 5 MB and about 3.5 s at 199 MB. The 22 s p90 of resumed sessions is a compaction counted as the vendor's start. Not worth doing: turning off the thinking in a compaction's summary saved 3.6 to 6.1 s on five short conversations and nothing on a long one, but a blind reading of the six pairs preferred the summary with thinking in five and the one without in none (`short-chats-skip-summary`, 2026-12-24, one run each). |
| 9 Production performance, `perf-merge-and-tools` | Halve the time a landing spends outside its tests. The merge queue's status read under 0.02 s p50 and 0.05 s p95. No git process started twice for the same answer. | A merge queue's redraw runs off the merge's path, one at a time per repository, with one read per kind of row. Store calls to redraw a line of 70 merges: 504 before, 19 after, whatever the line's length, with no batch being worked on. Rows written by a second redraw of an unchanged line: 0. Both counted, not timed, 2026-12-24: the 504 by reading the old code, the 19 and the 0 as `TestARedrawsStoreCallsDoNotGrowWithTheLine` and `TestASecondRedrawOfAnUnchangedQueueWritesNothing` assert them. `zettel_merge_queue_redraw_seconds` measures it from its deploy on. A clean rebase in git's object database, and a count of every git process; neither is measured live yet. | Clean rebase of 10 commits, by unit test: 20 git processes before, 9 after, for any number of commits whose guessed merges hold (one more for each round of merges a guess costs). Baseline and ranked list in `MERGE-AND-TOOLS.md`. Steps outside tests, 2 days to 2026-12-24, 27 landings: rebasing 1,086 s, deploying 911 s, committing 465 s, awaiting a free worktree 230 s. Status read 0.043 s p50, 0.435 s p95. |
| 9, prompt path (`perf-prompt-path`) | Echo p95 0.03 s from the send command; held prompt drawn p95 0.03 s; classifier verdict p50 0.8 s; row drawn to the shim holding the turn p90 0.02 s; `SubmitPrompt` p95 0.05 s; first output, shim to drawn, p95 0.05 s | Closed on 2026-12-26. A lead's prompt starts no process; a classifier process is ready while the person types; the shim finds a prompt without parsing the conversation; a prompt that takes a one-shot back no longer waits for the sidebar's draw; the shim's write to the store has a time limit; and the faults found in handovers, held prompts and retries are fixed | No goal is met; five are nearer or newly measured, one is too early to call. Live, before then after: echo p95 0.22 to 0.135 s (26 echoes), typical 0.032 s. Row drawn to turn held, p90, 241 to 80 ms, the user's own 89 to 36 ms. `SubmitPrompt` p95 1.78 to 0.96 s, p90 0.80 to 0.19 s. A user's verdict 1.7 to about 1.1 s (3 samples). First output p95 0.088 s, held prompt 0.091 s (7), neither measured before. Windows and what holds the rest: `PROMPT-PATH.md`, "Goals" |
| Pruning (Go), `test-pruning` | Every Go unit package measured, and every proposed removal read by an Opus agent. A third of the unit test lines gone in every module, about 200,000 in the daemon. `internal/wsm` at half its gate CPU. No fault or line that was caught or reached before is lost: each caught fault is shown caught by a kept test alone or by several together, and a sample of packages is measured again after. The ranked list is in `PRUNING.md` | `daemon/internal/resolve/sidebar`: 128 of 666 tests and 52 table rows gone, 2,622 lines with their helpers. The old measure's verdicts were unsafe to act on, so it was rebuilt first | Measured on 2026-12-24 in `sidebar`, for 4h45m of CPU: 666 tests, 16,059 lines, 6.4 s; proposed 251 tests (4,894 lines, 1.5 s) and 119 rows (312 lines). The 128 tests that went took 0.7 s of the 6.4 s. `heldingress`: 13 of 40 tests proposed, 301 of 932 lines, none removed yet |
| 9 Production performance, `perf-daemon-views` | The daemon group's mean footprint over 7 days, `avg_over_time((sum(zettel_process_footprint_bytes{process="daemon"}))[7d:5m])`, under 0.20 GB, from 0.66. A daemon left behind by a deploy: under 100 MB of heap once its workspaces have moved, from 1,046. One change of the merge queue: at most one roster render, from one for each waiting merge. Allocation while working under 3 MB/s, from 15 to 100 on 2026-12-24, and under 0.2 MB/s while idle, from 0.35. | No compression on the services the daemon serves | Before: 4% of all the serving daemon allocated and 36 of its 347 MB of live heap were gzip writers (one live profile, 2026-12-24). After: none by construction. The footprint is to be read once deployed. |
| Production performance, `perf-workspace-open` | The shim's own part of a resume under 0.25 s at 199 MB, and no 0.5 s step while an MCP server connects | `faster-resume-reads`, 2026-12-23: a start reads a transcript's end and scans its bytes once, and MCP settling polls from 25 ms | Transcript steps (facts, repair, title) timed alone, before then after, three alternating runs each, on a host at load 26 to 28: 199 MB with 100 MB of subagents 2.3 to 5.7 s (2.4 to 2.8 CPU-s) before, 0.14 to 0.15 s (0.16 to 0.17 CPU-s) after; 5 MB 53 to 267 ms (0.06 to 0.09 CPU-s) before, 5 to 6 ms (0.01 CPU-s) after. Settling: 19 of 20 waits took one 0.5 s poll before; 0.025 s is the least now. Live starts after the landing are still to be read from the `session started` record |
| 7 Test infrastructure, `reuse-harnesses` | No suite reruns in every gate because it walks the checkout | `background-harness`, `home-lib-harness`, `requirements-harness`, `personal-values-harness` and `proto` reuse their passes, each keyed on what it reads. Their walks are `repo-scans`' `checkoutscans`, which any change reruns. | CPU-seconds a run, main gates of 2026-12-23 22:30 to 2026-12-24 00:15 against confined runs in the same hours, load 30 to 40: `requirements-harness` 55.1 to 50.5, with 0.5 more for the new `requirements-manifests-harness`. `personal-values-harness` 10.5 to 3.9. `background-harness` 6.2 to 0.5. `home-lib-harness` 4.7 to 0.7. `proto` unchanged: 10.6, or 48 where Swift's generator is built first. `checkoutscans` adds 8.2 to every gate. Of the last 100 landings, these would rerun: `background-harness` 17, `home-lib-harness` 19, `requirements-harness` 17, `requirements-manifests-harness` 29, `personal-values-harness` 20, `proto` 15. A change to the runner itself reruns every suite and is not in those counts. |
| 7 Test reuse, `reuse-repo-scans` | A landing reruns only the repository scans it can affect. | The scans grouped into packages by what they read; each file read and parsed once a process | The scans that shared one package: 15.7 CPU-s at each of the last 100 landings, to 5.3 when all rerun and about 3.5 averaged over the same landings. `daemonrules`: 19.9 CPU-s a run to 11.7, rerun at 51 of the 100 before and after. Longest unit's wall 10.9 s to 3.8 s. Before: gate averages over 3 days. After: one run on 2026-12-23 at a load average of 23 to 34, not yet read from the metrics store. |
| 8 Script suites (`script-suites`) | Cut the CPU of the Elisp, TypeScript and shell suites per main gate by at least 70% from the 2026-12-23 baseline, with every injected fault still caught. No test waits for time. Teams and their evidence: `SCRIPT-SUITES.md`. | Nothing yet | |
| 8, team 2 Shell harnesses (`shell-harnesses`) | Under 30 CPU-s of shell suites per main gate, from about 298 in the old repository's last week (14,624 CPU-s over 49 main gates). No suite left that is never reused. Every injected fault still caught. | The density report counts its lines in one process. The harnesses build their fixtures once and start fewer processes; `protoc-gen-swift` is compiled once for the host. With this row: the density cases are keyed on no system's sources, and the node store's names cost no process. `shellcheck` has a verdict per script | From real gates, CPU-s a run, `SCRIPT-SUITES.md`'s medians of ten gates to 2026-12-24 and then the first gate after the landing of 03:51 on 2026-12-26: build-frontend 82.2 to 48.8, requirements 55.0 to 40.3, readiness 31.4 to 12.7, realtest 20.4 to 10.4, install 16.9 to 11.2; deploy-stamp, which gained cases, 11.4 to 14.3. The report over the whole tree: 16.4 CPU-s before, 1.2 after, same output (2026-12-23, two runs of each in turn, on a loaded machine). The six harnesses that mostly waited hold a seat for 25.4 s in all, from 47.2 (one run after, on a loaded machine; to be confirmed on later gates). `proto` in a worktree that never built: 49.1 CPU-s where the host has no compiled `protoc-gen-swift`, 9.7 where it has one (2026-12-24, one run each). `shellcheck`: 22 CPU-s whenever a script changed, before; 24 to 28 over all 141 scripts after (2026-12-26, four runs), and a median of 3.4 for a landing that touches one (a week's commits replayed) |
| 8.1 Elisp suites (`ert-suite`) | Cut the CPU of `ert`, `ert-rules` and `byte-compile` per main gate by at least 85% from the 2026-12-23 baseline (3,025 CPU-s over 18 main gates), with every injected fault still caught. No test waits for time. | Each process loads the module once; native trampolines are kept across processes; the terminal tests wait for events. | What the files of a full run cost, their loading and tests: 162 s before, 79 s in the first run after, which also compiled 94 trampolines (2026-12-23). To be confirmed over the next gates. |
| 8.3 Webapp suite (`webapp-suite`) | Cut the webapp unit and integration suite's CPU per merge gate by at least 60% from 1,843 CPU-s over the three days to 2026-12-23, with every injected fault still caught and no flush that waits on a timer. | Vitest started without npx, integration cases on shared pages, a page settle that no longer serializes the page, the stylesheet and the generated modules read once a process, generated names counted only where their file is read, and lint tests over a library of a few lines. With this row: vitest is handed its files, so a file added or removed reruns only what imports it; a generated file is linted again by the declarations used, not by its text; an import by a computed path is refused | From real gates, CPU-s a gate run, the 46 runs of the three days to 2026-12-23 against the 7 of 2026-12-26 from 05:00 to 06:05, before this row's last landing: webapp 40.1 to 22.7, webapp-rules 15.1 to 22.1, webapp-webkit 15.6 to 3.6. Seven runs are few, and none was a landing of webapp features: read a day of gates before crediting it. The gate logs split it into files rerun and the cost of one (22 gates to 2026-12-23 20:00, then 8). webapp: 153 files a gate at 0.39 CPU-s, then 60 at 0.29. webapp-webkit: 18 at 1.37, then 6 at 0.51. webapp-rules' files: 77 at 0.31, then 97 at 0.07, and the lint 11.4 a gate, which this row's last landing cuts. Fewer files rerun is `test-reuse`'s part (a file is keyed on its own graph, page and vocabulary), with the generated names from here; the cost of a webapp file is this row's; that of a WebKit or rule file is `webapp-webkit-rules`'s |
| 8.4 Shim suite (`shim-suite`) | Cut the CPU of a full run of the shim's tests by at least 75%: the unit files from 105 to at most 26 CPU-s, the integration files from 64 to at most 16, against the highest gate reading of each unit. No case waits for time to pass, and every injected fault is still caught. | The unit files of a worker share one process and one module graph. Next: an integration case's shim runs inside the test process, and setup a unit file repeated per case is done once. | Before, 2026-12-20 to 2026-12-23, the gates' records: unit files 74 CPU-s a run by the units' means, 105 by their highest; integration files 52 and 64. After: still to come, from the gates that land the two changes and the ones after them. Named runs on the finished changes: unit files 44, integration files 25.8. |
| Tier moves, boot and lifecycle (`boot-tests-to-units`) | Its 55 daemon integration tests: from 55 to 9, three of the 9 left with other movers' changes. | 48 integration tests removed, one of them the feed group's, and one added that joins two of the 48; 16 unit tests added, 12 given more to assert, and 6 harness self-tests moved or rewritten into the harness package. 107 injected faults, each caught by a named test. | Before, 2026-12-23, mean over the merge gates of 3 days (`zettel_test_cpu_seconds`, passing): 57.3 CPU-s a gate in the 48 removed tests. After: the area's row. |
| 9 Production performance, `perf-logs-and-disk` | Logs under 120 MB on a working day and under 100 MB in the worst hour. `state/logs` under 1 GB. No directory without something that prunes or bounds it. | Nothing yet | Before: 371 MB on 2026-12-21 (undercounted: the daemon's central log had rolled), 1,378 MB in the hour from 23:00 on 2026-12-23, `state/logs` 5.6 GB. Read from the records on disk on 2026-12-24; see `LOGS-AND-DISK.md`. |
| 9 Production performance, `perf-sidecar` | The sidecar idle under 0.001 cores, from 0.027. Its disk reads under twice the bytes the vendor wrote, from 15.5 GB a day. Under 27,000 log records a day, from about 274,000, with no fact lost. A full scan with nothing changed under 20 ms of CPU, from 0.5 to 0.8 s. Under 50 MB read again after a restart, from up to 1.7 GB. | `sidecar-cheap-rescan`: the full scan, the heal check and the identity records ask only what changed | A scan with nothing changed: 0.45 to 0.69 s of CPU and up to 20.1 MB read, to 13 to 26 ms, 18 on average, and nothing read. The identity check of a tick: 2.0 to 4.8 ms of CPU to 0.8 to 1.5. Both by a program run by itself over the live tree on the busy host, 2026-12-24, 01:34 and 02:10. The idle, daily and restart goals are not yet read from the metrics store. The starting figures are of 2026-12-24, over 24 hours. The list and the designs are in `SIDECAR.md`. |
| 5 Tier moves, `prompt-tests-to-units` | The prompt, footer, restore and concurrency tests of `daemon/integration` proven by unit tests (`tier-moves/audit-prompt-footer.tsv`, 59 tests) | 56 tests replaced; of the 3 that stayed then, 1 still does | Top-level tests in `daemon/integration`: 275 to 219. The 56 cost 62 CPU-s in a gate that runs them all (the sum of each test's mean `zettel_test_cpu_seconds` over the 7 days to 2026-12-23), and 1,389 CPU-s over that week's gates, 17% of the 8,236 the package's tests cost. |
| 5 Tier moves, store and learn (`prompt-tests-to-units`) | The store's 188 integration tests and the learn service's 3 proven by unit tests (`tier-moves/audit-store-sidecar.tsv`): 10 and 1 stay. | 178 and 2 integration tests removed; the staying store tests share one store process wherever their subject allows. The store's unit tests now fail on any error record they did not expect. | Before, 2026-12-24, mean over the 11 passing merge gates of 7 days (`zettel_test_cpu_seconds`): 8.3 CPU-s a gate in the store's integration tests, 7.7 of them in the removed ones; 7.9 in `internal/db`'s unit tests, 0.2 in `internal/server`'s, 0.1 in learn's integration tests. After: not measured yet. |
| 9 Production performance, `perf-workspace-open` | An unnamed create from the editor waits under 1 s for its name at p50 | The naming process starts when the create prompt opens (`ReportCreatePrompt`), and the brief asks for a second, shorter name so a name of five words costs no retry | Question to answer, the daemon's own command line, cold and ready alternated, 2026-12-24. Load 108 to 151, six each: 4.04 s to 0.90 s at the median. Load 63 to 77, three each: 2.47 s to 0.64 s. Answers refused, 103 real commissions: 9 before, 0 after. Before, in the logs of 2026-12-17 to 23: 75 creates, first answer 1.96 s at p50 and 2.90 s at p90, 11 of them refused and asked again for another 1.1 to 3.1 s. The live figure is still to be read, from the `process` field of the `daemon.workspace.naming` records |

## Reuse precision

The measure is the CPU a landing's gate must spend because the landing touched
an input. It is computed, not sampled: today's keys for every unit, replayed over
the 286 landings from 2026-12-09 to 2026-12-23, each unit weighted by its average
CPU in the gates. It leaves out builds and the suites that are never reused, and
counts one gate per landing.

| CPU-seconds a landing must rerun | Mean | p50 | p90 |
| --- | --- | --- | --- |
| Before | 883 | 876 | 2,120 |
| With the shim's root read and the runner's own code out of the keys | 724 | 761 | 1,452 |
| With each ERT file on the data and the fake daemon it uses itself | 709 | 761 | 1,390 |
| Goal | 300 | 100 | 900 |

A whole roster costs about 2,120. The goal beyond it depends on the daemon being
split, since the integration units alone are 227 of the mean.

Where the 883 goes, and what is being done, largest first:

| Cause | CPU-s a landing | Work |
| --- | --- | --- |
| The daemon's integration units depend on the whole daemon | 227 | `test-tier-moves` moved most of the tests out; a further split is dropped (below) |
| The e2e suite is one unit | 145 | `test-tier-moves` keeps 6 of its 59 steps, so a split is no longer worth it (below) |
| Any edit to the runner reruns every suite | 100 | Done: a unit is keyed on its command and the 8 to 14 runner files that act on it |
| Five harnesses are never reused (not in the 883) | 82 | Done (`reuse-harnesses`) |
| The shim's checks and integration files read the whole repository | 75 | Done |
| Every ERT file was keyed on the fake daemon, the skills and Doom's files | 15 | Done: 8 of 115 files start the daemon |
| Repository scans read everything on every landing | 35 | Done (`reuse-repo-scans`): grouped by what they read |
| Each of 44 WebKit files was keyed on the whole webapp | 8 of 23 | Done: a file is keyed on the page it bundles |
| 48 harnesses were each keyed on every script of `bin/` | see below | Done: a harness is keyed on the scripts its scripts name |
| Every webapp and shim test file was keyed on the whole vocabulary, and every WebKit one too on the scripts that prepare `node_modules` | 11.9 | Done: each file's import graph holds the vocabulary it reads, and no unit runs those scripts |
| shellcheck was keyed on 82 documents | 3.1 | Done: they are left unread, and refused |
| Other suites were keyed on the documents in the directories they declare | 15.6 | Done: a document is keyed by its name alone, but for a test that reads it (below) |

The rows above on the WebKit files, and on the webapp's and the shim's test files,
were counted as done and were not. From 2026-12-14 to 2026-12-26 every test file of
`webapp`, `webapp-webkit` and `shim` was keyed on its whole package, so an edit
anywhere in `webapp/` or `agent-shim/claude/shim/`, to a document or to another test
included, reran the whole suite. Each vitest config imports its package's
`protobuf-runtime-aliases.ts`, which named the package's directory to join a path
onto it, and the runner takes a directory a file names by `new URL(...)` for one the
file walks. What was cut from the keys in those twelve days was cut from the
declarations alone. Now the config names no directory, and a config, a setup file or
an integration build that names one is refused as the run is planned. The shim's
declarations for every file, the metaprompts, the shared `testdata/` and the sources
of its helpers, moved to the files that read them.

| Suite (test files) | Repository files in a key, median | Files an average landing reruns | Landings that rerun every file |
| --- | --- | --- | --- |
| `webapp` (486) | 1,369 to 66 | 22.6% to 12.7% | 55 to 17 |
| `webapp-webkit` (53) | 1,358 to 47 | 21.7% to 10.4% | 55 to 10 |
| `shim` (246) | 1,813 to 120 | 24.3% to 10.2% | 65 to 12 |

Computed 2026-12-26, no gate measured yet: the keys of the tree before and after the
change, replayed over the 268 landings on master from 2026-12-24, 114 of which touch
an input of the three suites. A key's files leave out the names it only looks up. A
landing that reruns every file now changed the runner, a package's lockfile or
config, or a module or message every file of the suite reads. Every file of the three
suites passed run alone, confined to what its own key holds.

Editing documentation no longer reruns tests, except the few that check the document
itself (2026-12-26). A document in a directory a suite declares is keyed by its name,
and the test that opens one it did not name is refused. What an average landing
reruns for its documents alone, that is, units none of whose other inputs it touched:

| | Before | After |
| --- | --- | --- |
| Units | 3.8 | 2.1 |
| CPU-seconds, about | 23 | 7 |
| Units whose key holds a document's contents, of 1,895 | 458 | 169 |

Computed from the keys every unit passed on before and after the change, replayed
over the 306 landings on master from 2026-12-24, 285 of which touch a document. Each
unit counts its average CPU in the gates of the last three days, and a file of a
batch an equal share of its suite. No gate is measured yet. The files that hold every
elisp rule went from 411 reruns to 8, for the skills' text they were keyed on. What
is left is two metaprompt landings, which every elisp file and the shim's integration
files read, the briefs in `prompts/`, and the repository scans that read every file.

Edits to comments alone are 8% of the Go files landings change. Ignoring them
would save about 3 CPU-s a landing, so it is not worth doing yet.

A second key on a daemon test package's linked binary, which drops code the tests
cannot reach, would save about 7 CPU-s a landing, so it is not worth doing yet
either. Reruns caused only by a dependency cost 31 CPU-s a landing, and 9 of 41
relinked test binaries came out identical (`test-builds`, four merges, 2026-12-23).

Sharper matching of the generated protobuf names is not worth doing (computed
2026-12-24 over the 288 landings from 2026-12-09, 708 CPU-s a landing). Matching a
file only against its own language's names and dropping the bare name of the
service `Zettel`, which every mention of the product matches, saves 1.5. Leaving
comments out as well saves 6.3. Closing a service only over the methods a unit
names saves 8.8 with both. It would cut the symbols in a Go unit's key from 4,280
to about 1,150, but the units that rerun mostly rerun for their own sources. One
hole found on the way is closed: Swift's names (`Zettel_V1_DesktopBanner`) matched
nothing, so the launcher was keyed on its symbols only through its documents. Its
four generated Swift files are now keyed by their bytes.

Splitting the e2e suite is not worth doing (2026-12-24). 192 of 286 landings rerun
it whole, 40 of them only for a change to `webapp/`, and only one scenario mounts
the webapp. Its own unit would have saved about 30 CPU-s a landing. The tier moves
leave six steps, of which one mounts the page, so the saving falls below 3.

Splitting the daemon's integration unit further was planned and is dropped
(2026-12-26). Once the tier moves landed, its tests cost about 56 CPU-seconds a gate
in one or two units. Each is keyed on the whole daemon it runs, so a split would save
nothing.

Harnesses keyed on the scripts they reach: the 48 of them would have rerun 291
times over the last 100 landings, from 681, and hold 678 scripts between them, from
2,866 (computed 2026-12-24, no gate measured yet).

Three ways a stale pass could have landed were found and closed on `test-reuse` on
2026-12-24. A `.proto` edited without regenerating, or generated code written while
the run went on, moved no key, because keys were taken from the `.proto` files: they
now come from the generated code each unit compiles. A vitest file in a batch could
read a file only its batch-mate declared: each file's reads are now recorded and
held to its own declaration. And six repository-wide script rules read files their
harness did not declare: they are now a repository scan.

An independent review of `test-reuse` on 2026-12-24 found more, closed on the same
branch. A message's key did not hold its file's syntax or options, its file's
extensions, the parameters the Go generator ran with, or the generated client of a
service. Code that walks from one message to its whole file was keyed on the
messages it names alone. And the record of a batch's reads could have come out empty
without failing the batch. What these add in reruns has not been
computed.

A confined test could still ask whether an undeclared file exists, which opens
nothing: its pass was reused after that file was deleted or added. Since
2026-12-25 the sandbox refuses the question too, everywhere but at the paths a
tool is known to look for and pass over. This saves no CPU. What it found on its
first runs: npm, knip, Vite, tsc and Swift's linker each look for files no suite
declared, and such a file, added later, could have changed an outcome under an
unchanged key. It found two more undeclared lookups at its first merge gate
(2026-12-26): the overlay-only package `daemon/seamprobe`, and the e2e webapp
layer's write probe.

What dependency bloat costs, and why most of it is not worth removing, is in
`DEPENDENCY-BLOAT.md`. The figures for the vocabulary, the scripts and the
documents above are its computation, over 126 landings of 2026-12-23 to 25.

The check on each vitest file's own reads paid for itself on its first whole run
(2026-12-24). In the shim suite seven files read sources that only another file of
their batch declared, so a change to those would have reused their pass. Each now
declares what it reads. The three webapp suites had none.

No file of the `ert` or `shim` suite needs what it does not declare (2026-12-26).
Every file of the `ert` suite (113 units) and every shim unit, unit and integration
(248), ran once confined alone, by temporarily setting both suites' batch size to one.
All passed, so none has a result that rests on an undeclared read, child processes
included. The eight files of `ert-rules` were not part of it. It cost
347 CPU-seconds. For the shim it proved less than it said, since each file could then
read its whole package. It was repeated the same day once the keys were cut, with
the webapp's and the WebKit suite's files too (487 and 53): all passed but
`test/vite-config.test.ts`, which builds the webapp and now declares the pictures the
build reads. To repeat it: set `Batch: &Batching{Max: 1, Min: 1}` on the suite,
add a comment line to `testrun/vitest/file-reads.mjs` or `testrun/ert/driver.el` so
no pass is reused, run the suite, and restore both.

ERT files that declare data of their own now run alone, because an ERT batch has no
check on each file's own reads. There are seven. Each costs at most one more Emacs
start, about 0.3 s, and only when that file reruns.

Vetting `e2e` twice, untagged and with `perf,realtest` together, instead of three
times would save about 100 CPU-s a day (`test-builds`, 2026-12-24). It is not done:
a realtest file that uses a name only a perf file defines would then pass the gate.

Whole gates reran for the language setting of whatever started them (2026-12-24).
Every key holds the text `timeout --version` prints, which spells its author with or
without an accent by the locale. Four gates between 2026-12-23 14:18 and 2026-12-24
00:40 reran 401, 438, 278 and 350 units for that letter alone, and it was part of
the cause in four more. The fix landed on 2026-12-25.
Since then a merge gate and a run an agent starts key a unit the same: every
one of the 36 tools and variables had one value over 3,298 stored passes and
outcomes of 2026-12-25, both kinds of run among them.
Of the gates that reran the whole roster in those hours, the other causes were
edits to the runner (`land-reuse-runner-key`) and to the wire contract.

The gate's table of what each path selects misses files the suites declare they
read. A merge changing one lands without the suite that reads it. What the owner's
ruling already covers is fixed (thirteen harnesses of `bin/` scripts that no change
to `bin/` ran); the rest is a question in `OWNER-TODO.md`.

Planning a whole run lists its Go modules' packages by one `go list`, instead of
one for each module and each shared program (`one-go-listing`). Measured
warm at a load average of 28 on 2026-12-24: 14.6 to 2.7 CPU-s a plan. The listings
under build tags cost 3.9 either way. No key moves: on 2026-12-25 the one listing
and the separate ones agreed on all 28,075 package records compared. Not yet read
from a gate.

Keying each ERT file on the Lisp modules it uses would save 1.7 CPU-s of 82.7,
because 80 of the 92 modules in `lisp/` depend on each other in one circle.

The three changes of 2026-12-23: before the runner set its own `PATH`, whole gates
of 2026-12-21 and 22 reran because of it (467 of 467 daemon units in one). No gate
since has missed on `PATH`. The other two, on the integration units' and the e2e
suite's inputs, cannot be told apart in so few gates.

## Admission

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
| 9 Production performance, `perf-logs-and-disk` | Logs under 120 MB on a working day and under 100 MB in the worst hour. `state/logs` under 1 GB. No directory without something that prunes or bounds it. | Nothing yet | Before: 371 MB on 2026-12-21 (undercounted: the daemon's central log had rolled), 1,378 MB in the hour from 23:00 on 2026-12-23, `state/logs` 5.6 GB. Read from the records on disk on 2026-12-24; see `LOGS-AND-DISK.md`. |
| 9 Production performance, `perf-sidecar` | The sidecar idle under 0.001 cores, from 0.027. Its disk reads under twice the bytes the vendor wrote, from 15.5 GB a day. Under 27,000 log records a day, from about 274,000, with no fact lost. A full scan with nothing changed under 20 ms of CPU, from 0.5 to 0.8 s. Under 50 MB read again after a restart, from up to 1.7 GB. | Nothing yet | The first numbers are of 2026-12-24, over 24 hours except the scan, which was measured by itself on the busy host. The list and the designs are in `SIDECAR.md`. |
| 9 Production performance, `perf-sidecar` | The sidecar idle under 0.001 cores, from 0.027. Its disk reads under twice the bytes the vendor wrote, from 15.5 GB a day. Under 27,000 log records a day, from about 274,000, with no fact lost. A full scan with nothing changed under 20 ms of CPU, from 0.5 to 0.8 s. Under 50 MB read again after a restart, from up to 1.7 GB. | `sidecar-cheap-rescan`: the full scan, the heal check and the identity records ask only what changed | A scan with nothing changed: 0.45 to 0.69 s of CPU and up to 20.1 MB read, to 13 to 26 ms, 18 on average, and nothing read. The identity check of a tick: 2.0 to 4.8 ms of CPU to 0.8 to 1.5. Both by a program run by itself over the live tree on the busy host, 2026-12-24, 01:34 and 02:10. The idle, daily and restart goals are not yet read from the metrics store. The starting figures are of 2026-12-24, over 24 hours. The list and the designs are in `SIDECAR.md`. |
| 9 Production performance: editor stalls (`perf-emacs`, `EDITOR.md`) | stalls 5,922 in 14 days to under 300; none over 0.1 s in use, 0.25 s at startup; reload freeze 0.9 to 9.6 s to under 0.05 s; under 5% of stall time without a name; input wait p95 0.47 s to 0.1 s | none yet | none yet |
| 9 Production performance: editor stalls (`perf-emacs`, `EDITOR.md`) | stalls 5,922 in 14 days to under 300; none over 0.1 s in use, 0.25 s at startup; reload freeze 0.9 to 9.6 s to under 0.05 s; under 5% of stall time without a name; input wait p95 0.47 s to 0.1 s | every stall named by what held the editor (`attribute-editor-stalls`), the host's sleep taken out | before: 1,280 of 1,697 s had no true name (2026-12-15 to 2026-12-23). After: not measured until a day of use; read `bin/logs.sh --stalls --since 24h`. Cost: 1.6 to 2.2 us for each timed piece of work, from 0.6 us |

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
- At 12 cores it is not met over a whole gate. Units use 8 to 9 cores, but the rule
  suites run first, at 1.5 to 5 cores for 22 to 26s, held by two one-core units:
  `compiled-modules` and `shellcheck`, which script-suites is shortening. No large
  gate has run at 12 cores with every fix yet: the lid has been open since about 09:28.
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
  188.0s at 6 cores, 98.8s to 94.4s at 12. No real run has shown it yet.

Fault measurements starved gates of it: on 2026-12-26, 02:16 to 02:22, a gate of
435 units took 287s where 131s was planned, at 2.6 cores, and 422 units waited while
all tests together used 3 to 6 of the 12. Each measurement process held 2 cores and
used about 2s of CPU in 35 to 100s; it is now charged what its kind has used.
| 9 Production performance, `perf-shim` | One idle session (shim, vendor process and helpers) under 100 MB, from about 185. A shim under 40 MB idle, and under 55 MB after a day's work. All sessions together, `avg_over_time((sum(zettel_process_footprint_bytes{process=~"shim\|shim_tools"}))[7d:5m])`: under 1.5 GB, from 3.8. | The shim's launch settings and an ASCII bundle; the shim holds its own locks; the vendor holder reuses its buffers | A shim with the agent SDK loaded, idle: 86 MB to 38 MB. After 160 turns on the mocked vendor, then idle: 160 MB to 51 MB, for 3.35 s and 3.49 s of CPU. Two `shim-lock` processes a session (3 MB each) to none. A `vendor-holder` after 5,000 messages: 8.6 MB to 3.9 MB. Isolated runs on 2026-12-23, not yet read from the metrics store. The vendor process, 65 to 126 MB live, is the vendor's own heap: no runtime setting or launch flag tried lowered it. |
| 9 Production performance, `perf-sidecar` | The sidecar idle under 0.001 cores, from 0.027. Its disk reads under twice the bytes the vendor wrote, from 15.5 GB a day. Under 27,000 log records a day, from about 274,000, with no fact lost. A full scan with nothing changed under 20 ms of CPU, from 0.5 to 0.8 s. Under 50 MB read again after a restart, from up to 1.7 GB. | `sidecar-cheap-rescan`: the full scan, the heal check and the identity records ask only what changed. `sidecar-lock-events`, built and not yet landed: a session's start and end come from the kernel, so nothing is asked once a second while nothing needs it, and a pickup is counted in a histogram and stated once a burst | A scan with nothing changed: 0.45 to 0.69 s of CPU and up to 20.1 MB read, to 13 to 26 ms, 18 on average, and nothing read. The identity check of a tick: 2.0 to 4.8 ms of CPU to 0.8 to 1.5. Both by a program run by itself over the live tree on the busy host, 2026-12-24, 01:34 and 02:10. The idle, daily and restart goals are not yet read from the metrics store. The starting figures are of 2026-12-24, over 24 hours. The list and the designs are in `SIDECAR.md`. |
| `perf-daemon-views`, handed-over workspaces | A daemon left running after a deploy holds nothing for a workspace its successor serves for good that grows with the workspace's conversation. | Each holder of a workspace's state (its feed, footer, topbar, chat thread, page topics and session watcher) drops it at the one moment after which the workspace cannot be taken back; a page still attached keeps its view until it leaves. | Before, on the live system on 2026-12-24: 1,046 MB of live Go heap five hours after such a daemon started, at about 1.5% of a core, 787 MB of it allocated under the session watchers. After: to be read from the metrics store once deployed. |
| 9 Production performance, `perf-daemon-views, roster renders` | A fact that moves nothing the roster draws renders nothing, and one merge queue change costs at most one render. At 180 open and 1,500 registered workspaces: one queue change with 71 waiting merges allocates 20 times less, one workspace's status change 5 times less. | The roster renders only when something it draws changed, and a render builds only the rows that moved | One queue change: 73 renders and 1,287 MB allocated to 1 render and 6.2 MB. One status change: 17.6 MB to 2.2 MB. The after figures are from an isolated profile on 2026-12-24, taken before the last review fixes; the live figures are added after the deploy. |
| 9 Production performance, `perf-startup-and-services` | App opened to a page drawn in 1.3 s, from about 3.9 s without the person's own Emacs configuration (6.2 s with it, 2026-12-23 19:34). No more than 0.3 s extra when no daemon runs, from 1.5 to 2.5 s. The resources service reads under 1 GB a day, from 5.2. | None yet | `STARTUP-AND-SERVICES.md` |
| 9 Production performance, `perf-daemon-views, the views' shared locks` | No view resolver (footer, topbar, sidebar) reads the state database under the lock every workspace shares, and holds of 250 ms or more are on record, one record a second at most, with the function that held it and how many came before it unrecorded. | The footer and topbar bind a workspace first met, and the sidebar resolves its log sinks, before the lock, and every record a view makes under its lock is written after the release. A log sink opens with no lock another workspace's record takes. Each lock is timed and watched. | Before: 1,164 roster renders of 100 ms or more were logged in the 24 h to 2026-12-24 04:00 EST. 321 held the roster's lock 250 ms or more, 13 of them 1 s or more, the longest 2.7 s. The records carry no host load. Those holds are the render itself, so this change records them and does not shorten them; the row above does. The timing costs 86 ns and no allocation a lock, at a load average of 31. After: count `daemon.sidebar.lock_held`, `daemon.footer.lock_held` and `daemon.topbar.lock_held` once it is deployed. |
| 9 Production performance, `perf-daemon-views, restored feeds` | Decoding a workspace's recorded rows as a daemon draws them again holds up no other workspace's feed. | A feed's recorded rows are decoded before the mutex every feed shares is taken, and the restore's record says what asked for it and what the read, the decoding and the placing cost. | Restoring all 298 recorded feeds on 2026-12-24, their merges' test output still in their rows, held the shared mutex for 1.35 s of decoding and placing, and holds it for 0.59 s of placing; the feed with 737 rows, 132 ms to 44 ms, of which about 42 ms is the one INFO record written per row placed. After, live: read `place_ms` on `daemon.feed.durable` once it is deployed. |

## Measured and not done

**The CPU of children a test's program loses.** A unit whose tests exec another program
loses the CPU of the children reaped before it: 3.4% of test CPU over three days, and
0.15 to 0.5 of a core in a handful of units. Counting it was not built, since the loss
is small and the budget corrects itself from each unit's history.

**A feed restored only when somebody reads it.** The daemon draws a workspace's
recorded rows again as soon as anything names it, usually its session stating the
account it spends as. Restoring a feed only for a reader looked worth 22 to 29 MB
of 52 to 55. Nearly all of that was the output of merges' test runs, which layout
271 has since moved out of the rows, so the change was stopped before it was built.

Stored megabytes restored in three daemon lives on 2026-12-24, with that output and
without it:

| Life | All | Used | Merge queued | Nothing found that used it |
| --- | --- | --- | --- | --- |
| First | 51.8, 12.2 | 28.4, 11.0 (104 feeds) | 1.3, 0.4 (15) | 22.1, 0.9 (8) |
| Second | 54.7, 14.3 | 25.2, 11.6 (126) | 6.1, 1.5 (54) | 23.0, 1.0 (14) |
| Third | 54.0, 14.4 | 14.6, 10.9 (95) | 10.6, 2.4 (93) | 28.9, 1.1 (12) |

Feeds of workspaces that only had open children are left out: 3, 4 and 3 of them,
0.3 MB in the second life. Of the feeds a session gave birth to, those in which
nothing was then drawn held 4.4 MB in the third life, and 0.2 to 11.5 MB from one
life to the next. "Nothing found" is an upper bound: it rests on INFO
records, and a page served from memory is recorded only at DEBUG. The queue is read
as it stood that day, and the third life had run for five minutes.
| Tier moves (`test-tier-moves`) | Daemon integration tests: from 275 to 32, each naming what only it proves (`tier-moves/STAY.tsv`). Their CPU per gate: from about 400 CPU-s to under 100. The store, sidecar and e2e tests are judged the same way next. No test goes before a fault injected in the code it guards fails a named unit test. | The list and the audit of all 275. No test removed yet. | Before, 2026-12-23, mean over the new repository's gates (`zettel_test_cpu_seconds`): 405 CPU-s in the integration package's tests, 50 of them in the 32 that stay. After: not measured yet. |
| 9 Production, `perf-workspace-open` | Worktree step of a create or open: p50 under 0.1 s, p95 under 0.7 s. Create with a given name: p95 under 1 s. Open: p95 under 0.5 s. Resume: our own part under 0.25 s at 199 MB, and 0.35 s in all under 5 MB. | Nothing yet | Before, 2026-12-21 to 23, from the logs: worktree 0.9 to 6 s over 76 creates (9.1 s once); naming call 1.0 to 2.5 s; the rest of a create about 0.85 s; an ordinary resume 0.35 s under 5 MB and about 3.5 s at 199 MB. The 22 s p90 of resumed sessions is a compaction counted as the vendor's start. |
| 9 Production performance, `perf-workspace-open`: a create after its worktree | Our own part of a create once its worktree exists: p50 under 0.3 s and p95 under 0.8 s, so a create with a given name takes under 1 s at p95 on a quiet machine, the vendor's 0.5 s included. | The shim spawned beside the create's own work, one roster draw for each create and one read for the draws that wait together, a fresh session's start that no longer asks the store for open work, and node's compile cache for the shim | Before, over 48 creates from 2026-12-23 20:20 to 2026-12-24 01:20 at a load of about 40, the whole time after the worktree: p50 1.59 s, p90 3.56 s, slowest 5.35 s. After: not measured before it landed; `zettel_workspace_step_seconds` holds creates from before and after its deploy. The store's answer a fresh start no longer waits for: p50 0.03 s, p90 9.1 s, slowest 26.8 s over 44 creates at a load of 40 to 120. The compile cache, 25 alternated pairs at a load of 87 to 115: a shim's boot 0.237 to 0.207 CPU-s at p50 and 0.296 to 0.231 s of wall time at best, its p50 wall time lost in noise; loading the agent SDK 64 to 43 CPU-ms and 96 to 62 ms of wall time at p50; 24.0 MB idle both ways, for 1.24 MB of disk. |
| 9 Production performance, `perf-workspace-open` | A new or reopened workspace's worktree step for this repository: p50 under 0.1 s and p95 under 0.7 s. | A worktree made ahead of time and taken (`daemon/internal/readyworktrees`), and four checkout workers for one still made on demand | On one clone of this repository, 11 interleaved rounds at a load of 26 to 30 on 2026-12-23: `git worktree add` as before, p50 1.46 s, slowest 3.39 s. Taking a ready one, p50 0.26 s, slowest 0.49 s, and 0.10 s in the 4 least disturbed rounds. Making one with four workers, p50 0.84 s, slowest 2.86 s. In production before: 0.9 to 6 s over 76 creates to 2026-12-23, and 2.1 s at the median and 53 s at p95 over 81 creates and opens from 2026-12-25 19:57 to its landing. After: read from `zettel_workspace_step_seconds`, `taken` beside `made`, a day or more from its deploy, for each quantile: `histogram_quantile(0.95, sum by (le, worktree) (increase_pure(zettel_workspace_step_seconds_bucket{step="worktree",outcome="ok",held="none"}[7d])))` through `/zettel-metrics`' `--query`. How often a create finds one: `zettel_ready_worktrees_total`, `taken` over `taken` plus `missed`. Costs 152 MB of disk for each ready tree, two for each repository that had a worktree made in the last day. |
