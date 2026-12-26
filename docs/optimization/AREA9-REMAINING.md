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
| `feed-page-tail-first`, queued 2026-12-26 | `perf-webapp-memory`, `perf-switching` |
| `store-file-rewrite`, queued 2026-12-26 | nothing |
| `refused-prompt-keeps-retry`, opened again and prompted 2026-12-26: the retry edges left | nothing |
| `store-live-fragments`, queued 2026-12-26 | nothing |
| `state-database-compaction`, queued 2026-12-26 | nothing |
| `registry-follow-revision`, queued 2026-12-26 | `followed-link-serving-daemon` |
| `view-locks-watched`, queued 2026-12-26 | `feed-restored-when-read`, `perf-daemon-views` |

## Free to start

Nothing. An agent may prompt three workspaces an hour that are not its own children.

## Waiting for a merge

| Work | Waits for |
| --- | --- |
| Write large frames compressed, and compress the old rows in the file rewrite. The reader has been on master since 2026-12-26 05:55, so a rollback can read them | `store-file-rewrite` and `store-live-fragments`: it changes the writer and the rewrite both |
| Fewer index pages, and keep-alive offsets | the same two |
| The spare page, and hidden pages out of their window | `feed-page-tail-first` and `app-open-timing` |

`perf-switching` is ready at 12f273c976, reviewed and tested on 2026-12-25. Its bench, p50
and p95: a first switch from 461 and 535 ms to 321 and 419, a repeated one from 52 and 72 to
33 and 50. Building descriptors on first use was dropped, because it only moved the work.
Whoever merges it into `feed-page-tail-first` keeps its check that a line stands in
`webapp/src/feed/bubble-more.ts`: without it the saving is lost and no test fails, so that
landing adds the test.

To close, once nothing of the branch is missing from master:

- `perf-webapp-memory` after `feed-page-tail-first`. `perf-switching` leads a team, so its
  closing is the owner's.
- `sweeps-keep-their-day` after `app-open-timing`.

Tell `perf-switching` that no pause of
test runs stands any more.

`land-state-split` (`daemon-decomposition`, queued 2026-12-26) moves the row types of
`daemon/internal/wsm` into `daemon/internal/state`. A branch that edits `internal/wsm` and
lands after it conflicts. Its owner does not resolve that by hand: it runs the command in the
split commit's message, also in section 4 of `docs/optimization/decomposition/PLAN.md`, which
makes the same split on the branch. Say so in the prompt of each such branch.

`unit-verdict-after-its-output` belongs to `test-admission`.

The sidecar's shutdown defect that `test-reuse` reported on 2026-12-26 is fixed on master, by
"a signalled sidecar starts no tick's work and no store call".

## Planned, not begun

- Store and sidecar: compressed large frames, fewer index pages, keep-alive offsets. The daemon's
  half of the missed update after a cut watch is built (`store-outage-feed-recovery`, landed).
- Daemon: the queue tabs' memory. The daemon's footprint was 443 MB on 2026-12-26. What the
  tabs hold of it needs a heap profile of the live daemon, which `Zettel Optimization` allows first.
- Pages: the spare page for a first switch (`SPARE-PAGE.md` on `perf-switching`). Measured
  with one standing ready: 165 and 200 ms, for 57 MB while idle. And hidden pages taken out
  of their window, so that they give memory back (`perf-webapp-memory`).
- Rank processor time again after a day of the corrected attribution, from 2026-12-26.
- No one has looked at the page on the phone.

## Energy while idle

Read from the metrics store for the night of 2026-12-25, 00:30 to 09:30, with no tool running.
Zettel's own processes used 0.17 to 0.22 cores and 0.06 to 0.08 W, rising through the night.

- The sidecar was the largest: 0.053 cores and 41 mW. Its move to kernel events deployed on
  2026-12-26 at 04:54. In the hour after its start it used 0.023 to 0.042 cores with sessions
  at work, but for ten minutes of 0.1 while it read transcripts again. Scans now cost 0.05 to
  0.1 s each and 0.002 cores together. Compare a quiet night with the 0.053.
- Four idle sessions each rose from about 0 to 0.034 cores in 18 hours and gained 5 MB an
  hour. The event-loop sampler adds a listener every 500 ms and removes none. That explains
  the memory, and 0.008 of the 0.034 cores. `shim-idle-leaks` landed on 2026-12-26 at about
  03:45: measure the rest on the first quiet night after it.
- Found beside it: a session holds every vendor message until its query ends, because the
  message loop races each read against one promise that lives as long as the query. The same
  landing ends it.
- The daemon used 0.021 cores and 10 mW.
- On 2026-12-24 from about 21:30 to 22:00, WebKit's GPU process used 0.3 cores and 0.3 to
  0.7 W with nothing else running. Something on a shown page was animating. Cause unknown.

## Measured, and not worth a change

- The walk over every workspace after a landed merge. A landing is now its only caller while a
  daemon serves (`daemon/cmd/zettel/graph.go`): recounts, parks and lapses publish the roster
  without it. It runs a few times an hour, off anyone's path, and reads each origin once.
- The merge queue's redraw: 376 in an hour on 2026-12-26, 0.12 s each, off the merge's path. It was
  0.3 to 0.4 s in the hours before.
- The state database as a whole, on a busy morning with merges and deploys: 205 s held in an hour,
  the largest share `daemon.wsm.workspace` at 40 s over 40,000 reads. In the last 20 minutes of it, 39 s.
- `pruneEmptySubsections` after every write to the state database
  (`daemon/internal/wsm/open.go`). A whole `put_durable_feed_row`, the prune included, holds the
  database 0.3 to 0.5 ms, and waits have been near zero since `state-reads-own-connections`
  deployed on 2026-12-26.
- The daemon's start, 2.1 to 12.3 s over nine starts on 2026-12-26, most of them 5 to 6.6 s
  (`daemon.cmd.start_steps`). All nine were joining starts: the old daemon serves until the new
  one answers, so nobody waits for them. The largest steps draw about 110 workspaces: binding
  directories (about 1.5 s, the opening of their logs), accounts (1.2 s), summaries and pull
  request targets (0.5 s each). Not the topbar's reads. The time shows as pauses of about 4 ms
  between records. Their cause is not known: a log's file steps take under 0.1 ms each when
  timed alone, and over half the processor was idle. Look again if a cold start, with no old
  daemon to serve, is ever felt to be slow.
- `git remote get-url origin`: 251 runs and 2.6 s in the 3 hours to 2026-12-26 02:57, after
  `daemon-serves-sooner` and `rebase-in-memory` had deployed.
- The repository divergence sweep, once a minute over every registered repository. It is the
  steadiest git work there is: about 9 `ls-remote` and 4.5 `fetch` a minute, day and night,
  180 s of waiting an hour for the first and 170 s for the second. Nearly all of it is waiting
  on the network. One round trip costs about 10 ms of processor time, so the sweep costs about
  0.003 cores. Asking for the branch's tip in the same round trip, and fetching only when it
  moved, would save a third of that.
