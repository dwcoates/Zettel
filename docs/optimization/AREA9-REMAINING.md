# Area 9: what is left, and in which order

Kept by `production-performance`. "Landed" is judged by commit subject on master,
because batch landings rebase commits. At most two workspaces of the area work at
one time. The owner of a branch lands it: it is enabled and prompted, and no new
workspace is made for work one already covers. An owner carries related branches in
with its own.

## Working now, since 2026-12-25

| Owner | Carries as well |
| --- | --- |
| `app-open-timing`, queued 2026-12-25 | `perf-startup-and-services`, `sweeps-keep-their-day` |
| `slack-reaction-workspace-missing`, queued 2026-12-26 | nothing |
| `store-fewer-checkpoints`, queued 2026-12-25 | `store-ledger-numbers`, and these documents |
| `unanswered-keep-alives`, queued 2026-12-25 | nothing |
| `last-daemon-proof`, queued 2026-12-26 | nothing |
| `refused-prompt-keeps-retry`, queued 2026-12-26 | nothing |
| `handover-edges`, queued 2026-12-26 | nothing |
| `held-prompt-references`, queued 2026-12-26 | nothing |
| `shim-idle-leaks`, queued 2026-12-26 | nothing |
| `feed-page-tail-first`, begun 2026-12-26 | `perf-webapp-memory`, `perf-switching` |
| `sidecar-drained-stays-dropped`, then `sidecar-run-endings`, queued 2026-12-26 | nothing |

## Free to start

Nothing. An agent may prompt three workspaces an hour that are not its own children.

## Waiting for a merge

| Work | Waits for |
| --- | --- |
| `view-locks-watched`, with `feed-restored-when-read` and `perf-daemon-views` | `release-handed-over-views`, `roster-renders-on-change` |
| `registry-follow-revision`, with `followed-link-serving-daemon` | `state-reads-own-connections`, `roster-renders-on-change`. Layout step 269 is taken on master |
| `state-database-compaction` | `state-reads-own-connections` |
| The sidecar's shutdown, below, for `perf-sidecar` | `sidecar-run-endings` |
| `slack-reaction-workspace-missing`: three faults its review found, then its landing | `held-prompt-references` |
| `store-file-rewrite` | the deploy of `store-fewer-checkpoints` |
| `store-live-fragments` | that deploy, and `store-outage-feed-recovery` (`test-tier-moves`) |

`perf-switching` is ready at 12f273c976, reviewed and tested on 2026-12-25. Its bench, p50
and p95: a first switch from 461 and 535 ms to 321 and 419, a repeated one from 52 and 72 to
33 and 50. Building descriptors on first use was dropped, because it only moved the work.
Whoever merges it into `feed-page-tail-first` keeps its check that a line stands in
`webapp/src/feed/bubble-more.ts`: without it the saving is lost and no test fails, so that
landing adds the test.

To close, once nothing of the branch is missing from master:

- `feed-release-workspace` after `release-handed-over-views` and `land-uncaught-errors`.
- `sweeps-keep-their-day` after `app-open-timing`.
- `short-chats-skip-summary` after `name-from-ready-process`.
- `land-session-lighter` after `land-lock-helper-errors`, which holds all its commits.

Tell `perf-switching` that no pause of
test runs stands any more.

`land-state-split` (`daemon-decomposition`, queued 2026-12-26) moves the row types of
`daemon/internal/wsm` into `daemon/internal/state`. A branch that edits `internal/wsm` and
lands after it conflicts. Its owner does not resolve that by hand: it runs the command in the
split commit's message, also in section 4 of `docs/optimization/decomposition/PLAN.md`, which
makes the same split on the branch. Say so in the prompt of each such branch.

`unit-verdict-after-its-output` belongs to `test-admission`.

The sidecar's shutdown, found by `test-reuse` in a merge gate on 2026-12-26 and read from the source, not reproduced. After the shutdown signal
the sidecar can start another call to the store: `Run`'s select picks at random between the
signal and work that is due, and the later steps of an interrupted pass still run. Each such
call adds 250 ms, and `TestASignalDuringAnUnansweredWriteLeavesTheCursorAtTheLastAck` hangs on
it. No step may begin once the shutdown is signalled. The test: signal while a write is wedged
with a poll already due, and assert that the store was asked once and `Run` returned.

## Planned, not begun

- Store and sidecar: compressed large frames, fewer index pages, the daemon's half of the
  missed update after a cut watch.
- Daemon and prompts: the topbar's reads at a start (only if `daemon.cmd.start_steps` says
  they cost), the queue tabs' memory (measured again first), the retry edges left, the walk
  after each merge, and whatever the state database's own timings name.
- Every write to the state database runs `pruneEmptySubsections`
  (`daemon/internal/wsm/open.go`), whatever the write is about. Found by
  `daemon-decomposition` by reading, cost not measured. Measure it once
  `state-reads-own-connections` has landed, which edits the same file and times every
  operation, and run it only for writes that can empty a subsection if it pays.
- Pages: the spare page for a first switch (`SPARE-PAGE.md` on `perf-switching`). Measured
  with one standing ready: 165 and 200 ms, for 57 MB while idle. And hidden pages taken out
  of their window, so that they give memory back (`perf-webapp-memory`).
- Logs: the ageing race in `retention.go`, and eleven programs that drop a log's close error.
  For `perf-logs-and-disk`, once `roll-survives-failure` has landed, which rewrites the same file.
- Rank processor time again after a day of the corrected attribution, from 2026-12-26.
- No one has looked at the page on the phone.

## Energy while idle

Read from the metrics store for the night of 2026-12-25, 00:30 to 09:30, with no tool running.
Zettel's own processes used 0.17 to 0.22 cores and 0.06 to 0.08 W, rising through the night.

- The sidecar was the largest: 0.053 cores and 41 mW. `sidecar-cheap-rescan` landed that
  evening and `sidecar-kernel-events` is queued. Measure again on a quiet night after it.
- Four idle sessions each rose from about 0 to 0.034 cores in 18 hours and gained 5 MB an
  hour. The event-loop sampler adds a listener every 500 ms and removes none. That explains
  the memory, and 0.008 of the 0.034 cores. Measure the rest again once `shim-idle-leaks` has
  deployed.
- Found beside it: a session holds every vendor message until its query ends, because the
  message loop races each read against one promise that lives as long as the query. Also in
  `shim-idle-leaks`.
- The daemon used 0.021 cores and 10 mW.
- On 2026-12-24 from about 21:30 to 22:00, WebKit's GPU process used 0.3 cores and 0.3 to
  0.7 W with nothing else running. Something on a shown page was animating. Cause unknown.

## Measured, and not worth a change

- `git remote get-url origin`: 251 runs and 2.6 s in the 3 hours to 2026-12-26 02:57, after
  `daemon-serves-sooner` and `rebase-in-memory` had deployed.
- The repository divergence sweep, once a minute over every registered repository. It is the
  steadiest git work there is: about 9 `ls-remote` and 4.5 `fetch` a minute, day and night,
  180 s of waiting an hour for the first and 170 s for the second. Nearly all of it is waiting
  on the network. One round trip costs about 10 ms of processor time, so the sweep costs about
  0.003 cores. Asking for the branch's tip in the same round trip, and fetching only when it
  moved, would save a third of that.
