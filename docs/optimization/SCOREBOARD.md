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
| 9 Production performance, `perf-shim` | One idle session (shim, vendor process and helpers) under 100 MB, from about 185. A shim under 40 MB idle, and under 55 MB after a day's work. All sessions together, `avg_over_time((sum(zettel_process_footprint_bytes{process=~"shim\|shim_tools"}))[7d:5m])`: under 1.5 GB, from 3.8. | The shim's launch settings and an ASCII bundle | A shim with the agent SDK loaded, idle: 86 MB to 38 MB. After 160 turns on the mocked vendor, then idle: 160 MB to 51 MB, for 3.35 s and 3.49 s of CPU. Isolated runs on 2026-12-23, not yet read from the metrics store. |
| 9 Production performance, `perf-merge-and-tools` | Halve the time a landing spends outside its tests. The merge queue's status read under 0.02 s p50 and 0.05 s p95. No git process started twice for the same answer. | Nothing yet | Baseline and ranked list in `MERGE-AND-TOOLS.md`. Steps outside tests, 2 days to 2026-12-24, 27 landings: rebasing 1,086 s, deploying 911 s, committing 465 s, awaiting a free worktree 230 s. Status read 0.043 s p50, 0.435 s p95. |
