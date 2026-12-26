# Area 9: what is left, and in which order

Kept by `production-performance`. "Landed" is judged by commit subject on master,
because batch landings rebase commits. At most two workspaces of the area work at
one time. The owner of a branch lands it: it is enabled and prompted, and no new
workspace is made for work one already covers. An owner carries related branches in
with its own.

## Working now, since 2026-12-25

| Owner | Carries as well |
| --- | --- |
| `perf-daemon-views`, prompted 2026-12-26: every open page's own copy of all merged rows | these documents |

All else the assessments of 2026-12-26 put first is landed and deployed. What is left is to be read from the live
system over the next days, or waits for the owner.

## Free to start

Nothing. An agent may prompt three workspaces an hour that are not its own children.

## Waiting for a merge

| Work | Waits for |
| --- | --- |

`feed-restored-when-read` is closed. Its cap on a test run's stored output was dropped: since
"a merge run's test output is stored beside its row and read on request" (2026-12-25) that output is
compressed, apart from the rows, and no feed loads it.

`perf-switching`, a team lead, finished with its landing on 2026-12-26. It can be opened again.

`land-state-split` (`daemon-decomposition`, queued 2026-12-26) moves the row types of
`daemon/internal/wsm` into `daemon/internal/state`. A branch that edits `internal/wsm` and
lands after it conflicts. Its owner does not resolve that by hand: it runs the command in the
split commit's message, also in section 4 of `docs/optimization/decomposition/PLAN.md`, which
makes the same split on the branch. Say so in the prompt of each such branch.

`unit-verdict-after-its-output` belongs to `test-admission`.

The sidecar's shutdown defect that `test-reuse` reported on 2026-12-26 is fixed on master, by
"a signalled sidecar starts no tick's work and no store call".

## Next, from the assessments of 2026-12-26

The verdicts are in `scoreboard/production-performance.md`, "Area 9, assessed on the live system". What they put first was
built the same day, each piece by the lead that owned it, and is deployed.

Asked and not yet ruled: whether `state/logs` gets a total size cap. The lead advises against it. The disk
had 144 GB free on 2026-12-26 with 7.2 GB of logs, and a cap of 1 GB would keep under a day of history.

## Planned, not begun

- Rank processor time again after a day of the corrected attribution, from 2026-12-26.
- No one has looked at the page on the phone.

## What the daemon's heap holds

One profile of the live daemon, 2026-12-26 at 11:58, 70 s after its start, with 7 pages open: 110 MB live, in a process
of 313 MB. What Go keeps for collecting, and gives back late, is most of the rest.

- 27 MB is for linking workspace names: each open page's tracker (`mentionTargetsTracker`) holds its own fresh copy of
  every merged workspace's row, 20 MB over 7 pages, and its own targets, 7 MB. All are made again at each landing.
- 39 MB is feeds, 22 of it the recorded rows a start draws again, which was measured before and left alone.
- 23 MB is sidebar rows, 20 of it the copies above. The state database's rows are 15, the footers 5, the log 5.
- The merge queue's tabs do not show at all, so they are off the list.
- The daemon was young: one that has served for hours may hold more in its feeds.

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

## To check after its deploy

- Compressed frames (`perf-store`): the median of `zettel_store_rpc_seconds` for `OpenAgentSession` and
  `ReadHistoryPage` must not rise, else `compressFramesFrom` goes up. In the 6 h before its deploy on 2026-12-26 they were
  0.56 and 2.68 ms at the median, 5.0 and 18.3 ms at the 95th percentile (936 and 590 calls).
  From 09:35 to 10:06 they were 0.6 and 4.1 ms, 6.6 and 19.4 ms (241 and 174 calls): `ReadHistoryPage` reads higher, on too
  few calls to act on, and it was 3.66 ms by day on 2026-12-25. The rows from before are compressed
  by the next file rewrite, which can run once `events.db.before-rewrite` is gone, about 2026-12-29.
- The spare page (`perf-switching`, deployed 2026-12-26 09:28), after a day of the owner's own switches:
  `switch_first_spare` beside `switch_first`. Its last bench ran with the screen locked and has no
  painting. What to look at in a live Emacs is in the message of "docs: the spare page's idle cost
  in whole lines".

- The records cut by `perf-logs-and-disk`, over a like working stretch: 182 MB were written from 08:00 to 10:00 on
  2026-12-26, and the five cuts bear on at most 52 MB of it. Sidecar records were 18,178 from 09:00 to 10:00,
  against a goal of 27,000 a day. `bin/logs.sh --central --runtime sidecar --since 2h --match 'shell-run-claim' --tally`
  should show a few a restart, from about 1,350. The largest part left is what each daemon start restates.
- Deploy staging: the six dead deploys of 2026-12-23 go in the first daily sweep after about 13:12 on 2026-12-28.

- The two standing views (`perf-webapp-memory`, `STANDING-VIEWS.md`), in an Emacs started after the deploy:
  `elisp.webview.document-load` says how=replaced (seen for both views at 11:32 and 11:38 on 2026-12-26), and `daemon.webfootprint` at the same age of view is below 488 MB
  (sidebar) and 209 MB (chrome view) after 20 hours and 26 reloads. The bench expects 160 to 265 MB less together.
- `perf-prompt-path`, deployed 2026-12-26 about 10:33: no store write by a shim reaches its 12 s limit, and the
  slowest 5% of prompt echoes and `SubmitPrompt` calls against 0.135 and 0.96 s.

- `perf-workspace-open` is finished, so the area lead reads this one. `ready-made-worktrees`, deployed 2026-12-26 at 10:57, two ready trees made for Zettel within a minute, 1.6 s each: the worktree step in `zettel_workspace_step_seconds`, `taken` beside `made`, after a day. Read
  too whether a filling at niceness 19 reaches its one-minute quiet limit under load: it writes an ERROR and drops the
  tree. Neither real git, real load nor two live daemons were tried before it landed.

- `perf-daemon-state`: the state database's log-site tally, about 32 MB less within three deploys of its own; the
  leases of a handover, no slow write of them on record. The registry stamp stays on the writer's connection, because
  on a read connection a daemon's own writes would pass for another's.

- `perf-emacs`, deployed 2026-12-26 at about 11:00: `elisp.stall.input-wait` says what a long input wait was for. The held
  piece of a deploy's reload did not fall to the 50 ms worked out: 127 and 110 ms in the first two, from 131 and 120.
  Loading takes 108 and 90 of it. Read it again on a quieter host before anyone works on it.

- `perf-shim`: the shims' disk reads, 14.1 GB in 6 hours at 46 starts an hour before. Against it, a stand-down now waits
  for the vendor process to exit: `shim_restart`, phase stand_down, was 0.05 s at the median and 0.10 s at the 90th
  percentile, and may gain 0.13 to 0.25 s. If a restart is felt to be slower, weigh the two.

- The first record of a whole daemon pause, 2026-12-26 at 11:57:15, as the new daemon started: 1.0 s, with 1.8 s of
  processor time used. Count them over a day by `daemon.hoststall.paused`, and see what runs in them.
- `perf-webapp-feed`: `WEBAPP-FEED.md`, "Third reading", says which live figure belongs to which change. Watch the switch
  to a page left for over 10 s: the bench left none that long. `daemon.hoststall.paused` and `.slept` say whether the
  long holds with the display off were the Mac asleep.

## Checked after its deploy

- A restart of the sidecar (`perf-sidecar`), 2026-12-26: 58 and 54 MB of transcripts read by the first
  scrape of the two processes since, from 215 to 243 MB in the six before.
- `store-file-rewrite`, 2026-12-26 09:21 to 09:25: `events.db` went from 5.30 GB to 2.83 GB in 230 s.
  Writes waited 31 ms and reads 24. The old file stays as `events.db.before-rewrite` for three days.
- `state-database-compaction`, 2026-12-26 08:26: `wsm.db` went from 3,355 MB to 169 MB in 2.7 s,
  one minute after the new daemon started. Writes waited that long, reads did not.

## Measured, and not worth a change

- The merge queue's status read, 0.057 s at the median and 0.225 s at the 95th percentile: 137 reads in 7.6 hours are
  about 10 s in all, and only agents wait for them. Its steps are not timed for that.
- What a live shim holds (`perf-shim`, `SESSION.md`): 36 MB of heap, of which only the agent SDK passes 5 MB.
- Hidden pages out of their window (`perf-webapp-memory`, 2026-12-26, `HIDDEN-PAGES.md`): it saves about 36 MB
  a page, but the switch back rises from 62 to 73 ms at the median and stops the editor for up to 254 ms.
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
