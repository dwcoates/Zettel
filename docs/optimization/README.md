# Zettel Optimization: the overview

Read this first. The program began on 2026-12-23 to make Zettel's tests much cheaper and
its running code faster. This page is as of 2026-12-26, 12:30, and area 8 as of 16:51.
Results in full are under `scoreboard/`, one file for each area; the plan and the
owner's rulings are in `PLAN.md`. When to read and to update this page is root
`AGENTS.md`, "Performance lessons".

## The whole result

**A merge's tests cost far less.** Most of the fall came on 2026-12-26, so the figures
rest on hours, not days.

| The merge queue's test runs | Before | After |
| --- | --- | --- |
| A nearly full gate, about 1,000 units | 2,101 to 2,171 CPU-s, 355 to 373 s (3 gates, 12-25) | 896 to 1,178 CPU-s, 151 to 231 s (3 gates, 12-26) |
| Main gate, median | 1,373 CPU-s, 259 s (29 gates, 12-23 12:00 to 12-24 05:00) | 263 CPU-s, 42 s (36 gates, 12-26 05:00 to 12:20) |
| All gate runs, for each branch landed | 1,691 CPU-s, 337 s (44 branches) | 469 CPU-s, 85 s (107 branches) |

- The first row is the fairest, because its gates are of like size: about half the CPU
  and half the time.
- The other two also hold what no area did. Since 2026-12-25 several merges share one
  gate, and the last morning's branches were other work than those before. How much each
  adds is not measured.
- The baseline, the old repository's median gate over 30 days, was 954 CPU-s.

**The product is faster in places, and most goals are not met.** Of 60 production goals
judged on 2026-12-26, 7 were met, 39 were not, and 14 were too early to say.

| Live | Before | After | Goal |
| --- | --- | --- | --- |
| Switch to a page seen before, p95 | 0.45 s | 0.17 s | 0.10 s |
| First switch to a page, p95 | 0.98 s | 0.63 s, or 0.33 s with a spare page (68 switches) | 0.30 s |
| Prompt sent to prompt drawn, p95 | 0.22 s | 0.135 s (26 prompts) | 0.03 s |
| Editor stalls an hour | 78 | 27 | 0.9 |
| Conversation database | 5.30 GB | 2.83 GB | 1.2 GB |
| One idle session | 163 MB | 136 MB | 100 MB |
| **All web pages together** | 1.58 GB | **3.01 GB, higher** (2 hours, 5 page reloads) | 0.7 GB |
| **Opening a workspace, p95** | 7.2 s (15 opens) | **27 s, higher** | 0.5 s |

**Never add these together**, because each pair counts some of the same saving:

- tier moves and shared setup, on the daemon's integration tests
- reuse (fewer files rerun) and script suites (a cheaper file)
- admission's shorter gates and every area that cut CPU

## The ten areas

1. **Admission.** Goal: the tests use all the cores they may. A fixed core budget and
   better estimates replaced seats. The daemon's build unit went from 169 to 50 s.
   Met in the one large gate with 12 cores since the fixes: 4% of it ran under half the
   budget, where the goal is 10%. Its tests used 10.4 cores. `scoreboard/admission.md`
2. **Pruning.** Goal: a third of the unit test lines gone, with no fault left uncaught.
   A tool injects faults and proposes the tests that add nothing. One package was done:
   128 of 666 tests, 2,622 lines. Missed: nearly all of about 200,000 lines. `PRUNING.md`
3. **Shared setup.** Goal: no test pays again for the same setup. A fresh database costs
   8.4 ms of CPU, from 298, and `internal/wsm` 34 CPU-s a gate, from 108. Missed: 20 for
   `internal/wsm`, and 20 for the integration units, which take 23 to 27. `SHARED-SETUP.md`
4. **Waits.** Goal: no test waits for a clock. All Go tests share one that they drive.
   Waiting in the listed tests went from 46.9 to about 0.35 s. Missed: a vendor line stored
   within 0.05 s. It takes 0.09, from 0.52, and the vendor itself writes late. `WAITS.md`
5. **Tier moves.** Goal: a test starts real programs only if nothing cheaper proves the
   same. Unit tests that catch the same faults replaced the rest. Daemon integration tests
   went from 274 to 33 and 386 to 35 CPU-s, e2e steps from 59 to 6 and 68 to 6 CPU-s. Every
   count goal was reached. `tier-moves/README.md`
6. **Builds.** Goal: Go builds and vets under 50 CPU-s a gate. Modules build in one
   workspace, and typechecks use a faster compiler (webapp 11.6 to 4.3 CPU-s, shim 5.2 to
   1.9). Missed by far: Go takes 322 CPU-s in a full gate, from 389. `scoreboard/builds.md`
7. **Reuse.** Goal: a landing reruns 300 CPU-s of tests on average. Each test is keyed on
   what it reads. Replayed, not read from gates: 883 to 709 CPU-s, then test files rerun
   23.0 to 11.7%. About 332 is estimated with the tier moves, so it is missed narrowly.
   `scoreboard/reuse.md`, `DEPENDENCY-BLOAT.md`
8. **Script suites.** Goal: 70% off the Elisp, TypeScript and shell suites. Their files
   share processes, browsers and fixtures. CPU-s a gate, three days to 12-24 against the
   afternoon of 12-26: all of it 412 to 147, down 64%, so missed on this reading. Elisp 93
   to 20, webapp 63 to 41, shim 80 to 18, shell 104 to 35. Part is area 7's.
   `scoreboard/script-suites.md`, `SCRIPT-SUITES.md`
9. **Production performance.** Goal: a faster, lighter product, by 14 teams. Beside the
   table above: page stalls fell from 15.1 to 0.7 per 1,000 feed updates, and a landing's
   work outside its tests from 100 to 41 s a branch, partly by batching. `PRODUCTION-PERFORMANCE.md`,
   and every verdict in `scoreboard/production-performance.md`
10. **Daemon decomposition.** Goal: a commit reruns 9 test packages at the median and 45
    at the 90th percentile. Components stopped linking each other's code, and shared
    packages carry less. Replayed, not read from gates: median 34 to 15, 90th percentile 77
    to 64. Missed: both. `decomposition/PLAN.md`

## Tried or measured, and dropped

Read the document before trying one again. Each holds more, under "Not worth doing".

- Starting a test once its own binary is linked: 0.0 s gained at the median. `scoreboard/admission.md`
- Letting narrow units overtake a wide one: 10 s longer, simulated. `scoreboard/admission.md`
- Finding redundant webapp or Elisp tests by faults: costs more than it saves. `SCRIPT-SUITES.md`
- One database for many cases: gives up isolation for 2.4 ms. `/zettel-tests`
- `testing/synctest`: needs a newer Go, and cannot cover every test. `WAITS.md`
- Grouped test binaries, or a newer Go: at best 4%, or slower. `scoreboard/builds.md`
- Removing protobuf to rerun less: at most 5%. `DEPENDENCY-BLOAT.md`
- Dividing `internal/merge` into parts: designed and simulated. Of the 70.5 CPU-s a commit
  reruns, the best part saves 1.0 and all eight 2.1, or 3.4 if its deploy checks also take
  the real database from the other tests, at the price of their logs' history. `decomposition/PLAN.md`
- Taking hidden pages out of their window: 36 MB a page, but it stops the editor for up to
  254 ms. `HIDDEN-PAGES.md`
- Restoring a feed only when it is read: about 1 MB. `DAEMON-VIEWS.md`
- Compacting without thinking: faster, but worse summaries. `scoreboard/production-performance.md`
- An idle session under 100 MB by our own changes: the vendor's process and helpers hold 81. `SESSION.md`

## Still open, and what to read again

- Open: web page memory, opening a workspace, the daemon's build in a gate, the tests of
  `internal/merge`, and the questions in `OWNER-TODO.md`.
- After some ordinary days, through `/zettel-metrics`: the gates above, the suites of area
  8, the Go builds, and what areas 7 and 10 save in real gates.
- The 14 goals judged too early, the spare page, and opening a workspace now that
  worktrees are made ahead of time (since 2026-12-26 10:57). `AREA9-REMAINING.md` names the
  figure to read for each.
- The conversation database after its next rewrite, about 2026-12-29: about 2.0 GB expected.
