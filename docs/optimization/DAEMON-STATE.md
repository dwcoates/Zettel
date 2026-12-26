# The daemon's state database: what is slow, and the order of the work

Team `perf-daemon-state`, of area 9. It owns `daemon/internal/wsm`. Every number
was read on 2026-12-23: from the daemon's `daemon.wsm.conn_hold` records of the
48 hours before 20:32, from the live file opened read-only, or from a private
copy of it that was deleted afterward. The copy was timed at 20:36, while the
machine was overloaded, so those times are discarded and are to be taken again.
Its sizes and row counts stand.

## What was found

- The daemon has one connection for every read and write. 120 operations held it
  past 250 ms in the 48 hours. Shorter holds are not recorded, so what most calls
  cost is not known yet.
- 89 of the 120 were `promote_races`: 934 ms on average, 2,801 ms at most.
- 20 were `open_faults`, up to 534 ms. It scans all 81,565 faults to find the open
  ones, and one is open. It runs on every turn start and when a workspace's page
  is opened. `perf-prompt-path` found the same scan in its slowest handoffs.
- The file is 3,355 MB, of which 2,957 MB is free pages. It grew by about 1.2 GB
  from 2026-11-24 to 2026-12-15 and has not grown since.
- 313 MB of the live data is the painted output of merge test runs, kept inside
  181 feed rows. 289 MB of all feed rows belongs to closed workspaces.
- 80,392 of the faults are ordinary bounce records. 64,890 were written on
  2026-12-13 and 14: the daemon panicked at every start for 18 hours, and each
  start took up the same ten sessions again and recorded each one. The panic is
  fixed, and item 1 stops any later crash loop from writing them.
- A deploy that changes the layout first copies the live data aside, so less live
  data should also make those deploys shorter. By how much is to be measured.

## What the daemon reads from and writes to the disk

Read on 2026-12-24 between 01:20 and 01:50, load about 40, from the metrics store, the
kernel's counters for the serving daemon, and one 102 s CPU profile that
`perf-daemon-views` took at 01:22.

- **Reads: 44 GB in the day, nearly all of it the state database, and about two thirds
  of it the open-faults scan.** The rate was under 0.7 GB an hour until 20:25 on
  2026-12-23 and has been 7 to 10 GB an hour since. Database reads take 3.75 s of the
  profile and file reads elsewhere in the daemon about 0.1 s. `OpenFaults` is 65% of the
  database's part. In 90 s, bursts of about the size of the faults table or a multiple
  of it made up 65% of 549 MB.
- **Why it jumped.** Each change of the merge queue republishes every queued workspace,
  and each of those reads the open faults, scanning 29 MB. The queue grew to about 70
  that evening. That the machine's tests also push the file out of the system's cache is
  likely and not proven: the scan costs the disk nothing while it is cached.
- Item 1 removes the scan. It is queued with `tests-output-on-demand`.
- **Writes: 15.5 GB in the day.** In 100 s the serving daemon wrote 46 MB. The database's
  log took 11.7 MB of it, in at least 910 commits. Copying that log into the file writes
  at most as much again. The daemon's own log files grew by 1.6 MB. So the database is
  between a quarter and a half for certain. The rest fits each small flushed commit being
  rounded up to 16 KB pages, which is not proven.
- Nine commits a second is the number to bring down. Which operations make them is what
  item 3's metrics will show (item 7).

Of the daemon's 24.5 s of CPU in that profile, the state database took 8.4 s:
`OpenFaults` 2.5 s, reading one workspace by its id 2.4 s, asking on every operation
whether the Watcher's file is attached 1.0 s, preparing and finalizing statements 1.2 s.
These overlap. The last two are now part of item 5. About 1 s of the single-workspace
reads comes from the merge queue's logger, which reads the workspace's row for every
record (`daemon/internal/merge/orchestrator.go`, `log`): handed to `perf-merge-and-tools`.

Found not worth doing: pruning old turns (11 MB for 6,904 turns since 2026-09-14) and
old creation jobs (2 MB since 2026-09-02). Gate failures are already pruned.

## The ranked list

| # | What | Before | Expected | Workspace |
| --- | --- | --- | --- | --- |
| 1 | Open faults read through an index, and old bounce records dropped | up to 534 ms a call | under 1 ms | `open-faults-index` |
| 2 | Race promotion starts from the few candidates | 934 ms mean, 2,801 ms at most | under 10 ms | `race-promotion-by-candidates` |
| 3 | Timing for every operation in the metrics store | only holds past 250 ms, in the log | every operation | `state-operation-metrics` |
| 4 | Test output leaves the feed rows, and the page asks for it | 324 MB of feed rows | under 40 MB with the output | `tests-output-on-demand` |
| 5 | Reads get connections of their own and never wait for a write | one connection | reads run beside the writer | `state-reads-own-connections` |
| 6 | The file is compacted once, then kept small in short steps | 3,355 MB | under 100 MB | `state-database-compaction` |
| 7 | The hot operations that item 3 shows | not measured | set then | after 3 |
| 8 | An ordinary boot beside a running daemon leaves that daemon's state alone | a defect, not a speed | no path without proof | `last-daemon-proof` |

Items 1 to 4 are built and in the merge queue, and item 5's merge was asked for on
2026-12-24 at 02:41. Its branch holds items 1 to 4 too, so at 02:43 it took the 44th
place in the queue, and the merges of items 2 and 3 were withdrawn to spare two gates.
Their branches are kept, and go back in line on their own if its gate finds a fault that
is not quickly repaired. Items 5, 6 and 8 have been in work since
2026-12-24, on branches cut from `tests-output-on-demand`: `state-reads-own-connections`,
`state-database-compaction` and `last-daemon-proof`. Item 6 lands after item 5.
The program held every new workspace, test run and measurement from 02:20 to 02:32 that
day. Each of the three now makes one collected run when its work is finished.

`registry-follow-revision` (another team, reviewed 2026-12-24) adds a revision that
triggers move with every write the sidebar's registry is read from. It takes layout step
269, since item 4 holds 267 and 268. Its stamp must be read on the writer's connection,
because on a read connection this daemon's own commits would look like another's. That
branch or item 5 makes the change, whichever lands second.

Found in that review, by reading only: a daemon writes a workspace's last result, viewed
mark, status change and visibility in the background, and only its exit waits for them.
A late write can therefore land over the next daemon's after a transfer. The fix is
written on `registry-follow-revision` (912706c835, ce86e020c3 for this package): the
transfer waits for that workspace's writes, and a write changes the row only while this
daemon or nobody serves it, read in the write's own transaction. A daemon hands over
again what it decided once it takes a workspace, so a refused result, viewed mark or
visibility is not lost. Reviewed on 2026-12-24 by reading only, with no fault found;
none of its tests has run.

Found by item 2 and still open: a race finding's `first_seen` can be later than its
first failure, when an older gate failure is promoted after a newer one.

Item 8 was given to this team by the area lead on 2026-12-24. When the newest daemon
ends while an older one still serves, Emacs starts a daemon that joins nothing. It
takes the free boot claim and assumes it is alone: it applies every contract step,
clears the older daemon's serving rows and releases its leases
(`daemon/internal/boot/sequence.go`), and recovers merges without checking for it.
It is built on `last-daemon-proof` (71ab5a8a22), and was reviewed on 2026-12-24 by
reading only; none of its tests has run. It waits for
`flat-schema-creation`, `tests-output-on-demand`, `exited-daemon-serving-rows` and
`release-stranded-restart-holds` to land, then puts its own commits on main. The last
of those conflicts with it in ten files, so what is resolved by hand is reviewed again.
The review found one wait without a bound: the takeover waited for a start under way in
a workspace whose move a dead daemon left part way. It now takes that workspace only when
no start holds it (71ab5a8a22), and is asked to try once more when its other work is done.
- One helper gives boot, rollout and the store their proof, taken from the life locks
  after the file is stamped: "this daemon is the last", or "that daemon has ended".
  Nothing touches another daemon's rows, leases or merges, or applies a contract step,
  without one of the two. A look that fails is no proof.
- A test boots a second daemon beside a living one.
- Until it lands, no contract or constraint step may reach the state database while an
  older daemon can run. This team adds none, and at each landing or question compares
  `migrate.go` in every worktree, uncommitted work included, and on every queued branch
  with master's, and tells the area lead of any that appears. On 2026-12-24 the only one
  was step 229 on `remote-control-session-mode`, which was idle and not queued. The hold
  ends when item 8 lands, and the area lead is told then.

Item 5 has one trap: a read made of several statements is consistent today only
because nothing else can write meanwhile. Each must run in one read transaction
before reads leave the writer's connection. `data_version` must stay on the
writer's connection, because it tells another daemon's commits from our own.

## Item 6: how the file is compacted, and kept small

Agreed with the area lead on 2026-12-23. It is built once its three conditions hold.

Measured on 2026-12-24 at 00:36, host load 28 to 35, through the daemon's own SQLite
driver, on a private clone of the live file with items 1 and 4 imitated. Eight runs,
every second one with full flushes, which the compaction will use (below). The clone
was deleted afterward. Runs on 2026-12-23 at 23:09, load 27 to 29, agree.

| What | Full flushes, four runs | The connection's usual flushes, four runs |
| --- | --- | --- |
| The file, before and after | 3,355 MB to 108 MB | the same |
| The compaction | 2.2 to 3.3 s | 2.2 to 2.9 s |
| Its checkpoint | 0.01 to 0.24 s | 0.01 to 0.26 s |
| A write made meanwhile | waited up to 2.9 s | up to 2.8 s |
| A read made meanwhile on its own connection | 11 ms at most | 36 ms at most |
| Write-ahead log at its largest | 109 MB | the same |

The short steps, with the usual flushes, 40 to 80 of each:

| What | 00:36, load 28 to 35 | 23:10, load 27 to 29 |
| --- | --- | --- |
| A step that frees 256 pages (1 MB) | 0.4 ms median, 18 ms at most | 1 ms median, 30 ms at most |
| The same with 512 pages | 5 ms median, 25 ms at most | 28 ms median, 49 ms at most |

- **When it runs.** Once, in the background, never at a boot or inside a deploy. It
  needs all of these: no older daemon runs, item 4's stored rows have all been moved,
  and reads have connections of their own (item 5). Until item 5 is in, every read
  would wait as well.
- **What waits.** Every write, once, for 2 to 3.5 s as a rule. The code as built
  (`115aa6190f`) held them 1.4, 2.3, 2.9, 3.3 and 7.6 s at load 30 to 44; the disk is
  what varies. The limits found over an ordinary write are 10 s: Emacs's calls, the
  intake of held prompts and the Watcher's reports. The compaction's own bound is 20 s,
  so one that took longer than 10 s would make a prompt late. Such a prompt also loses
  what it referred to, and a card's question could arrive twice; both are true today of
  any write that slow, and were passed to `perf-prompt-path`. No read waits.
- **The quiet moment.** No turn starting, no prompt being sent and no merge landing.
  While none comes it keeps waiting and logs that it does. It never forces one. The
  first plan asked for no merge at any step, which would seldom be true: a test gate
  ran for about 58% of 15 hours on 2026-12-24, by the merge log. That share is
  approximate, because 81 gates were logged as begun and 76 as finished. A gate or a
  fixing turn loses nothing by a write that waits seconds. Built and reviewed on
  2026-12-24 (`a9bc0d3f64`), its tests not run yet. A landing made by hand outside the
  daemon is not seen; it would be recorded late, and nothing lost.
- **It takes the store's write turn.** Item 4 gave the store turns between the daemon's
  writes and a background pass, and a pass a connection of its own. The compaction uses
  both, so a write waits in line for it and is never refused by a locked file.
- **Once per need, not once per boot.** It looks at the file's free space and whether
  incremental vacuuming is on, and does nothing when neither calls for it. The log says
  what it found, before and after.
- **No deploy can meet it.** It holds the one rollout slot while it runs, and a deploy
  asked for meanwhile waits for the slot, 30 s at most. A daemon started by hand or by
  launchd takes no slot, so one that boots at that moment could still fail on the
  locked file. A joining
  daemon gives up on a locked file after 5 s, which is too close to 2.9 s to leave to
  chance on a loaded host.
- **Disk.** SQLite writes a temporary copy and then the log, each as large as the live
  data, so about 220 MB. It first checks for three times the live data and does not
  start without it. The host had 134 GB free.
- **A crash leaves the file whole.** The new contents go to the log and count only
  once its last record is written. Killed at 1, 5, 31, 60, 90 and 102 MB of 104, the
  file opened with its old contents, and killed just after the commit, with its new
  ones. Its integrity check passed all seven times.
- **A power loss needs more than that.** The daemon's connection runs with
  `synchronous=FULL` but with `fullfsync` and `checkpoint_fullfsync` off, so on macOS a
  flush may stop in the drive's own cache. The compaction turns both on for its commit
  and its checkpoint, whatever the connection's usual setting. The driver does honor
  them: a one-row commit takes 5 ms with them and 0.06 ms without. The compaction
  commits once, so they cost it nothing that stands out from one run to the next.
- **What keeps it small.** The compaction also turns on incremental vacuuming, which
  the file then remembers, and new files are created with it. A background loop
  returns free space in steps of 256 pages whenever more than 16 MB is free. Item 4
  also ends the rewriting of feed rows of several MB. What made the file grow by
  1.2 GB is not proven, so the file's size and free space become
  metrics, which land with the compaction or before it.
- **A trap.** Run through the driver's `Exec`, `incremental_vacuum(256)` frees one page
  and reports success. It must be run as a query and read to its end, and a test must
  count the pages it freed.
- **The goal is close, not certain.** 108 MB is over the goal of 0.1 GB, and 4 MB more
  than ninety minutes earlier. About 4 MB of it is padding from the imitation. The
  largest parts are the test output (41 MB), feed rows (19 MB), gate failures (15 MB)
  and turns (10 MB).

## Goals

- No operation holds the writer's connection past 50 ms, the one compaction aside.
- No read waits for a write.
- The file under 0.1 GB, and staying there without anyone's help.

## Measured by the implementers

Item 1, built on 2026-12-23 and not landed yet. Taken at 21:59 with the host load
at 27 to 30, through the daemon's own SQLite driver, on a clone of a compact copy
of the live database with 81,550 faults. Medians of 100 to 200 reads.

| What | Before | After |
| --- | --- | --- |
| One read of the open faults | 12 ms, p95 31 ms | 0.008 ms, p95 0.013 ms |
| Whether a fault was ever recorded | 9.5 ms | 0.14 ms, once pruned |
| Dropping 79,590 old records, in steps of 500 | | 0.76 s in all, 26 ms for the slowest delete |

Item 2, in the merge queue since 2026-12-23 23:06. Taken at 23:04 with the host load
at 32, with 35,000 passes against 3,079 candidates, old and new code in one process.
Times are how long the connection was held.

| What | Before | After |
| --- | --- | --- |
| Promotion when nothing matches | 945 ms | 2.4 ms |
| Promotion with 45 matches, every finding the live file holds | 889 ms | 10.2 ms |
| Listing the gate failures not promoted | 10.8 ms | 0.5 ms |
| Listing the findings | 1.5 ms | 0.3 ms |

Item 4, which lands as one merge with item 1. Taken
at about 22:25 with the host load at about 27, on a copy of the live file, before
item 1 was merged into it. Both versions ran side by side. Read times are medians
of 9 reads, in each of two rounds.

| What | Before | After |
| --- | --- | --- |
| Live data in the file | 400.4 MB | 117.6 MB |
| Feed rows | 328.6 MB, largest 6.6 MB | 7.4 MB, largest 29 kB |
| Test output in its own table | | 39.2 MB for 209 runs |
| Reading the largest workspace's rows | 51 to 72 ms | about 2 ms |
| Those rows in memory | 34.6 MB | 4.8 MB |
| First open of that workspace's feed | 134 to 160 ms | 49 to 80 ms |
| Largest merge page sent | 5.35 MB | 0.26 MB |

- These were taken with the stored rows moved by the layout step. That was changed
  on the same day, before landing. While an older daemon still runs, which can be
  hours, it would have refused each moved row and logged an ERROR.
- Now no row takes the new form until the last older daemon has ended, and the file
  itself records that. The stored rows are then moved in the background, one at a
  time, with no hold past 50 ms. An older build refuses the file by then, so none
  can meet a moved row.
- Still to be measured: the running daemon, and how long a tab waits for its output.

The move as it now stands, back in the merge queue since 2026-12-24. Taken at 00:27 on
copies of the live file, four runs over 213 runs with output, host load 25 to 34.

| What | Measured |
| --- | --- |
| Opening the file with the layout steps, its copy aside included | 1.23 to 1.60 s |
| The background move, in total | 1.97 to 2.89 s |
| Its longest hold of the write lock, in each run | 7, 13, 16 and 20 ms, about 1 ms median |
| The daemon's longest write meanwhile | 9 to 26 ms |
| The daemon's longest read meanwhile | 4 to 22 ms, against 0.3 to 10 ms without it |
| A later start, once it has finished | under 0.1 ms |

Item 5, its merge asked for on 2026-12-24 at 02:41. Taken from 01:44 to 01:54, before the
review's fixes and not repeated since. Old and new code in one process, on a private
copy of the live file with 312 workspaces, 16 cores, host load 55 to 110.

| What | Before | After |
| --- | --- | --- |
| Reading one workspace alone, median | 230 us, 338 us of CPU | 51 us, 105 us of CPU |
| The same beside a commit every 5 ms | 239 to 275 us | 53 to 65 us |
| The longest such read beside writes of 50 ms | 64 to 133 ms | 4.3 to 22 ms |
| Reading the roster alone | 30 to 37 ms | 23 to 28 ms |
| A write beside roster reads, median | 32 to 82 ms | 0.35 to 0.6 ms |
| The write-ahead log | 1.1 to 1.3 MB | 0.8 to 1.4 MB |

- Reads have four connections at most, each of about 1 MB, or 5 MB with a full cache.
  Under constant reading the process grew by 13 to 20 MB a connection, which is not
  fully explained.
- Each connection keeps its statements prepared. That alone took one read from 206 us
  to 51 us.
- Two republishes of the sidebar can now read side by side, so an older one is dropped
  when a later one is already drawn.
- Reviewed on 2026-12-24 by reading, with no fault found. One test failed in its own
  run; its fix has not been run, and the merge gate is its first run.
- To watch after the deploy: the size of the write-ahead log, because reads now overlap
  commits. The metric for it lands with item 6.
- Reading one workspace was 2.4 s of a 24.5 s profile. By the CPU above it should fall
  to about 0.75 s. That is an estimate, to be checked with a new profile.

The figures to compare against after items 1 to 5 deploy. The metric for each database
operation (item 3) lands in the same merge as the change it would have measured, so
there is none from before. These are the daemon's stored call latencies
(`zettel_rpc_seconds`) for the 24 hours to 2026-12-24 02:44, for calls that mostly read
or write the state database. They hold everything a call does, not the database alone,
and the host's load must be compared too.

| Call | Calls | p50 | p95 | p99 | Mean |
| --- | --- | --- | --- | --- | --- |
| `LocateWorkspace` | 34,769 | 0.7 ms | 56 ms | 381 ms | 15 ms |
| `SubscribePage` | 8,957 | 0.6 ms | 4.4 ms | 25 ms | 5 ms |
| `GetWorkspaceStatus` | 8,674 | 6 ms | 174 ms | 712 ms | 37 ms |
| `GetMergeQueueStatus` | 1,759 | 47 ms | 771 ms | 2,169 ms | 166 ms |
| `SetWorkspaceActivity` | 760 | 2.5 ms | 50 ms | 428 ms | 19 ms |
| `SetWorkspaceSummary` | 634 | 4.3 ms | 161 ms | 1,141 ms | 42 ms |
| `FindWorkspaces` | 558 | 66 ms | 735 ms | 1,875 ms | 170 ms |
