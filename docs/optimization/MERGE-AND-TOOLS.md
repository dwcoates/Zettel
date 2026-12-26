# The merge queue outside its tests, the daemon's git, and its start

Team lead: `perf-merge-and-tools`, under `production-performance`. Files:
`daemon/internal/{merge,gitclient,boot}`.

## Goals

- Halve the time a landing spends outside its tests.
- `GetMergeQueueStatus` under 0.02 s at the median and under 0.05 s at p95.
- Work done per queue change does not grow with the square of the line.
- No git process started twice for the same answer, shown by a metric.

## Baseline

Metrics store, the 2 days before 2026-12-24 01:20, 27 landings. The CPU governor
was off, and load averaged 40 to 80.

| Step | Total s | Times | p50 s | p90 s |
| --- | --- | --- | --- | --- |
| testing | 10,542 | 37 | 263 | 564 |
| rebasing | 1,086 | 59 | 4.3 | 31 |
| deploying | 911 | 27 | 16 | 99 |
| conflict_resolution | 806 | 19 | 18 | 138 |
| committing | 465 | 27 | 4.4 | 13 |
| awaiting_free | 230 | 34 | 0.7 | 8.3 |

Daemon log, 26 landings from 2026-12-23 11:17 to 2026-12-24 01:13. "Short line"
is midday with few merges waiting, "long line" the last landings, with about 70:

| Stretch | Runs alone | Short line, s | Long line, s |
| --- | --- | --- | --- |
| admitted to worktree free | yes | 0 to 0.1 | 1 to 2.9 |
| free to gate started | yes | 0.4 to 0.8 | 3.6 to 48 |
| last suite finished to "passed" | yes | 0.2 to 3.7 | the same |
| handover check, daemon changes only | yes | 6.0 to 6.6 | 6.8 to 9.9 |
| to the merge commit | yes | 1.5 to 3.8 | 4.5 to 11 |
| tag to "landed" | yes | 1.0 to 1.4 | 6.2 to 7.7 |
| landed to teardown | yes | 0.5 to 2 | 1.6 to 4.4 |
| commit to the next admission, deploy included | yes | 6 to 85 | 126 and 155 in two of the latest |

Requests over the day before 2026-12-24 01:25:

| Request | Calls | Total s | p50 s | p95 s |
| --- | --- | --- | --- | --- |
| `GetMergeQueueStatus` | 1,574 | 183 | 0.043 | 0.435 |
| `GetMergeQueueSummary` | 234 | 73 | 0.22 | 0.95 |
| `UpdateMergeQueue` | not read | 292 | 0.41 | 10 |

Daemon start over the same 2 days: a cold daemon serves after 2.05 s on average
(5 boots), a successor after 3.65 s on average, 1.83 s p50, 8.0 s p90 (30 boots).

## The ranked list

1. **The queue is redrawn on the merge's own path.** Every queue change and every
   step change redraws every merge in line before the merge goes on.
   - Shown by the log: about 2 s for 69 merges when quiet, 20 ms each.
   - Just after a handover it took 1.0 to 1.5 s for each merge. The resumed head
     stood still for about 90 s (01:14:27 to 01:15:56). Why each merge costs that
     much more then is not known: the feed's one lock, shared with every
     workspace's replay, and the one database connection are the candidates.
   - From the code: each merge costs four single reads and at least two single
     write transactions. A row that did not change is written again all the
     same. Each merge's row holds the whole line: 13 KB each with 70 waiting,
     so about 0.9 MB is written for each redraw.
   - Plan: one redraw at a time per repository, off the merge's path, with
     requests that arrive meanwhile folded into one; batched reads; unchanged
     rows neither drawn nor written.
2. **The landing's last steps run one after another.** The handover check starts
   only after the suites pass, and the merge commit checks out a whole scratch
   worktree (about 9,700 files) although its tree is already known.
   - Plan: the check runs beside the suites and its verdict is read after them.
     The merge commit is made from the gated tree with no checkout.
3. **A rebase starts several git processes for each commit.** 10 commits took
   23 s, and 14 to 15 took 13 to 24 s. A handover aborts one that is running.
   - Built, not yet measured on a real landing: a rebase that meets no conflict
     is worked out in the object database and moves the worktree once. A rebase of
     10 commits starts 9 git processes instead of 20, and 9 for any number of
     commits from 2 up, by the unit tests' count.
     - The 9 hold when each commit's tree can be guessed in one step, by merging
       it and all before it onto the tip at once. Where a guess is wrong, each
       further round of merges is one process more, never more rounds than
       commits.
     - The first rebase of a daemon's life asks for git's version too.
     - A conflict still takes the rebase in the worktree, from the start: 10
       processes for 10 commits, since telling whether a rebase stands no longer
       starts one. The replay that found the conflict is paid for first: 5
       processes, and one for each further round.
4. **Every git child is invisible.** Each logs at DEBUG only, so how many run an
   hour, and which repeat, cannot be answered.
   - Built, not yet read: `zettel_git_process_seconds` counts and times each one
     by operation and outcome. Next, remove the repeats it shows.
5. **The status read starts a `git rev-parse` for each of the 8 registered
   repositories.** `lead-prompt-pause` answers these with no process. Measure
   again once it is deployed, then take what is left: reads for each merge, and
   git for merges off the queue.
6. **A daemon's start does its work one workspace after another.** Nine starts
   from 2026-12-23 22:47 to 2026-12-24 01:14, from the daemon's central log:

   | Phase | Shortest, s | Median, s | Longest, s |
   | --- | --- | --- | --- |
   | reconciling, wiring included | 2.4 | 2.9 | 5.5 |
   | publishing the opening views | 3.2 | 3.9 | 5.8 |

   - The second phase is mostly `workspace.verbs.PublishRegistry`, from the code:
     it binds the views of every workspace in turn (`bringUpViews`) before
     anything is served.
   - In the start at 01:14:11, wiring took 0.2 s of the first phase, so nearly all
     of it is the reconciliation. Its steps are not timed: time them first.
   - While a successor starts, the old daemon still serves, but the deploy, and so
     the merge queue, waits.

## Built

- `landing-steps-overlap`, sent to the merge queue on 2026-12-24 with its tests
  not run:
  - The merge commit takes 4 git processes and no checkout, from 6 processes and
    one full checkout. Counted from the code, and pinned by tests.
  - The handover check starts with the gate, and its verdict is read after the
    suites pass. Its bound is 2 minutes, from 45.7 s measured with an empty build
    cache.
  - The 0.2 to 3.7 s after the runner's end was the daemon looking up race findings:
    two queries for each of about 95,400 passed tests, 1.66 to 5.19 s on two real
    runs. It now looks up only tests that some gate failed.
  - Not measured yet: the time a landing takes after it. Read `committing` and the
    records between the last suite and the merge commit once it is deployed.

- `queue-redraw-off-path`, sent to the merge queue on 2026-12-24 with its tests
  not run:
  - A redraw runs off the merge's path, one at a time for each repository.
    Requests made meanwhile become one more redraw that reads the queue afresh.
  - Store calls to redraw 70 merges: 17, from 504. The 504 was counted from the old
    code. The 17, and no write for an unchanged line, are asserted by tests.
  - A handover redrew the whole line once for each workspace adopted. That is
    probably the 90 s stall in item 1 of the list, but no record shows it.
  - Read after the deploy: `zettel_merge_queue_redraw_seconds`, and how long the
    head stands still after a handover.
  - Not built: storing the line once for each repository instead of in every
    merge's row. It needs a change to `frontend.v1` and a migration. Decide it on
    the rows drawn each hour, once those are measured.

- `finish-moves-with-lead`, sent to the merge queue on 2026-12-24 with its tests
  not run. A bug fix, not a speedup:
  - During a handover, a merge queue lead's direct finish could run in the old
    daemon and in the new one. Shown from the code; 8 finishes in 30 hours of logs
    show no case of it.
  - A transfer now ends the finish before the workspace moves. A landing or a
    send-back under way is completed first, for up to 34 s.
  - Not built there: the daemon's exit still cuts a landing under way, which can
    leave the main checkout half written. `exit-finishes-landing` has that.

- `daemon-serves-sooner`, sent to the merge queue on 2026-12-24, reviewed, its
  changed tests passed. For a start with 346 workspaces, 8 repositories and
  2 logins, counted by `TestTheStartReadsByKindNeverByWorkspace`:

  | Work of the start's two walks | Before | After |
  | --- | --- | --- |
  | State database queries by the workspace verbs | 1,910 | 26 |
  | Git processes | 346 | 8 |
  | Reads of the account roots' files | 173 | 1 |
  | Reads of an account root's settings | 173 | 2 |

  - The largest cost was one git process for each workspace in both walks, to read
    the same few origins (`bindPullTarget`).
  - No start has been timed with it. Estimated from older logs: serving after
    1.2 s with `lead-prompt-pause` landed, 1.7 s without. Read the record
    `daemon.cmd.start_steps` and `zettel_restart_seconds` after the deploy.
  - Not worth doing: opening a missing workspace's log sink on first use. A sink
    costs 0.4 ms to open, and the walk writes to every one it opens.
  - Still open: the walk after each landed merge took about 4 s and 160 git
    processes. It now reads each origin once, but still reads each workspace's
    rows one by one, because a serving daemon is writing them.

- `rebase-in-memory`, asked to land on 2026-12-24, reviewed three times, its 125
  added or changed tests passed. A clean rebase is made among git's stored
  objects, and the worktree moves once at the end.
  - A clean rebase of 10 commits starts 9 git processes instead of 20. The old
    path started two more for each further commit; the new one stays at 9 while
    its first guess holds.
  - A rebase that conflicts costs more than before: 5 or more processes for the
    refused attempt, then the old path from its start.
  - It also counts every git process the daemon starts, by operation.
  - Not proven: that real git gives the same trees, messages and dates. That
    rests on reading git 2.45.1's source. No merge has been timed with it.
  - Read after the deploy: `zettel_merge_rebases_total` by path and reason,
    `zettel_merge_step_seconds{step="rebasing"}` against 23 s for 10 commits, and
    `zettel_git_process_seconds` by operation. For the first few merges, compare
    the landed commits with the branch's own: count, order, messages, authors.

- Faults found by reading, fixed on this team's own branch:
  - A merge whose cold gate was raised while a pause or a restart held it, and
    passed before it was taken back, stayed skipped until the next boot.
  - A refused pause or resume of production checks was recorded as an error.
  - A merge evicted while its cold gate was ending its run could stay in line, or
    stop its repository's queue at an error.
  - A cold gate raised as its merge left the head to repair could leave the merge
    in no line, with nothing running.

## Not this team's, passed on

- Two test rounds were thrown away by a restart, 2,816 s of tests. For the test
  areas.
- Build, handover and check after a landing: 17.6 s on average, 43 s p90. For
  `deploy-optimization` and `deploy-mediator`.
