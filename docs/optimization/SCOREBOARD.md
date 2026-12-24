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
| `func Test` in `daemon/integration` | 887 |
| Test and step functions in `e2e` | 464 |
| Webapp test files and cases | 687 and 13,272 |
| Shim test files and cases | 215 and 7,365 |
| ERT tests | 10,508 |
| Shell harnesses, files and lines | 59 and 20,529 |

Production, one day's average on 2026-12-23. Cores: daemon 0.66, tools run by the
daemon 0.86, tools run by shims 0.41, shims 0.08, sidecar 0.03, Emacs 0.02.
Memory: shims 7.3 GB, shim tools 5.2 GB, web content 5.0 GB, daemon tools 5.0 GB,
Emacs 2.1 GB, daemon 2.0 GB, store 0.9 GB.

## Goals and results

| Area | Goals the lead chose | Landed | Measured before and after |
| --- | --- | --- | --- |
| 3 Shared setup | Daemon integration units, CPU-seconds a gate run, from the day before 2026-12-23: boots 72 to under 15; the test binary 165 to under 50; all five units 398 to under 150. `internal/wsm` 43 to under 20. | 2026-12-23: a fresh state database is created from its generated final statements (`daemon/internal/wsm/freshschema.sql`), not by replaying 216 layout steps. | CPU per fresh database, 20 creations each in one targeted run on the shared machine, unsynced writes, measured twice: 298 and 300 ms replayed, 8.4 and 9.0 ms from the statements. The whole `Open` of a new file is 8.7 and 9.1 ms, of an existing one 1.5 and 1.7 ms. A ready-made file image would save about 7 ms more, and was refused: it cannot be merged and would freeze a creation instant. The gates' own CPU is not yet read. |
| 3 Shared setup | Daemon integration units, CPU-seconds a gate run, from the day before 2026-12-23: boots 72 to under 15; the test binary 165 to under 50; all five units 398 to under 150. `internal/wsm` 43 to under 20. | 2026-12-23: a fresh state database is created from its generated final statements (`daemon/internal/wsm/freshschema.sql`), not by replaying 216 layout steps. 2026-12-24: the migration tests carry each distinct old file forward once, every case on its own copy (`carryforward_test.go`); every other package opens its state through `wsmtest`, which closes it with the test; the CPU sampler no longer loses a test binary's use as it exits. | CPU per fresh database, 20 creations each in one targeted run on the shared machine, unsynced writes, measured twice: 298 and 300 ms replayed, 8.4 and 9.0 ms from the statements. The whole `Open` of a new file is 8.7 and 9.1 ms, of an existing one 1.5 and 1.7 ms. A ready-made file image would save about 7 ms more, and was refused: it cannot be merged and would freeze a creation instant. The gates' own CPU is not yet read. Before the carried files, 2026-12-24: over 20 gate runs in 24 hours on the loaded shared machine, all of `internal/wsm`'s tests took 82.8 CPU-seconds a run, and 103 of the 107 tests changed 37.7. After: not measured, because test runs were on hold when it was queued; the first gates after it lands give it. |
| 1. Admission (`test-admission`) | See "Admission" below | The planner's estimates and the seats it plans on | Simulated: a gate that reruns the daemon side, 199s to 121s of unit time at 8 seats. No gate with the governor off had run when this was written |
| 9 Production performance, `perf-shim` | One idle session (shim, vendor process and helpers) under 100 MB, from about 185. A shim under 40 MB idle, and under 55 MB after a day's work. All sessions together, `avg_over_time((sum(zettel_process_footprint_bytes{process=~"shim\|shim_tools"}))[7d:5m])`: under 1.5 GB, from 3.8. | The shim's launch settings and an ASCII bundle | A shim with the agent SDK loaded, idle: 86 MB to 38 MB. After 160 turns on the mocked vendor, then idle: 160 MB to 51 MB, for 3.35 s and 3.49 s of CPU. Isolated runs on 2026-12-23, not yet read from the metrics store. |
| 6 Builds, `test-builds` | Compile, link and vet of Go per main gate: under 50 CPU-s, from 117 (average of 45 gates, 5,248 CPU-s in all). Linking in a full gate: under 20 CPU-s, from 77. A package compiled twice in one gate: never, from 42 times. A warm typecheck: under 1 CPU-s each. The host's Go build cache: never far over 64 GiB, and growing under 10 GB an hour with 60 worktrees building, from 33. | Typecheck of the webapp and the shim on TypeScript 7; the Go build cache trimmed as it grows, checked every minute, instead of once a day; Go compiled without the debug information every link dropped; a changed lockfile links its own shared `node_modules` instead of installing a private copy; all 18 Go modules build in one workspace, so a shared package compiles once; calls between daemons, and every unary call of the generated clients, go through one shared client instead of one per rpc; the compiler, linker and vet collect garbage less often in a run's build units | Typecheck, CPU-s, webapp: cold 23.6 to 3.8, warm 4.0 to 0.9. Shim: cold 13.0 to 2.7, warm 3.1 to 0.7. Single runs on 2026-12-23, not yet read from the metrics store. The cache had grown from 69 to 110 GB in 75 minutes that evening; its size after landing is still to be read. Compiling all 18 Go modules into an empty cache: 320 to 242 CPU-s, and 3.4 to 2.5 GB written. Compiling and linking every daemon test binary into an empty cache without debug information: 311 to 276 CPU-s, and 1,957 to 1,446 MB written. One compile without debug information, three alternating runs on a loaded host, 2026-12-24: the generated `zettel.v1` client 78.5 to 38.0 MB and 6.7 to 3.8 CPU-s; `daemon/internal/server` 88.7 to 41 MB and 9.1 to 5.7 CPU-s (single runs, 2026-12-23). The `zettel` command: 79.1 to 72.1 MB. Compiling and linking five of the heaviest daemon test binaries under the runner's pins, means of three alternating runs, 2026-12-24: 59.6 to 51.8 CPU-s. |
| 9 Production performance, `perf-workspace-open`: truthful timings | An open in 1 s at p95 and a create in 0.5 s, each step of either readable from the store. This change moves no time; it says where the time went | `session_start`'s phase `compaction` and cause `compacted`; `zettel_workspace_step_seconds`, one observation per step of a create or open and one for the total they add up to | The same 36 resumes of the 7 days to 2026-12-23 20:35, 4 of which compacted. `vendor` for `resume`, p90: 22.3 s before; at most 3.6 s with those 4 summaries (18.2 to 25.4 s each, from their log records) taken out as the new phase does, leaving 2.8 to 3.1 s in each; the daemon's own reads around the call, which leave `vendor` too, were not stored apart before. `total` for `resume`, p90: 22.3 s before; 6.6 s after, only because the 4 that compacted now count under the cause `compacted`; no start got faster. Steps of a create or open: none stored before; read `zettel_workspace_step_seconds` from this change's deploy on |
| 9 Production performance, `perf-shim` | One idle session (shim, vendor process and helpers) under 100 MB, from about 185. A shim under 40 MB idle, and under 55 MB after a day's work. All sessions together, `avg_over_time((sum(zettel_process_footprint_bytes{process=~"shim\|shim_tools"}))[7d:5m])`: under 1.5 GB, from 3.8. | The shim's launch settings and an ASCII bundle; the shim holds its own locks; the vendor holder reuses its buffers | A shim with the agent SDK loaded, idle: 86 MB to 38 MB. After 160 turns on the mocked vendor, then idle: 160 MB to 51 MB, for 3.35 s and 3.49 s of CPU. Two `shim-lock` processes a session (3 MB each) to none. A `vendor-holder` after 5,000 messages: 8.6 MB to 3.9 MB. Isolated runs on 2026-12-23, not yet read from the metrics store. The vendor process, 65 to 126 MB live, is the vendor's own heap: no runtime setting or launch flag tried lowered it. |
| 6 Builds, `test-builds` | Compile, link and vet of Go per main gate: under 50 CPU-s, from 117 (average of 45 gates, 5,248 CPU-s in all). Linking in a full gate: under 20 CPU-s, from 77. A package compiled twice in one gate: never, from 42 times. A warm typecheck: under 1 CPU-s each. The host's Go build cache: never far over 64 GiB, and growing under 10 GB an hour with 60 worktrees building, from 33. | Typecheck of the webapp and the shim on TypeScript 7; the Go build cache held to its bound every hour instead of once a day; a changed lockfile links its own shared `node_modules` instead of installing a private copy | Typecheck, CPU-s, webapp: cold 23.6 to 3.8, warm 4.0 to 0.9. Shim: cold 13.0 to 2.7, warm 3.1 to 0.7. Single runs on 2026-12-23, not yet read from the metrics store. The cache had grown from 69 to 110 GB in 75 minutes that evening; its size after landing is still to be read. |
| 10 Daemon decomposition | Median test packages a daemon commit reruns 34 to 9 or fewer, 90th percentile 77 to 45 or fewer, median unit-test CPU 67 to 32 CPU-s. Integration rerun by component instead of whole on 96% of commits: half or less of it on average. No import cycle between the 12 components. Design: `decomposition/PLAN.md` | The component map, the first boundary rules, and `decomposition/blast_radius.py`, which replays four weeks of commits in 5 s | Baseline only: 340 commits, 2026-12-23 |
| 9 Production performance, `perf-merge-and-tools` | Halve the time a landing spends outside its tests. The merge queue's status read under 0.02 s p50 and 0.05 s p95. No git process started twice for the same answer. | Nothing yet | Baseline and ranked list in `MERGE-AND-TOOLS.md`. Steps outside tests, 2 days to 2026-12-24, 27 landings: rebasing 1,086 s, deploying 911 s, committing 465 s, awaiting a free worktree 230 s. Status read 0.043 s p50, 0.435 s p95. |
| 9, drawing the feed (`perf-webapp-feed`) | A tenth as many page stalls, none over 0.25 s from the feed; feed drawing on unshown pages a twentieth; one push of a long response under 4 ms; every stall over 0.1 s names its cause. See `WEBAPP-FEED.md` | Nothing yet | Before, three days to 2026-12-23: 335 stalls, 151 s blocked, 11.4 s at worst; feed drawing 227 s, 186 s of it unshown, 4.7 ms a push |
| 9 Production performance, `perf-webapp-feed` | A tenth as many page stalls, none over 0.25 s from the feed; feed drawing on unshown pages a twentieth; one push of a long response under 4 ms; every stall over 0.1 s names its cause. See `WEBAPP-FEED.md` | A composer edit that does not move the highlighted branch touches no row and writes no INFO record. A push of a growing tree draws only what it changed. Only the mentions whose targets moved are linked again. A page stall says what blocked the page | Before, three days to 2026-12-23: 335 stalls, 151 s blocked, 11.4 s at worst; feed drawing 227 s, 186 s of it unshown, 4.7 ms a push; 102,073 composer pushes in 7 days. In headless WebKit, one run each: a push of a 78-branch tree 12.1 ms to 2.2, a push of mention targets 740 to 900 ms to 1 to 7. After, on the live system: not read yet |
| 9 Production, `perf-workspace-open` | Worktree step of a create or open: p50 under 0.1 s, p95 under 0.7 s. Create with a given name: p95 under 1 s. Open: p95 under 0.5 s. Resume: our own part under 0.25 s at 199 MB, and 0.35 s in all under 5 MB. | Nothing yet | Before, 2026-12-21 to 23, from the logs: worktree 0.9 to 6 s over 76 creates (9.1 s once); naming call 1.0 to 2.5 s; the rest of a create about 0.85 s; an ordinary resume 0.35 s under 5 MB and about 3.5 s at 199 MB. The 22 s p90 of resumed sessions is a compaction counted as the vendor's start. |
| 9 Production, `perf-workspace-open` | Worktree step of a create or open: p50 under 0.1 s, p95 under 0.7 s. Create with a given name: p95 under 1 s. Open: p95 under 0.5 s. Resume: our own part under 0.25 s at 199 MB, and 0.35 s in all under 5 MB. | Nothing yet | Before, 2026-12-21 to 23, from the logs: worktree 0.9 to 6 s over 76 creates (9.1 s once); naming call 1.0 to 2.5 s; the rest of a create about 0.85 s; an ordinary resume 0.35 s under 5 MB and about 3.5 s at 199 MB. The 22 s p90 of resumed sessions is a compaction counted as the vendor's start. Not worth doing: turning off the thinking in a compaction's summary saved 3.6 to 6.1 s on five short conversations and nothing on a long one, but a blind reading of the six pairs preferred the summary with thinking in five and the one without in none (`short-chats-skip-summary`, 2026-12-24, one run each). |
| 9, prompt path (`perf-prompt-path`) | Echo p95 0.03 s from the send command; held prompt drawn p95 0.03 s; classifier verdict p50 0.8 s; `SubmitPrompt` p95 0.05 s; first output, shim to drawn, p95 0.05 s | Nothing yet | Before: echo p95 0.22 s (14 days), `SubmitPrompt` p95 0.41 s (7 days). The rest is in `PROMPT-PATH.md` |
| Pruning (Go), `test-pruning` | Every Go unit package measured, and every proposed removal read by an Opus agent. A third of the unit test lines gone in every module, about 200,000 in the daemon. `internal/wsm` at half its gate CPU. No fault or line that was caught or reached before is lost: each caught fault is shown caught by a kept test alone, and a sample of packages is measured again after. The ranked list is in `PRUNING.md` | Nothing yet. The old measure's verdicts were unsafe to act on, so it was rebuilt first | First package, `heldingress`: 13 of 40 tests proposed, 301 of 932 lines. None removed yet |
| 9 Production performance, `perf-daemon-views` | The daemon group's mean footprint over 7 days, `avg_over_time((sum(zettel_process_footprint_bytes{process="daemon"}))[7d:5m])`, under 0.20 GB, from 0.66. A daemon left behind by a deploy: under 100 MB of heap once its workspaces have moved, from 1,046. One change of the merge queue: at most one roster render, from one for each waiting merge. Allocation while working under 3 MB/s, from 15 to 100 on 2026-12-24, and under 0.2 MB/s while idle, from 0.35. | No compression on the services the daemon serves | Before: 4% of all the serving daemon allocated and 36 of its 347 MB of live heap were gzip writers (one live profile, 2026-12-24). After: none by construction. The footprint is to be read once deployed. |
| Production performance, `perf-workspace-open` | The shim's own part of a resume under 0.25 s at 199 MB, and no 0.5 s step while an MCP server connects | `faster-resume-reads`, 2026-12-23: a start reads a transcript's end and scans its bytes once, and MCP settling polls from 25 ms | Transcript steps (facts, repair, title) timed alone, before then after, three alternating runs each, on a host at load 26 to 28: 199 MB with 100 MB of subagents 2.3 to 5.7 s (2.4 to 2.8 CPU-s) before, 0.14 to 0.15 s (0.16 to 0.17 CPU-s) after; 5 MB 53 to 267 ms (0.06 to 0.09 CPU-s) before, 5 to 6 ms (0.01 CPU-s) after. Settling: 19 of 20 waits took one 0.5 s poll before; 0.025 s is the least now. Live starts after the landing are still to be read from the `session started` record |

## Admission

What decides how many units run at once with the governor off: the shared seats.
The pool holds 11 (70% of 16 cores) and the governor withholds 3, so 8 are open,
one per two cores. A unit starts only when the planner's highest-priority ready
unit fits.

How the numbers were taken, 2026-12-23. "Recorded" is the log of a real gate,
all of them with the governor on, because none had run with it off. "Simulated"
is the planner's own schedule over the host's timing history, with the walls of
recorded gates put in for the units whose estimates were wrong. It leaves out how
much units slow each other down, so read it for the difference between two plans.

The ranked list, by wall time in one gate:

| Rank | What costs the time | Size | Whose | State |
| --- | --- | --- | --- | --- |
| 1 | A gate that reruns the daemon side waits on one chain: `daemon:build` (73 to 95s), then `internal/wsm` as a single 103s chunk. The planner never split it, because it took overlapped tests as serial: integration chunks were planned at 153s and took 24s | 78s of 199s, simulated | test-admission | In this change |
| 2 | No unit runs: planning before the first unit, and recording after the last | 60 to 80s in a full main gate, 20 to 27s more in its rule-suite run, recorded | test-reuse (about 55s of it), test-admission | test-reuse has the profile |
| 3 | A full gate at 8 seats is bound by the seats: 1,720 seat-seconds of units take 215s however they are ordered, using about 7.5 of 16 cores | 54s at 11 seats, simulated | The owner | OWNER-TODO.md |
| 4 | Every daemon test waits for the whole module build, not for its own binary | Up to 85s of the chain in 1 | test-admission with test-builds | Next |
| 5 | The gate runs the runner twice, for the rule suites and for the rest, so it plans twice | About 13s, recorded | test-admission | After 2 |
| 6 | Units that hold a seat and mostly wait: `bounce-harness`, `runtime-harness`, `persistentwifi` | About 50 seat-seconds, 6s of wall | script-suites, test-pruning | Handed over, with the means of 165 gate logs |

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
