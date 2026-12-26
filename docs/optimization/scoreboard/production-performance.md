# 9. Production performance: results

## Area 9, assessed on the live system

Read on 2026-12-26 between 09:55 and 10:10, after each team's last deploy. Each team judged its own
goals, and the area lead judged `perf-switching`, `perf-store` and `perf-sidecar`. Where a section below
says nothing was read live, this table holds it. Most windows are hours long, and other teams' landings
share them, so a gain is not all one team's.

| Team | Goal | Verdict | Live, before to after |
| --- | --- | --- | --- |
| `perf-switching` | Repeated switch p95 0.10 s | Not met | 0.45 to 0.17 s (169 and 29 switches); 24 of 29 under 0.10 s |
| | First switch p95 0.30 s | Too early | 0.98 to 0.63 s without the spare page (61 and 15); 0.295 s with it (4) |
| | Page load p95 0.25 s | Not met | 4.7 s on the busy 2026-12-25 to 0.49 s (2,062 and 166); median 0.20 s |
| `perf-store` | Database under 1.2 GB | Not met | 5.30 to 2.83 GB; about 2.0 GB expected of the rewrite on 2026-12-29 |
| | Ledger under 100,000 rows | Not met | 9.5 to 1.32 million rows |
| | 100 KB written per commit | Not met, close | 350 to 106 KB (22 minutes) |
| | Under 1 GB written on an ordinary day | Too early | no full day since |
| | WAL under 64 MB | Met so far | 788 to 61 MB at most |
| `perf-sidecar` | Idle under 0.001 cores | Too early | no idle hour since the last landing; the quietest 10 minutes of the night before it read 0.005 |
| | Reads under twice what the vendor wrote | Too early | 15.5 GB a day to 2.6 GB in 6 hours; the vendor's bytes are not measured |
| | Under 27,000 log records a day | Not met | 9,198 in half an hour, 4,608 of them `shell-run-claim` |
| | Full scan under 20 ms of CPU | Met in a bench | 18 ms; live only its wall time is stored, 46 ms at the median |
| | Under 50 MB read after a restart | Not met, close | 215 to 243 MB, to 54 and 58 |
| `perf-emacs` | Under 300 stalls in 14 days | Not met | 78 to 27 an hour with the display on; 9.4 to 2.6 s held an hour |
| | None over 0.1 s in use | Not met | 14.7 to 9.1 an hour; the longest 20.8 to 0.28 s |
| | None over 0.25 s at startup | Too early | no start since |
| | Reload holds under 0.05 s | Not met | 0.9 to 9.6 s, to 0.48 s at the median |
| | Under 5% of stall time unnamed | Not met | 23 to 22% |
| | Input wait p95 0.1 s | Not met | 0.87 to 0.78 s |
| `perf-webapp-feed` | A tenth as many page stalls | Too early, past it so far | 15.1 to 0.7 per 1,000 pushes with the screen on |
| | No stall over 0.25 s from the feed | Too early, none so far | 564 to 0; the longest 47.6 to 0.16 s |
| | Unshown drawing at a twentieth | Not met | 7.75 to 2.06 ms a push, a quarter |
| | One push of a long response under 4 ms | Too early | the live record holds neither a row's length nor its kind |
| | Stalls of 0.1 s name their cause | Met | 0 of 1,569, to 865 of 881 |
| `perf-prompt-path` | Prompt echo p95 0.03 s | Not met | 0.22 to 0.135 s (414 and 26); median 0.032 |
| | A held prompt drawn p95 0.03 s | Not met | 0.215 s at worst of 5, to 0.091 (7) |
| | Classifier p50 0.8 s | Too early | 1.7 s (25), to 0.96, 1.09 and 1.34 for the user's 3 prompts |
| | Row drawn to the shim holding the turn p90 20 ms | Not met | 241 to 80 ms; the user's own prompts 89 to 36 |
| | `SubmitPrompt` p95 0.05 s | Not met | 1.78 to 0.96 s; the vendor queues the prompts agents send |
| | First output, shim to drawn, p95 0.05 s | Not met | not measured before; 0.088 s |
| `perf-webapp-memory` | All pages together under 0.7 GB | Not met | 1.58 GB (12-17 to 12-23) and 2.32 GB (the day before its landing) to 3.01 GB in the 2 h after, with 5 page reloads in them |
| | A page not shown under 125 MB | Not met | 169 to 214 MB when hidden over 10 minutes; none of 371 readings under 125. The 61 MB saved shows only in a bench |
| `perf-workspace-open` | Worktree step p50 0.1 s, p95 0.7 s | Not met | p50 3.2 to 2.1 s, not by our work: `ready-made-worktrees` never landed |
| | Open p95 0.5 s | Not met | p50 2.6 s, p95 27 s |
| | Create with a given name p95 1 s | Not met | p50 2.9 s, p95 61 s |
| | A create after its worktree p50 0.3 s, p95 0.8 s | Too early | 0.75 s to 0.44, 0.51 and 1.17 s (3 creates) |
| | A name in 1 s at p50 | Too early | none asked for from the editor since |
| | Transcript read 0.25 s at 199 MB | Met | 2.3 to 5.7 s, to 0.26 s at 278 MB and more |
| | Small resume 0.35 s | Not met | 0.51 s at p50 |
| `perf-daemon-state` | No write holds over 50 ms | Not met, close | 0.13 to 0.05% of writes; over 250 ms, 69 to 0 |
| | No read waits for a write | Not met, close | reads waiting over 50 ms, 0.48 to 0.03% |
| | State database under 0.1 GB | Not met | 3,355 to 187 MB |
| `perf-daemon-views` | Mean footprint 0.20 GB over 7 days | Not met | 0.88 to 0.38 GB, mostly not by our work |
| | Allocation 3 MB/s while working | Not met | 42 to 10 MB/s |
| | Allocation 0.2 MB/s while idle; a left-behind daemon under 100 MB of heap; one render a queue change | Too early | not read live |
| `perf-merge-and-tools` | Half the landing time outside tests | Met, partly by batching | 100 to 41 s a branch |
| | Queue status p50 0.02 s, p95 0.05 s | Not met | 0.042 / 0.436 to 0.057 / 0.225 s |
| | A queue change's work does not grow with the square of the line | Met | 504 store calls to 19, by a test |
| | No git process started twice for one answer | Not met | about 9,900 processes an hour |
| `perf-shim` | Idle session under 100 MB | Not met | 163 to 136 MB; the vendor process and helpers alone hold 81 |
| | Shim under 40 MB idle | Not met | 84 to 55 MB |
| | Shim under 55 MB after a day | Too early | none has run a day since |
| | All sessions under 1.5 GB | Not met | 2.8 to 2.6 GB |
| `perf-startup-and-services` | App open to page drawn in 1.3 s; 0.3 s extra with no daemon | Too early | no start since; a miss is likely with the owner's own configuration |
| | Resources service reads under 1 GB a day | Not met | 922 to 272 MB an hour |
| | Other small services under 0.1% of a core | Met | unchanged; `tests` read 0.11% with busy hours included |
| `perf-logs-and-disk` | Logs under 120 MB a day | Not met | 115 to 65 MB an hour, mostly not by our work |
| | Worst hour under 100 MB | Not met, close | 1,378 to 109 MB |
| | `state/logs` under 1 GB | Not met | 7.84 to 7.68 GB; about 4.5 GB expected by 2026-12-27 |
| | Every directory pruned or bounded | Not met, one left | deploy staging |

Met 7, not met 39, too early to say 14, of 60. Since the reading:

- `ready-made-worktrees` landed at 10:57 the same day, so the worktree step's figures are from before it.
- Deploy staging has been bounded since 10:49: the daily sweep removes it after five days.
- What else was built on these verdicts, and what to read again, is in `AREA9-REMAINING.md`.

## The area as a whole

Workspace `production-performance`.

**Goals.** Repeated switch p95 0.40 to 0.10 s; first switch 1.49 to 0.30 s; open 7.2 to
1 s; prompt echo 0.22 to 0.05 s; a tenth of the editor and page stalls; memory per open
session halved; the full list is in `PRODUCTION-PERFORMANCE.md`.

**Landed.** Every team's first list, by 2026-12-26; the sections below say what each
was.

**Measured.** Baseline read 2026-12-23. The verdicts are in the table above. The daemon
group's 0.66 cores in the baseline (`README.md`) is mostly short-lived test tools: the
daemon's own process used about 0.08 in a 45 s sample.

## Switching

Workspace `perf-switching`.

**Goals.** At the 95th percentile: a repeated switch under 0.10 s, from 0.40; a first
switch under 0.30 s, from 1.49; a page load under 0.25 s, from 0.84. Read from
`zettel_latency_seconds` for `switch_repeat`, `switch_first` and `page_boot`; the
starting figures are 14 days to 2026-12-23.

**Landed.** The feed's boxes measured in one pass a frame; the four pages left last keep
their drawn layers for at most three minutes (about 22 MB of graphics each, so at most
about 88 MB); what comes into view counts only on a page being shown; one spare page,
loaded for no workspace, which the next first switch takes (`SPARE-PAGE.md`; about 57
MB)

**Measured.** In the switch bench (WebKit without Emacs, four served pages, load about
15, 2026-12-25), p50 / p95: a first switch 461 / 535 ms to 321 / 419 (20 each), its rows
placed to painted 244 / 278 to 116 / 154; a repeated switch 52 / 72 ms to 33 / 50 (40
each). The spare page, 20 first switches a case, without and with one ready: before it
was built (2026-12-25) the whole switch 296 / 356 to 165 / 200; as built (2026-12-26, on
a locked screen, so nothing painted) the switch to its rows placed 212 / 347 to 48 / 62.
Not kept: descriptors built on first use, which only moved the work. Not yet read from
the metrics store.

## Opening: summaries at a start

Workspace `perf-workspace-open`.

**Goals.** No session start waits on another's summary.

**Landed.** `short-chats-skip-summary`, 2026-12-24: a start that compacts first gives
its vendor-start slot to the next in line once its summarizer's process is up, and takes
it back before its own session starts.

**Measured.** A summary's slot was held for the whole summary: 13 to 24 s (p50 17.0 s
over 32 recorded one-part summaries). It is held now only until the summarizer's process
opens: 0.25 to 0.5 s in probes, at a host load of 42 to 76. In 28 days of daemon logs
before (2026-11-26 to 12-24), 61 starts waited 2 s or more for a slot, and 4 of them
overlapped another workspace's summary, for 10.5 to 19.0 s; one of the four slots was
the most summaries ever held at once, so this is the most those 4 could have gained.
Live starts after the landing are still to be read from `the summarizer's process is up`
in the daemon's logs. Not covered: the second and later parts of a conversation over
360,000 characters start their process outside the slot. Turning the summarizer's
thinking off was measured and left alone: 3.6 to 6.1 s faster on five short
conversations, but the kept summary was 9 to 26% shorter and never the better one of six
pairs judged blind.

## Opening: resume reads

Workspace `perf-workspace-open`.

**Goals.** The shim's own part of a resume under 0.25 s at 199 MB, and no 0.5 s step
while an MCP server connects.

**Landed.** `faster-resume-reads`, 2026-12-23: a start reads a transcript's end and
scans its bytes once, and MCP settling polls from 25 ms.

**Measured.** Transcript steps (facts, repair, title) timed alone, before then after,
three alternating runs each, on a host at load 26 to 28: 199 MB with 100 MB of subagents
2.3 to 5.7 s (2.4 to 2.8 CPU-s) before, 0.14 to 0.15 s (0.16 to 0.17 CPU-s) after; 5 MB
53 to 267 ms (0.06 to 0.09 CPU-s) before, 5 to 6 ms (0.01 CPU-s) after. Settling: 19 of
20 waits took one 0.5 s poll before; 0.025 s is the least now. Live starts after the
landing are still to be read from the `session started` record.

## Opening: what a start is measured by

Workspace `perf-workspace-open`.

**Goals.** An open in 1 s at p95 and a create in 0.5 s, each step of either readable
from the store. This change moves no time; it says where the time went.

**Landed.** `session_start`'s phase `compaction` and cause `compacted`;
`zettel_workspace_step_seconds`, one observation per step of a create or open and one
for the total they add up to.

**Measured.** The same 36 resumes of the 7 days to 2026-12-23 20:35, 4 of which
compacted. `vendor` for `resume`, p90: 22.3 s before; at most 3.6 s with those 4
summaries (18.2 to 25.4 s each, from their log records) taken out as the new phase does,
leaving 2.8 to 3.1 s in each; the daemon's own reads around the call, which leave
`vendor` too, were not stored apart before. `total` for `resume`, p90: 22.3 s before;
6.6 s after, only because the 4 that compacted now count under the cause `compacted`; no
start got faster. Steps of a create or open: none stored before; read
`zettel_workspace_step_seconds` from this change's deploy on.

## Opening: the name

Workspace `perf-workspace-open`.

**Goals.** An unnamed create from the editor waits under 1 s for its name at p50.

**Landed.** The naming process starts when the create prompt opens
(`ReportCreatePrompt`), and the brief asks for a second, shorter name so a name of five
words costs no retry.

**Measured.** Question to answer, the daemon's own command line, cold and ready
alternated, 2026-12-24. Load 108 to 151, six each: 4.04 s to 0.90 s at the median. Load
63 to 77, three each: 2.47 s to 0.64 s. Answers refused, 103 real commissions: 9 before,
0 after. Before, in the logs of 2026-12-17 to 23: 75 creates, first answer 1.96 s at p50
and 2.90 s at p90, 11 of them refused and asked again for another 1.1 to 3.1 s. The live
figure is still to be read, from the `process` field of the `daemon.workspace.naming`
records.

## Opening: the goals

Workspace `perf-workspace-open`.

**Goals.** Worktree step of a create or open: p50 under 0.1 s, p95 under 0.7 s. Create
with a given name: p95 under 1 s. Open: p95 under 0.5 s. Resume: our own part under 0.25
s at 199 MB, and 0.35 s in all under 5 MB.

**Landed.** The changes in the four sections above and the two below.

**Measured.** Before, 2026-12-21 to 23, from the logs: worktree 0.9 to 6 s over 76
creates (9.1 s once); naming call 1.0 to 2.5 s; the rest of a create about 0.85 s; an
ordinary resume 0.35 s under 5 MB and about 3.5 s at 199 MB. The 22 s p90 of resumed
sessions is a compaction counted as the vendor's start. Not worth doing: turning off the
thinking in a compaction's summary saved 3.6 to 6.1 s on five short conversations and
nothing on a long one, but a blind reading of the six pairs preferred the summary with
thinking in five and the one without in none (`short-chats-skip-summary`, 2026-12-24,
one run each).

## Opening: a create after its worktree

Workspace `perf-workspace-open`.

**Goals.** Our own part of a create once its worktree exists: p50 under 0.3 s and p95
under 0.8 s, so a create with a given name takes under 1 s at p95 on a quiet machine,
the vendor's 0.5 s included.

**Landed.** The shim spawned beside the create's own work, one roster draw for each
create and one read for the draws that wait together, a fresh session's start that no
longer asks the store for open work, and node's compile cache for the shim.

**Measured.** Before, over 48 creates from 2026-12-23 20:20 to 2026-12-24 01:20 at a
load of about 40, the whole time after the worktree: p50 1.59 s, p90 3.56 s, slowest
5.35 s. After: not measured before it landed; `zettel_workspace_step_seconds` holds
creates from before and after its deploy. The store's answer a fresh start no longer
waits for: p50 0.03 s, p90 9.1 s, slowest 26.8 s over 44 creates at a load of 40 to 120.
The compile cache, 25 alternated pairs at a load of 87 to 115: a shim's boot 0.237 to
0.207 CPU-s at p50 and 0.296 to 0.231 s of wall time at best, its p50 wall time lost in
noise; loading the agent SDK 64 to 43 CPU-ms and 96 to 62 ms of wall time at p50; 24.0
MB idle both ways, for 1.24 MB of disk.

## Opening: ready-made worktrees

Workspace `perf-workspace-open`.

**Goals.** A new or reopened workspace's worktree step for this repository: p50 under
0.1 s and p95 under 0.7 s.

**Landed.** A worktree made ahead of time and taken (`daemon/internal/readyworktrees`),
and four checkout workers for one still made on demand.

**Measured.** On one clone of this repository, 11 interleaved rounds at a load of 26 to
30 on 2026-12-23: `git worktree add` as before, p50 1.46 s, slowest 3.39 s. Taking a
ready one, p50 0.26 s, slowest 0.49 s, and 0.10 s in the 4 least disturbed rounds.
Making one with four workers, p50 0.84 s, slowest 2.86 s. In production before: 0.9 to 6
s over 76 creates to 2026-12-23, and 2.1 s at the median and 53 s at p95 over 81 creates
and opens from 2026-12-25 19:57 to its landing. After: read from
`zettel_workspace_step_seconds`, `taken` beside `made`, a day or more from its deploy,
for each quantile: `histogram_quantile(0.95, sum by (le, worktree)
(increase_pure(zettel_workspace_step_seconds_bucket{step="worktree",outcome="ok",held="none"}[7d])))`
through `/zettel-metrics`' `--query`. How often a create finds one:
`zettel_ready_worktrees_total`, `taken` over `taken` plus `missed`. Costs 152 MB of disk
for each ready tree, two for each repository that had a worktree made in the last day.

## Prompt path

Workspace `perf-prompt-path`.

**Goals.** Echo p95 0.03 s from the send command; held prompt drawn p95 0.03 s;
classifier verdict p50 0.8 s; row drawn to the shim holding the turn p90 0.02 s;
`SubmitPrompt` p95 0.05 s; first output, shim to drawn, p95 0.05 s.

**Landed.** Closed on 2026-12-26. A lead's prompt starts no process; a classifier
process is ready while the person types; the shim finds a prompt without parsing the
conversation; a prompt that takes a one-shot back no longer waits for the sidebar's
draw; the shim's write to the store has a time limit; and the faults found in handovers,
held prompts and retries are fixed.

**Measured.** No goal is met; five are nearer or newly measured, one is too early to
call. Live, before then after: echo p95 0.22 to 0.135 s (26 echoes), typical 0.032 s.
Row drawn to turn held, p90, 241 to 80 ms, the user's own 89 to 36 ms. `SubmitPrompt`
p95 1.78 to 0.96 s, p90 0.80 to 0.19 s. A user's verdict 1.7 to about 1.1 s (3 samples).
First output p95 0.088 s, held prompt 0.091 s (7), neither measured before. Windows and
what holds the rest: `PROMPT-PATH.md`, "Goals".

## Feed drawing

Workspace `perf-webapp-feed`.

**Goals.** A tenth as many page stalls, none over 0.25 s from the feed; feed drawing on
unshown pages a twentieth; one push of a long response under 4 ms; every stall over 0.1
s names its cause. See `WEBAPP-FEED.md`.

**Landed.** A composer edit that does not move the highlighted branch touches no row and
writes no INFO record. A push of a growing tree draws only what it changed. Only the
mentions whose targets moved are linked again. A page stall says what blocked the page.

**Measured.** Before, three days to 2026-12-23: 335 stalls, 151 s blocked, 11.4 s at
worst; feed drawing 227 s, 186 s of it unshown, 4.7 ms a push; 102,073 composer pushes
in 7 days. In headless WebKit, one run each: a push of a 78-branch tree 12.1 ms to 2.2,
a push of mention targets 740 to 900 ms to 1 to 7. After, on the live system: not read
yet.

## Web page memory

Workspace `perf-webapp-memory`.

**Goals.** Zettel's web pages together under 0.7 GB on average, from 1.4 (p95 2.6, over
6,060 samples of 2026-12-17 to 2026-12-23), with no switch slower. A page not shown
under 125 MB.

**Landed.** Every document frees the children it redraws over, of which the installed
WebKit otherwise keeps up to 100,000 nodes while the page's window is not the active one.

**Measured.** A 50-row page in an inactive window after 1,200 pushes, after a full
collection: 226 MB to 165 MB and 75,498 listeners to 522, for 8.0 and 8.1 s of CPU. In
the active window it changes nothing. Isolated runs on 2026-12-24, on a loaded machine.
Not yet read from the live pages, whose largest hold few leaked nodes: most of their
size is garbage a hidden page never gives back.

## Editor stalls

Workspace `perf-emacs`.

**Goals.** stalls 5,922 in 14 days to under 300; none over 0.1 s in use, 0.25 s at
startup; reload freeze 0.9 to 9.6 s to under 0.05 s; under 5% of stall time without a
name; input wait p95 0.47 s to 0.1 s.

**Landed.**

- Item 1, the elisp reload (`precompiled-elisp-reload`, 2026-12-23).
- Every stall named by what held the editor (`attribute-editor-stalls`), the host's
  sleep taken out.
- Roster and host pushes (`cheap-roster-pushes`): a push costs what it changed, tabs and
  pages are made in later turns, a dial never holds the editor.
- Second round (2026-12-24): a key in the composer (`cheap-composer-keystrokes`), the
  idle editor (`quiet-idle-editor`), opening a workspace (`workspace-open-latency`), the
  first idle run of a start (`first-hooks-in-pieces`).

**Measured.**

- In an isolated batch Emacs, both on 2026-12-23 at 22:20, host load 30: the piece that
  holds the editor, 880 ms, 203 MB and 7 collections, then 480 ms of compiling in
  slices, to 17 to 23 ms, 1.7 MB and none. Reading the compiled code before it, slices
  of 10 to 16 ms, one of 34 ms with a collection in it. A push that changes nothing, the
  same 880 ms to 2 ms. A start's module load, 860 ms of CPU and 205 MB to 214 ms and 30
  MB. Not yet read from production.
- Before: 1,280 of 1,697 s had no true name (2026-12-15 to 2026-12-23). After: not
  measured until a day of use; read `bin/logs.sh --stalls --since 24h`. Cost: 1.6 to 2.2
  us for each timed piece of work, from 0.6 us.
- Isolated byte-compiled batch, 2026-12-23, load near 25, 91 rows and 67 tabs. One row
  changed, bytes to hooks: 0.4 ms and 146 KB to 0.15 ms and 22 KB. Whole roster: 2.6 ms
  and 2.0 MB to 2.2 ms and 1.4 MB. A call to a daemon that accepts nothing: 7.8 s held
  to 1 ms. Live numbers after the deploy: not read yet.
- Batch Emacs, 2026-12-24. A key in a 10,000-character line: 2.47 ms and 167 KB to 0.20
  ms and 9.8 KB. A tab bar render: 1,092 us and 465 KB to 379 us and 238 KB, and none on
  a clock. A workspace torn down: 7.2 ms to 2.1 to 2.4 ms. The first idle run held the
  editor 0.6 to 1.8 s in one piece at each of 16 starts, now one function a turn. Not
  yet read from production.

## Starting the app, and the small services

Workspace `perf-startup-and-services`.

**Goals.** App opened to a page drawn in 1.3 s, from about 3.9 s without the person's
own Emacs configuration (6.2 s with it, 2026-12-23 19:34). No more than 0.3 s extra when
no daemon runs, from 1.5 to 2.5 s. The resources service reads under 1 GB a day, from
5.2.

**Landed.** `app-open-timing` and `zettel-emacs-init-time`, 2026-12-26 at 08:15: the
start is timed from the app being opened, the daemon is started beside Emacs, a sweep
keeps its day across restarts, and the plain Zettel Emacs loads its own Lisp faster.

**Measured.** No start had been read live by 2026-12-26 10:10. The rest is in
`STARTUP-AND-SERVICES.md` and `ZETTEL-EMACS-INIT.md`.

## Sessions

Workspace `perf-shim`.

**Goals.** One idle session (shim, vendor process and helpers) under 100 MB, from about
210, and 5 processes, from 8. Its part that is ours, everything but the vendor process,
under 45 MB, from about 125. A shim under 40 MB idle, and under 55 MB after a day's
work. All sessions together,
`avg_over_time((sum(zettel_process_footprint_bytes{process=~"shim|shim_tools"}))[7d:5m])`:
under 1.5 GB, from 3.8.

**Landed.** The shim's launch settings and an ASCII bundle; the shim holds its own
locks; the vendor holder reuses its buffers; no reading of a transcript holds the whole
file; a turn's backup compares its copy's end; a changed skill loads into the running
session.

**Measured.** A shim with the agent SDK loaded, idle: 86 MB to 38 MB. After 160 turns on
the mocked vendor, then idle: 160 MB to 51 MB, for 3.35 s and 3.49 s of CPU. Two
`shim-lock` processes a session (3 MB each) to none. A `vendor-holder` after 5,000
messages: 8.6 MB to 3.9 MB. Reading a 202 MB transcript: a compaction's peak 829 MB to 7
MB, the index each session builds 632 MB to 26 MB, a fork 1,264 MB to 547 MB. Isolated
runs on 2026-12-23. Live on 2026-12-23 at 23:12 over 62 sessions, with only the lighter
shim deployed: a new shim 58 MB (median and mean), an old one 102 MB; a session 164 MB
and 7.2 processes. The vendor process, 65 to 126 MB live, is the vendor's own heap: no
runtime setting or launch flag tried lowered it, and at 85 MB on the mean it alone
nearly fills the 100 MB goal. Disk, over the day to 2026-12-24 01:00: the shims read
59.5 GB, up to 45.7 of it comparing backups at 1,788 turn ends; comparing the whole once
per shim and then the end leaves 14.6. Restarts over the same day: 124 shims replaced
for a changed skill, of 576 starts, to none (a reload in place takes 7 to 99 ms,
isolated). Live figures after the landing are still to be read.

## Sidecar

Workspace `perf-sidecar`.

**Goals.** The sidecar idle under 0.001 cores, from 0.027. Its disk reads under twice
the bytes the vendor wrote, from 15.5 GB a day. Under 27,000 log records a day, from
about 274,000, with no fact lost. A full scan with nothing changed under 20 ms of CPU,
from 0.5 to 0.8 s. Under 50 MB read again after a restart, from up to 1.7 GB.

**Landed.** `sidecar-cheap-rescan`: the full scan, the heal check and the identity
records ask only what changed. `sidecar-lock-events`, 2026-12-26 at 04:39: a session's
start and end come from the kernel, so nothing is asked once a second while nothing
needs it, and a pickup is counted in a histogram and stated once a burst.
`sidecar-drained-stays-dropped` (04:41) and `sidecar-run-endings` (04:53) followed the
same morning.

**Measured.** A scan with nothing changed: 0.45 to 0.69 s of CPU and up to 20.1 MB read,
to 13 to 26 ms, 18 on average, and nothing read. The identity check of a tick: 2.0 to
4.8 ms of CPU to 0.8 to 1.5. Both by a program run by itself over the live tree on the
busy host, 2026-12-24, 01:34 and 02:10. The idle, daily and restart goals are not yet
read from the metrics store. The starting figures are of 2026-12-24, over 24 hours. The
list and the designs are in `SIDECAR.md`.

## Record store

Workspace `perf-store`.

**Goals.** Database 3.6 GB to under 1.2 GB; ledger 7.6 million rows and 2.1 GB to under
100,000 rows and 20 MB; written to disk 10.5 GB a day to under 1 GB a day; WAL at its
largest 788 MB to under 64 MB.

**Landed.** The ledger stops growing: a shim numbers its batches, and the ledger keeps a
stream write only once another write replaces it, unless it was progress. Fewer
checkpoints and a log that restarts, streamed fragments delivered and not stored, the
file rewritten while it serves, long frames compressed, and the run index cut to the
rows of runs.

**Measured.** 2026-12-26, before compression: database 5.30 GB to 2.83 GB in one rewrite
of 3 min 36 s, writes held 31 ms; ledger 1.32 million rows and 0.34 GB; a commit 350 KB
to 178 KB; WAL at most 61 MB in that rewrite. The database, the ledger and a day's
writes are short of their goals or not read yet (`STORE.md`, "Where it stands")

## State database

Workspace `perf-daemon-state`.

**Goals.** No operation holds the writer's connection past 50 ms, the one compaction
aside. No read waits for a write. The file under 0.1 GB, and staying there.

**Landed.** By 2026-12-26, all eight items of the ranked list in `DAEMON-STATE.md`, the
file's compaction and reads on connections of their own among them.

**Measured.** Live, 12-25 16:45 to 12-26 06:45 against 12-26 08:29 to 09:59: writes that
held the connection over 250 ms 69 to 0, reads that waited over 250 ms 2,760 to 1, the
file 3,355 to 187 MB. The rest is in `DAEMON-STATE.md`, "Where it stands".

## Daemon views: allocation

Workspace `perf-daemon-views`.

**Goals.** The daemon group's mean footprint over 7 days,
`avg_over_time((sum(zettel_process_footprint_bytes{process="daemon"}))[7d:5m])`, under
0.20 GB, from 0.66. A daemon left behind by a deploy: under 100 MB of heap once its
workspaces have moved, from 1,046. One change of the merge queue: at most one roster
render, from one for each waiting merge. Allocation while working under 3 MB/s, from 15
to 100 on 2026-12-24, and under 0.2 MB/s while idle, from 0.35.

**Landed.** No compression on the services the daemon serves.

**Measured.** Before: 4% of all the serving daemon allocated and 36 of its 347 MB of
live heap were gzip writers (one live profile, 2026-12-24). After: none by construction.
The footprint is to be read once deployed.

## Daemon views: handed-over workspaces

Workspace `perf-daemon-views`.

**Goals.** A daemon left running after a deploy holds nothing for a workspace its
successor serves for good that grows with the workspace's conversation.

**Landed.** Each holder of a workspace's state (its feed, footer, topbar, chat thread,
page topics and session watcher) drops it at the one moment after which the workspace
cannot be taken back; a page still attached keeps its view until it leaves.

**Measured.** Before, on the live system on 2026-12-24: 1,046 MB of live Go heap five
hours after such a daemon started, at about 1.5% of a core, 787 MB of it allocated under
the session watchers. After: to be read from the metrics store once deployed.

## Daemon views: roster renders

Workspace `perf-daemon-views`.

**Goals.** A fact that moves nothing the roster draws renders nothing, and one merge
queue change costs at most one render. At 180 open and 1,500 registered workspaces: one
queue change with 71 waiting merges allocates 20 times less, one workspace's status
change 5 times less.

**Landed.** The roster renders only when something it draws changed, and a render builds
only the rows that moved.

**Measured.** One queue change: 73 renders and 1,287 MB allocated to 1 render and 6.2
MB. One status change: 17.6 MB to 2.2 MB. The after figures are from an isolated profile
on 2026-12-24, taken before the last review fixes; the live figures are added after the
deploy.

## Daemon views: the views' shared locks

Workspace `perf-daemon-views`.

**Goals.** No view resolver (footer, topbar, sidebar) reads the state database under the
lock every workspace shares, and holds of 250 ms or more are on record, one record a
second at most, with the function that held it and how many came before it unrecorded.

**Landed.** The footer and topbar bind a workspace first met, and the sidebar resolves
its log sinks, before the lock, and every record a view makes under its lock is written
after the release. A log sink opens with no lock another workspace's record takes. Each
lock is timed and watched.

**Measured.** Before: 1,164 roster renders of 100 ms or more were logged in the 24 h to
2026-12-24 04:00 EST. 321 held the roster's lock 250 ms or more, 13 of them 1 s or more,
the longest 2.7 s. The records carry no host load. Those holds are the render itself, so
this change records them and does not shorten them; the section above does. The timing
costs 86 ns and no allocation a lock, at a load average of 31. After: count
`daemon.sidebar.lock_held`, `daemon.footer.lock_held` and `daemon.topbar.lock_held` once
it is deployed.

## Daemon views: restored feeds

Workspace `perf-daemon-views`.

**Goals.** Decoding a workspace's recorded rows as a daemon draws them again holds up no
other workspace's feed.

**Landed.** A feed's recorded rows are decoded before the mutex every feed shares is
taken, and the restore's record says what asked for it and what the read, the decoding
and the placing cost.

**Measured.** Restoring all 298 recorded feeds on 2026-12-24, their merges' test output
still in their rows, held the shared mutex for 1.35 s of decoding and placing, and holds
it for 0.59 s of placing; the feed with 737 rows, 132 ms to 44 ms, of which about 42 ms
is the one INFO record written per row placed. After, live: read `place_ms` on
`daemon.feed.durable` once it is deployed.

## Logs and disk

Workspace `perf-logs-and-disk`.

**Goals.** Logs under 120 MB on a working day and under 100 MB in the worst hour.
`state/logs` under 1 GB. No directory without something that prunes or bounds it.

**Landed.** On 2026-12-25 and 2026-12-26: repeats are counted and not written again, in
the Go, TypeScript and Emacs log writers; the page's and the feed's largest records are
written once; logs are aged by the daemon by their shape, not their name; deploy staging
is swept after five days.

**Measured.** Before: 371 MB on 2026-12-21 (undercounted: the daemon's central log had
rolled), 1,378 MB in the hour from 23:00 on 2026-12-23, `state/logs` 5.6 GB. Read from
the records on disk on 2026-12-24; see `LOGS-AND-DISK.md`.

## Landings and the tools the daemon runs

Workspace `perf-merge-and-tools`.

**Goals.** Halve the time a landing spends outside its tests. The merge queue's status
read under 0.02 s p50 and 0.05 s p95. No git process started twice for the same answer.

**Landed.** A merge queue's redraw runs off the merge's path, one at a time per
repository, with one read per kind of row. Store calls to redraw a line of 70 merges:
504 before, 19 after, whatever the line's length, with no batch being worked on. Rows
written by a second redraw of an unchanged line: 0. Both counted, not timed, 2026-12-24:
the 504 by reading the old code, the 19 and the 0 as
`TestARedrawsStoreCallsDoNotGrowWithTheLine` and
`TestASecondRedrawOfAnUnchangedQueueWritesNothing` assert them.
`zettel_merge_queue_redraw_seconds` measures it from its deploy on. A clean rebase in
git's object database, and a count of every git process; the table above has the live
figures.

**Measured.** Clean rebase of 10 commits, by unit test: 20 git processes before, 9
after, for any number of commits whose guessed merges hold (one more for each round of
merges a guess costs). Baseline and ranked list in `MERGE-AND-TOOLS.md`. Steps outside
tests, 2 days to 2026-12-24, 27 landings: rebasing 1,086 s, deploying 911 s, committing
465 s, awaiting a free worktree 230 s. Status read 0.043 s p50, 0.435 s p95.

## Measured and not done

**A feed restored only when somebody reads it.** The daemon draws a workspace's
recorded rows again as soon as anything names it, usually its session stating the
account it spends as. Restoring a feed only for a reader looked worth 22 to 29 MB
of 52 to 55. Nearly all of that was the output of merges' test runs, which layout
271 has since moved out of the rows, so the change was stopped before it was built.

Stored megabytes restored in three daemon lives on 2026-12-24, with that output and
without it:

| Life | All | Used | Merge queued | Nothing found that used it |
| --- | --- | --- | --- | --- |
| First | 51.8, 12.2 | 28.4, 11.0 (104 feeds) | 1.3, 0.4 (15) | 22.1, 0.9 (8) |
| Second | 54.7, 14.3 | 25.2, 11.6 (126) | 6.1, 1.5 (54) | 23.0, 1.0 (14) |
| Third | 54.0, 14.4 | 14.6, 10.9 (95) | 10.6, 2.4 (93) | 28.9, 1.1 (12) |

Feeds of workspaces that only had open children are left out: 3, 4 and 3 of them,
0.3 MB in the second life. Of the feeds a session gave birth to, those in which
nothing was then drawn held 4.4 MB in the third life, and 0.2 to 11.5 MB from one
life to the next. "Nothing found" is an upper bound: it rests on INFO
records, and a page served from memory is recorded only at DEBUG. The queue is read
as it stood that day, and the third life had run for five minutes.
