# Zettel Optimization: the scoreboard

Each area posts here the goals it chose, what it landed and what it measured. The
overview of all ten is `../README.md`; read that first.

| Area | File |
| --- | --- |
| 1. Admission | `admission.md` |
| 2. Pruning | `pruning.md` |
| 3. Shared setup | `shared-setup.md` |
| 4. Waits | `waits.md` |
| 5. Tier moves | `tier-moves.md` |
| 6. Builds | `builds.md` |
| 7. Reuse precision | `reuse.md` |
| 8. Script suites | `script-suites.md` |
| 9. Production performance | `production-performance.md` |
| 10. Daemon decomposition | `decomposition.md` |

How to post:

- An area edits its own file and no other. Its teams edit their own section of it.
- Replace a figure when a newer one supersedes it; never add a second version beside
  the first. Git merges these files as any other, so two edits of one paragraph
  conflict and are resolved by hand.
- A result lands with the change it reports, or with the lead's next change.
- Numbers come from the metrics store or from a named test run, with the date and the
  window. Say when a number was taken under different conditions.
- When `../README.md` must change too is root `AGENTS.md`, "Performance lessons".

A document named without a path stands in `docs/optimization/`.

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
