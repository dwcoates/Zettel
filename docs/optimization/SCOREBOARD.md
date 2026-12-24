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
| 3 Shared setup | Daemon integration units, CPU-seconds a gate run, from the day before 2026-12-23: boots 72 to under 15; the test binary 165 to under 50; all five units 398 to under 150. `internal/wsm` 43 to under 20. | 2026-12-23: a fresh state database is created from its generated final statements (`daemon/internal/wsm/freshschema.sql`), not by replaying 216 layout steps. 2026-12-24: the migration tests carry each distinct old file forward once, every case on its own copy (`carryforward_test.go`); every other package opens its state through `wsmtest`, which closes it with the test; the CPU sampler no longer loses a test binary's use as it exits. | CPU per fresh database, 20 creations each in one targeted run on the shared machine, unsynced writes, measured twice: 298 and 300 ms replayed, 8.4 and 9.0 ms from the statements. The whole `Open` of a new file is 8.7 and 9.1 ms, of an existing one 1.5 and 1.7 ms. A ready-made file image would save about 7 ms more, and was refused: it cannot be merged and would freeze a creation instant. The gates' own CPU is not yet read. Before the carried files, 2026-12-24: over 20 gate runs in 24 hours on the loaded shared machine, all of `internal/wsm`'s tests took 82.8 CPU-seconds a run, and 103 of the 107 tests changed 37.7. After: not measured, because test runs were on hold when it was queued; the first gates after it lands give it. |
| 9 Production performance, `perf-shim` | One idle session (shim, vendor process and helpers) under 100 MB, from about 185. A shim under 40 MB idle, and under 55 MB after a day's work. All sessions together, `avg_over_time((sum(zettel_process_footprint_bytes{process=~"shim\|shim_tools"}))[7d:5m])`: under 1.5 GB, from 3.8. | The shim's launch settings and an ASCII bundle | A shim with the agent SDK loaded, idle: 86 MB to 38 MB. After 160 turns on the mocked vendor, then idle: 160 MB to 51 MB, for 3.35 s and 3.49 s of CPU. Isolated runs on 2026-12-23, not yet read from the metrics store. |
| 6 Builds, `test-builds` | Compile, link and vet of Go per main gate: under 50 CPU-s, from 117 (average of 45 gates, 5,248 CPU-s in all). Linking in a full gate: under 20 CPU-s, from 77. A package compiled twice in one gate: never, from 42 times. A warm typecheck: under 1 CPU-s each. The host's Go build cache: never far over 64 GiB, and growing under 10 GB an hour with 60 worktrees building, from 33. | Typecheck of the webapp and the shim on TypeScript 7; the Go build cache held to its bound every hour instead of once a day; a changed lockfile links its own shared `node_modules` instead of installing a private copy | Typecheck, CPU-s, webapp: cold 23.6 to 3.8, warm 4.0 to 0.9. Shim: cold 13.0 to 2.7, warm 3.1 to 0.7. Single runs on 2026-12-23, not yet read from the metrics store. The cache had grown from 69 to 110 GB in 75 minutes that evening; its size after landing is still to be read. |
| 10 Daemon decomposition | Median test packages a daemon commit reruns 34 to 9 or fewer, 90th percentile 77 to 45 or fewer, median unit-test CPU 67 to 32 CPU-s. Integration rerun by component instead of whole on 96% of commits: half or less of it on average. No import cycle between the 12 components. Design: `decomposition/PLAN.md` | The component map, the first boundary rules, and `decomposition/blast_radius.py`, which replays four weeks of commits in 5 s | Baseline only: 340 commits, 2026-12-23 |
