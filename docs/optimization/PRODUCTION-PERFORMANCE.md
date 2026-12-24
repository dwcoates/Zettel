# Production performance: what is worth optimizing, and who does it

Area 9 of `PLAN.md`, led by `production-performance`. Every number was read on
2026-12-23 from the metrics store, the runtime's logs, the process table and the
databases, without a profile session. "7 days" and "14 days" are the old
repository's series, under the product's former name; the `zettel_*` names begin
on 2026-12-23. Say so when a later number is taken another way.

**Memory is the sum at each instant, averaged afterward**:
`avg_over_time((sum(zettel_process_footprint_bytes{process="shim"}))[1d:5m])`.
The first version of this file, and the production line of `SCOREBOARD.md`,
averaged each session's series over the time it existed and then added them up,
which counts sessions that never ran together. It overstated every group by up
to seven times. `perf-shim` found it.

**Memory is the sum at each instant, averaged afterward**:
`avg_over_time((sum(zettel_process_footprint_bytes{process="shim"}))[1d:5m])`.
The first version of this file, and the production line of `SCOREBOARD.md`,
averaged each session's series over the time it existed and then added them up,
which counts sessions that never ran together. It overstated every group by up
to seven times. `perf-shim` found it.

## What was found first

- **The CPU attributed to the daemon was mostly not the daemon.** The `daemon`
  process group counted the CPU of children that exit between two samples. One
  daemon's group stood at 175 s while its own process had used 29 s. In a 45 s
  window the daemon itself used 3.5 s, about 0.08 cores.
- **The tools the daemon starts are mostly tests.** In that window, test
  binaries, `testrun`, `go` builds and the linker used nearly all of it, and git
  about 1 s. Both groups sit near zero in hours without tests. The daemon's group
  of 0.66 cores and its tools' 0.86 are therefore mainly the test areas' work.
  This is one 45 s sample plus hourly history.
- **Fixed 2026-12-23 (`perf-cpu-attribution`):** every group is now its process
  alone, and what a process runs is in its `_tools` group, the daemon's split by
  the `tool` label into tests, builds, git, other and unsampled. The old figures
  also counted part of a tree twice when it ended between two samples. History
  before the fix stays inflated: `skills/zettel-metrics/CATALOG.md`, "Process
  groups", says what may be compared.
- **More than half of the store's database is a write ledger**, 2.2 of 3.8 GB.
- **88% of the daemon's state database is free pages**, 2,957 of 3,355 MB.
- **The metrics store was outside every process group** (now `metrics_store`) and
  holds 2.1 GB, of which 1.5 GB can be reclaimed.
- **Already fixed, not to be repeated:** a page reopened its stream over 100 times
  a second during a handover, which made 1.3 million `ClientLog` calls in one hour
  (`handover-page-reopen-loop`, landed 2026-12-23).

## The list, ranked, with a measurement for each

Latencies are p50 and p95 over 14 days unless stated.

| # | What | Measured | Team |
| --- | --- | --- | --- |
| 1 | Opening, creating and resuming a workspace | open 2 s and 7.2 s (opens are rare: 15 in 14 days); create 3.8 s mean over a day, its worktree 1.5 to 5.7 s; an ordinary resume 0.35 s for a small conversation and about 3.5 s for one of 199 MB, about 2 s of that our shim reading the transcript. The 22 s p90 of the phase `vendor` is starts that compacted the conversation first, which the metric counts there | `perf-workspace-open` |
| 2 | Switching workspaces, first and repeated, and page load | first 0.61 and 1.49 s; repeated 0.08 and 0.40 s; page boot 0.20 and 0.84 s | `perf-switching` |
| 3 | Editor stalls and input wait | stalls 0.09 and 0.49 s, 5,922 of them; input wait 0.22 and 0.47 s; elisp reload 3.9 and 9.7 s. By culprit over 7 days: 908 s unattributed, 266 s charged to the stall sampler itself, 55 s to byte-compiling | `perf-emacs` |
| 4 | Sending a prompt, to the echo and the first output | echo 0.03 and 0.22 s; `SubmitPrompt` 0.06 and 0.41 s (7 days); first output 1.8 and 18.8 s, mostly the vendor | `perf-prompt-path` |
| 5 | Drawing the feed as a turn streams | page stalls 0.20 and 0.98 s, 5,194 of them; the worst minute spent 4.8 s drawing 338 feed pushes, 14 ms each, on a page that was not shown | `perf-webapp-feed` |
| 6 | Memory of a session: shim and vendor process | each about 113 to 125 MB for the shim and 210 to 260 MB for the vendor, resident; 14 sessions up on average over 7 days, 12 of them in the hours remote control held any; footprint over 7 days 1.7 GB for shims and 2.3 GB for their tools, 3.0 and 3.7 GB at the 95th percentile | `perf-shim` |
| 7 | The daemon's state database | one connection for everything; promoting race findings held it 0.55 to 1.5 s, 35 holds past 250 ms in one log; 320 MB of durable feed rows, the largest 6.6 MB; faults 28 MB | `perf-daemon-state` |
| 8 | The record store | 7.6 million ledger rows, 5,000 to 15,000 more an hour; 8 to 10 GB written to disk a day; nearly every log record is a checkpoint; 0.2 GB footprint | `perf-store` |
| 9 | Web content memory | 1.4 GB on average over 7 days for about 8 processes, 2.7 GB at the 95th percentile; graphics process 0.14 GB | `perf-webapp-memory` |
| 10 | View resolvers, connect server, logging, the daemon's heap | the daemon's own CPU about 0.08 cores, 28 MB/s allocated, 958 goroutines, footprint 0.66 GB on average over 7 days, 1.1 GB at the 95th percentile; `ClientLog` 4,000 to 6,000 calls in a working hour | `perf-daemon-views` |
| 11 | The sidecar | 0.025 cores and 3.2 kJ a day, close to the daemon group's 4.0 kJ; 1,305 of 4,000 records are one operation, `hold-spool` | `perf-sidecar` |
| 12 | Merge queue outside its tests, git, and the daemon's start | `GetMergeQueueStatus` 51 s a day, p95 0.20 s; rebasing 4.7 s and committing 6.7 s p90; cold start to serving 2.1 s mean, a successor's 1.6 s | `perf-merge-and-tools` |
| 13 | Metrics store, watcher, logs | above; the watcher logs an ERROR every 5 s while no daemon is up | implementers sent by the area lead |
| 14 | Logs, disk writes and disk space | read 2026-12-24 for the day before, a day with an outage in it: 2.6 GB of log records were written, 75% of them repeats, into files holding 4.7 GB, among them 1.6 GB of the daemon's per-workspace logs, about 1.3 GB of Emacs's and 0.5 GB of the webapp's; processes wrote 66 GB (store), 15 GB (daemon) and 1.1 GB (shims), and read 56 GB (shims), 43 GB (daemon), 27 GB (store) and 15 GB (sidecar). That is far above the six days before it: the store wrote 1 to 8 GB on five of them and 35 GB on one, the shims read 0.2 to 11 GB and the daemon 1.5 to 16 GB. The runtime's directory holds 35 GB, 5.6 of it logs, and an older `~/.cache/zettel` another 10 | `perf-logs-and-disk` |
| 15 | Starting the app, and the small services | nothing measures the time from opening the app to a usable window; the learn, login, wifi, resources, news, chess board and tests services, the launcher and their energy were never looked at one by one (the resources service reads 5 GB a day) | `perf-startup-and-services` |

Deploys and the handover belong to `deploy-optimization`. `perf-merge-and-tools`
reads what it did and does not repeat it.

### Checked for gaps on 2026-12-24

Every daemon call was ranked by the time it took over a day and over the 13 days
before.

- **Slow by design, left alone**: `SetWorkspaceModel` (over 10 s at the median)
  compacts the conversation before it changes the model. `SetEffort` (2.8 s at the
  median that day, under 1 ms on the days before) waits for the running turn to end
  or for a new workspace's session to start. That day it was mostly agents creating
  workspaces.
- **Given an owner**: `AdoptHostWorkspace`, 0.54 s and 2.4 s, to `perf-switching`;
  `FinishWorkspace`, 0.07 s and 0.62 s, and 0.21 s and 1.9 s on the busy day, to
  `perf-workspace-open`; `UpdateMergeQueue`, 0.35 s and 0.91 s, to
  `perf-merge-and-tools`.

### What the teams found on 2026-12-24

Each team's own document holds the detail and how it was measured.

- **Disk reads.** The daemon's 44 GB are nearly all the state database, about two
  thirds of it one scan of the open faults, run once per queued merge at every change
  of the queue (`open-faults-index` ends it). The shims' 56 GB are nearly all the
  transcript backup comparing whole files at every turn's end. The sidecar's 15 GB
  are mostly a rescan of 8,440 files every 30 s.
- **The daemon.** 82% of what it allocates is the sidebar drawn whole for changes it
  does not show. A daemon that has handed its workspaces over drops nothing: 1,046 MB
  of live heap.
- **The queue.** Redrawing it holds up the merge itself, about 2 s each time with 70
  waiting.
- **The app's start** took 6.2 s from opening it to a drawn page, 2.4 s of that the
  owner's own Emacs configuration.
- **Web pages.** A hidden page never gives its freed memory back, because WebKit takes
  it for visible: about 170 MB, and 123 once it has left its window for 6 s.
- **Not worth doing.** The learn, login, wifi, news and tests services and the
  launcher (6 to 30 MB each, idle). An instruction to agents not to search the whole
  disk: 28 of 37,822 commands in a day did, about 20 minutes in all, so they do not
  explain the 590 GB that sessions' tools read in five hours. What does is not known.

### Calls that answer for a workspace another daemon serves

`fork-across-handover` read nine places in the code where a new daemon answers from
its own empty memory while an older one still serves the workspace. None has been
seen to happen. `perf-prompt-path` fixes them in this order: first the two that can
change files under a running turn (the main checkout's fast-forward, and a one-shot
that removes another workspace's worktree as it lands), which will wait until this
daemon serves the workspace. The second replaces a rebase in another workspace's
worktree, which no request has been able to ask for since 2026-10-13. A landing still
moves its target's checkout whoever serves it, as it does with a single daemon:
otherwise one busy lead on an older daemon would stop its whole queue. Then the reads get a third answer, "served elsewhere", that every
caller must handle. The memory popup and a missed finish are left until seen.

## The teams

A lead per team, each long-lived. Slow paths that cross systems (1, 2 and 4) have
one owner from end to end, who may change any system on that path. Where two teams
meet in a file, the owner of the system reviews.

- **First wave**, evidence in hand and files apart: `perf-workspace-open`,
  `perf-switching`, `perf-emacs`, `perf-prompt-path`, `perf-webapp-feed`,
  `perf-shim`, `perf-daemon-state`, `perf-store`.
- **Second wave**, started 2026-12-24: `perf-webapp-memory`, `perf-daemon-views`,
  `perf-sidecar`, `perf-merge-and-tools`, and two for gaps found that day,
  `perf-logs-and-disk` and `perf-startup-and-services`. The first two share files
  with the first wave, so they build on its queued branches. The merge queue's
  processor time cannot be ranked before the corrected attribution is deployed,
  but its latencies can.

Files each team owns. Anyone else asks its lead first.

| Team | Owns |
| --- | --- |
| `perf-workspace-open` | `daemon/internal/{bringup,startslots,startingshim}`, creating and opening in `daemon/internal/workspace`, the shim's start |
| `perf-switching` | `lisp/{host,panels,webhost,page-unload}.el`, `webapp/src/host`, `daemon/internal/{pageheld,opentabs}`, page boot |
| `perf-emacs` | the rest of `lisp/` |
| `perf-prompt-path` | `daemon/internal/{promptqueue,shimclient}`, submitting in `lisp/input.el` |
| `perf-webapp-feed` | `webapp/src/feed`, `webapp/src/scroll.ts`, `daemon/internal/resolve/feed` |
| `perf-shim` | `agent-shim/claude/shim` past its start, `agent-shim/vendor-holder`, `daemon/internal/{cachelapse,drain,shimlife}` |
| `perf-daemon-state` | `daemon/internal/wsm` |
| `perf-store` | `agent-shim/shim-store` |
| `perf-webapp-memory` | the rest of `webapp/src` |
| `perf-daemon-views` | the rest of `daemon/internal/resolve`, `daemon/internal/{server,dlog,runtimemetrics}` |
| `perf-sidecar` | `agent-shim/claude/shim-sidecar`, `daemon/internal/sessionwatcher` |
| `perf-merge-and-tools` | `daemon/internal/{merge,gitclient,boot}` |
| `perf-logs-and-disk` | the shared logging module, each runtime's log sinks except `daemon/internal/dlog`, log retention and what the runtime leaves on disk; a noisy log call is changed by the file's owner |
| `perf-startup-and-services` | `launcher`, `emacs`, `learn`, `services`, `daemon/cmd` for the services; Emacs's own boot in `lisp/` together with `perf-emacs` |

Held by another area until it lands, so not to be edited:
`daemon/internal/wsm/{open,schema,memory}.go` (`flat-schema-creation`) and
`daemon/internal/kernelevent` with its callers `wsm/changes.go`, `rootwatch.go`,
`heldingress` and `rollout` (`cheap-test-harness`), and
`agent-shim/claude/shim-sidecar/{cycle,internal/discover/change}.go` (`test-waits`).

`test-waits` owns replacing the sidecar's one-second poll with a kernel watch per
file. It measured records, answer text included, picked up a median 0.52 s and up
to 1.1 s after the vendor writes them, and aims for under 0.05 s. `perf-sidecar`
does not repeat that.

What the second wave needs from the first:

- `perf-webapp-memory`: `perf-switching` keeps a page's drawn layers for three
  minutes after it is left (about 22 MB of graphics each, a 2026-11-30 figure), for
  the few most recently left pages only. A repeated switch falls from 54 to 32 ms,
  and 84% of returns come within three minutes. The layers are part of the switch's
  budget, not memory to win back. `perf-webapp-feed`'s implementers also edit
  `webapp/src/rpc/{page-streams,streams}.ts`, `webapp/src/bubble/body.ts` and
  `webapp/src/metaprompt-tree.ts`.
- `perf-merge-and-tools`: `ready-made-worktrees` edits worktree creation, moves and
  switches in `daemon/internal/gitclient`, with `owedworktrees` and `worktreereap`.
  `lead-prompt-pause` edits `daemon/internal/merge` (`queue`, `standingchecks`,
  `deploycheck`, `production`, `productionpause`) and `gitclient/gitclient.go`.
- `perf-daemon-views`: `emacs-stream-at-handover`, `prompt-stage-timing` and
  `classifier-ready-process` edit much of `daemon/internal/server`, and
  `prompt-stage-timing` edits `daemon/internal/runtimemetrics`. `test-builds` lands
  one client type for every forwarded call in `server/forward.go`
  (`land-forward-client`). A request field that names a workspace must be routed or
  declared, or `TestEveryWorkspaceACallNamesHasARule` fails.
- `perf-webapp-memory`: `prompt-stage-timing` edits `prompt-echo`, `first-text`,
  `main`, `lifecycle/lifecycle` and `held/section` in `webapp/src`.

Not to be used as a baseline, for any team: Emacs and web page numbers from 21:38 on
2026-12-23 until the editor's link has moved to a new daemon (zero means not
measured), and Emacs and daemon numbers from 23:08 to 23:39 that night (a request
loop). Processor time from before `perf-cpu-attribution` cannot be compared with
later figures.
The footprints of the sidebar and host pages from 01:14 on 2026-12-24, until Emacs's
link moves to a new daemon, are of pages that receive nothing.

A web page's memory reads higher in a window that is not the active one: WebKit then
runs no idle garbage collection and keeps up to 100,000 removed nodes a document. Every
measurement says which it was (`perf-webapp-memory`, 2026-12-24).

## The goals

Chosen by the area lead as a floor. Each team sets its own at least as high, and
raises them as it learns. All are read from the metrics store over days of real
use, by deployed version.

| What | From (p95 unless stated) | Goal |
| --- | --- | --- |
| Repeated switch | 0.40 s | 0.10 s |
| First switch | 1.49 s | 0.30 s |
| Page boot | 0.84 s | 0.25 s |
| Workspace open | 7.2 s | 1 s |
| Prompt echo | 0.22 s | 0.05 s |
| Editor stalls | 5,922 in 14 days | a tenth as many, none over 0.25 s |
| Page stalls | 5,194 in 14 days | a tenth as many |
| Shims and their tools, mean footprint over 7 days | 4.0 GB | half per session; `perf-shim` sets the figure |
| Web content, mean footprint over 7 days | 1.4 GB | 0.7 GB |
| Daemon, mean footprint over 7 days | 0.66 GB | 0.25 GB |
| Store database | 3.8 GB | 1.5 GB |
| State database | 3.4 GB | 0.3 GB |
| Log bytes a day | 2.6 GB on 2026-12-23, 0.37 GB on 2026-12-21 | 0.12 GB on a working day, with nothing lost that a diagnosis needs |
| Written to disk by the runtime itself, a day | 82 GB on 2026-12-23, 2 to 41 GB on the six days before | 2 GB on an ordinary day, and no more than a few times that on a busy one |
