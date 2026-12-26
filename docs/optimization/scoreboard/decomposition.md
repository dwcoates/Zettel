# 10. Daemon decomposition: results

## Blast radius of a commit

Workspace `daemon-decomposition`.

**Goals.** Median test packages a daemon commit reruns 34 to 9 or fewer, 90th percentile
77 to 45 or fewer, median unit-test CPU 67 to 32 CPU-s. Integration rerun by component
instead of whole on 96% of commits: half or less of it on average. No import cycle
between the 12 components. Design: `decomposition/PLAN.md`.

**Landed.** The component map, the first boundary rules, and
`decomposition/blast_radius.py`, which replays four weeks of commits in 5 s. Then steps
a to e of the plan, by 2026-12-26: the state rows, their packages, the store, the server
and the components each stopped being linked where they were not needed.

**Measured.** Baseline: 340 commits, 2026-12-23. The state rows are split from
`internal/wsm` (2026-12-26), which saves nothing by itself: 39 packages and 172 CPU-s at
the median, the CPU up because integration tests became unit tests. Merge, deploy and
rollout stopped linking the views, the prompt queue and drain (2026-12-26): 34 packages
and 133 CPU-s at the median, the mean 184.1 to 163.2, and `internal/merge` reruns on 58%
of commits instead of 78%. Every package names the rows by their own packages
(2026-12-26): 32 packages import `internal/wsm` instead of 77, 75 test packages at the
90th percentile instead of 88 and 42.8 on average instead of 48.2, with the median (34)
and the CPU (134.1 CPU-s on average) unmoved. No package but the composition imports the
store in production, each declaring the methods it calls (2026-12-26): 32 packages at
the median instead of 34, 41.0 on average instead of 43.0, 77 at the 90th percentile
instead of 75 since two packages gained tests, and 131.8 CPU-s on average instead of
134.6. The tests that still open the store cost 6.5 CPU-s a commit, 4.3 of them
`internal/merge`'s. The server links none of the packages it answers for (2026-12-26):
it reruns on 50% of commits instead of 90%, 25 packages at the median instead of 32,
37.8 on average instead of 41.0, 79 at the 90th percentile instead of 77 since the new
contracts have tests, and 116.9 CPU-s on average instead of 128.4 (median 92 instead of
107), both on the same later costs. No component links another's implementation
(2026-12-26): 15 packages at the median instead of 26, 31.3 on average instead of 38.7,
83 at the 90th percentile instead of 80 since the new contracts have tests, and 113.4
CPU-s on average instead of 121.0 (median 82 instead of 101), both on the same later
costs. Next, the workspace's rows split by subject, which are what the widest commits
edit.
