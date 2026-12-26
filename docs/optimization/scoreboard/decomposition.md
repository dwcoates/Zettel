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

**Measured.** Replayed, not read from gates:

| | 2026-12-23 | 2026-12-26, steps a to f | Goal |
| --- | --- | --- | --- |
| Test packages a commit reruns, median | 34 | 15 | 9 |
| The same, 90th percentile | 77 | 64 | 45 |
| Unit CPU-seconds a commit reruns, median | 67 | 79 | 32 |
| Commits that rerun the integration suite whole | 96% | 96% | half its CPU or less |

- The CPU is higher than at the start because integration tests became unit tests. Three
  fifths of it is `internal/merge` and `internal/wsm`. Each step lowered the mean when
  its two layouts were replayed over the same commits at the same costs: d from 128 to
  117, e from 121 to 113, f from 113 to 111.
- The last step, over the same 451 commits: the 90th percentile 83 to 64, the mean 31.8
  to 27.3, the median still 15. With the contract's messages counted, 88 to 70, 36.4 to
  31.6 and 23 to 22. CPU 113.3 to 110.9 CPU-s on average, or 121.8 to 120.1 with the
  messages.
- Splitting the workspace's rows further by subject was simulated and saves nothing.
  Splitting the logger would save about 3.6 test packages a commit, and waits for the
  owner (`OWNER-TODO.md`).
