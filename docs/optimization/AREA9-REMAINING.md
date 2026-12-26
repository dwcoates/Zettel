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
| `name-from-ready-process`, queued 2026-12-25 | `short-chats-skip-summary` |
| `store-fewer-checkpoints`, queued 2026-12-25 | `store-ledger-numbers`, and these documents |

## Free to start, in this order

An agent may prompt three workspaces an hour that are not its own children.

1. `unanswered-keep-alives`: its unfinished work is saved as a commit. Every keep-alive
   lost this way costs a cold read of a whole conversation. Its prompt is written.
2. `last-daemon-proof`. Expect conflicts in about ten files.
3. `refused-prompt-keeps-retry`: second read and tests owed.
4. `held-prompt-references`: tests owed.
5. `handover-edges`: 17 uncommitted files in its worktree, two reviews, no test run.

## Waiting for a merge

| Work | Waits for |
| --- | --- |
| `feed-page-tail-first`, with `perf-webapp-memory` and `perf-switching` | `feed-draw-newest-only`, `land-removed-children` |
| `view-locks-watched`, with `feed-restored-when-read` and `perf-daemon-views` | `release-handed-over-views`, `roster-renders-on-change` |
| `registry-follow-revision`, with `followed-link-serving-daemon` | `state-reads-own-connections`, `roster-renders-on-change`. Layout step 269 is taken on master |
| `state-database-compaction` | `state-reads-own-connections` |
| `exit-finishes-landing` | `landing-steps-overlap` |
| `sidecar-drained-stays-dropped`, then `sidecar-run-endings` in two landings, the shim's part first | `sidecar-lock-events` |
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

Uncommitted work to commit first when its owner is enabled: `handover-edges` (17 files),
`sidecar-drained-stays-dropped` (8, in the middle of a merge), `sidecar-run-endings` (9).
`unanswered-keep-alives` is already committed. Tell `perf-switching` that no pause of
test runs stands any more.

`unit-verdict-after-its-output` belongs to `test-admission`.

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
- `git remote get-url origin` is started many times over, from `daemon/internal/gitclient`,
  `ghrefs.OriginRepository` and the repository divergence check. Found by
  `cheap-serving-daemon`, not counted. `daemon-serves-sooner` ends it for the start's two
  walks only, and `rebase-in-memory` counts every git process by operation. Once both have
  deployed, read `zettel_git_process_seconds` and fix what is left if it pays.
- Pages: the spare page for a first switch (`SPARE-PAGE.md` on `perf-switching`). Measured
  with one standing ready: 165 and 200 ms, for 57 MB while idle. And hidden pages taken out
  of their window, so that they give memory back (`perf-webapp-memory`).
- Logs: the ageing race in `retention.go`, and eleven programs that drop a log's close error.
- Rank processor time again after a day of the corrected attribution, from 2026-12-26.
- No one has looked at energy while idle, or the page on the phone.
