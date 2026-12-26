# 10. Daemon decomposition: results

## Blast radius of a commit

Workspace `daemon-decomposition`.

**Goals.** Median test packages a daemon commit reruns 34 to 9 or fewer, 90th percentile
77 to 45 or fewer, median unit-test CPU 67 to 32 CPU-s. Integration rerun by component
instead of whole on 96% of commits: half or less of it on average. No import cycle
between the 12 components. Design: `decomposition/PLAN.md`.

**Landed.** The component map, the boundary rules, and
`decomposition/blast_radius.py`, which replays four weeks of commits, the contract's
messages included, in half a minute. Then steps a to f of the plan, by 2026-12-26: the
state rows, their packages, the store, the server and the components each stopped being
linked where they were not needed, and the packages many tests share kept only what
their users need. What each step saved is in the plan, section 4.

The merge queue was designed in parts and simulated, and not divided: the best part saves
1.0 of the 70.5 CPU-seconds a commit reruns, all eight together 2.1. One that also takes
the real store from the other tests saves 3.4, but its log records would lose their
history and about 600 tests would need a fake.

**Measured.** Replayed, not read from gates:

| | 2026-12-23 | 2026-12-26, steps a to g | Goal |
| --- | --- | --- | --- |
| Test packages a commit reruns, median | 34 | 15 | 9 |
| The same, 90th percentile | 77 | 64 | 45 |
| Unit CPU-seconds a commit reruns, median | 67 by the old count | 47, 84 by the old count | 32 by the old count |
| Commits that rerun the integration suite whole | 96% | 96% | half its CPU or less |

- The replay counted a package's CPU too high until 2026-12-26: it added up the means of
  chunks from runs cut into different numbers of them. Counted one run at a time, over the
  same 452 commits, the median is 47 and not 84, and the mean 70.5 and not 110.4.
- The CPU is higher than at the start, 84 from 67 by the old count, because integration
  tests became unit tests.
- By the old count the steps before g each lowered the mean, replayed over the same commits
  at the same costs: d from 128 to 117, e from 121 to 113, f from 113 to 111. Step g moved
  no code, so its before and after are one: 15 and 64 packages, 47 and 70.5 CPU-seconds.
- `internal/merge` (20 CPU-seconds a commit) and `internal/wsm` (18) are more than half of
  the mean. Only 4.2 and 4.6 of that are landings that edit the package and nothing it links,
  so a cheaper run of their tests lowers them more than a cut through either.
- The tests of `internal/merge` open the real store, which costs 3.3 CPU-seconds a commit.
- Step f, over 451 commits: the 90th percentile 83 to 64, the mean 31.8 to 27.3, the median
  still 15. With the contract's messages counted, 88 to 69, 36.4 to 31.0 and 23 to 21.
- Splitting the workspace's rows further by subject was simulated and saves nothing.
  Splitting the logger would save about 3.6 test packages a commit, and waits for the
  owner (`OWNER-TODO.md`).
