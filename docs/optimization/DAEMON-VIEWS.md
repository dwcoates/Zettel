# The daemon's own cost: views, server, logger, metrics

Team lead: `perf-daemon-views`, under `production-performance`. Files:
`daemon/internal/resolve` except `feed` (`perf-webapp-feed`'s), and
`daemon/internal/{server,dlog,runtimemetrics}`. The goal and its figures are the
team's row in `SCOREBOARD.md`.

Every figure below was read on 2026-12-24 unless it says otherwise.

## Landed

| Branch | What it does | Before |
| --- | --- | --- |
| `topbar-records-no-gzip` | Local answers are not compressed, and a topbar strip is recorded only when its standing changes | one 90 s profile |
| `release-handed-over-views` | An older daemon drops all it holds for a workspace its successor serves | 1,046 MB of live heap in an older daemon |
| `roster-renders-on-change` | The sidebar is rendered only when something it draws changed | 1,164 logged renders in 24 h, 321 of them 250 ms or more |
| `view-locks-watched`, with `feed-restored-when-read` | The footer, sidebar, topbar and logger read the state database under no shared lock, and long holds are recorded. A feed's recorded rows are decoded off the shared mutex | the holds were not recorded; 1.35 s under the feed's mutex over 298 feeds, 0.59 s after |

`feed-restored-when-read` also cut the test output a merge run's row carries. That
part is not landed: layout 271 (`tests-output-on-demand`) moved the output out of
the rows, so there is nothing left in them to cut.

## Written, not yet landed

| Branch | What it does | Before |
| --- | --- | --- |
| `followed-link-serving-daemon` | A call for a workspace handed on goes to the daemon its serving row names | not a cost, a fault |

## Next, in order

1. **The topbar's reads at a start.** When first told of a workspace it makes
   three single reads: its selections, its login's model catalog and its context
   usage. With about 350 workspaces that is about 1,050 reads, an estimate from
   the code. The catalog is one per LOGIN, yet it is read and decoded once per
   workspace, and each workspace keeps a copy.
   - Plan: one catalog held per login, and the other two read for many
     workspaces at once, through the seam `daemon-serves-sooner` adds.
   - After that branch deploys, `daemon.cmd.start_steps` says what these reads
     cost. Built only if the figure pays for it, but the copies go either way.
   - The feed's opening page is read the same way: `perf-webapp-feed`'s.
2. **The merge queue's tabs**, about 35 MB of live heap in the profile. Much of
   it was the test output since moved out of the rows, so it is measured again.
3. **Open faults** are read once per page's view of the host, 10% of the
   daemon's processor time in the profile. After `open-faults-index` lands.

## Measured and not worth doing

- Restoring a feed only when it is read: about 1 MB without the test output.
- Moving a session's facts off the feed's state: 4.4 MB.
- Goroutine stacks: 8 MB.
- `ClientLog` at its normal rate, and the footer's `previous_text`.
