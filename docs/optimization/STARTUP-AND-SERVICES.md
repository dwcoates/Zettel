# Starting the app, and the small services

Team `perf-startup-and-services` of area 9 (`PRODUCTION-PERFORMANCE.md`). Read
2026-12-23 and 2026-12-24 from the editor's, the pages' and the services' logs,
the metrics store and the process table. No profile session, and no live Emacs or
service was started or stopped.

## What a start costs

Emacs already reports milestones (`zettel_restart_seconds{restart="editor_start"}`):
its init files, the link to the daemon, the first tab, all tabs. Missing were the
time before Emacs's own clock starts, where the configuration ends and Zettel
begins, and the moment a page is drawn.

17 starts are on record from 2026-12-18 to 2026-12-23. One is no measurement: its
clock began 14 hours early, at the machine's start. Over the other 16, all tabs are
open after a median of 6.0 s, from 3.3 to 26.4 s.

The start of 2026-12-23 19:34, record by record. The person runs their own Emacs
configuration (`config/init-directory`), not the plain Zettel Emacs:

| Phase | Seconds | Whose |
| --- | --- | --- |
| App opened, to Emacs's own clock | 0.16 | ours; the start script is about 0.03 of it |
| The person's own Emacs configuration | 2.44 | theirs, off limits; none of it in the plain Zettel Emacs |
| Loading Zettel's modules from source | 1.19 | `perf-emacs` |
| Startup hooks, to the first request | 0.56 | `perf-emacs` |
| Finding the daemon and linking | 0.28 | `perf-emacs` |
| To the first tab | 1.15 | `perf-emacs`, `perf-switching` |
| To the first page drawn | about 0.4 | `perf-switching` |
| **App opened to a page drawn** | **about 6.2** | |

- Compiling the modules loaded from source takes another 0.64 s of processor time,
  in the same seconds as the link and the tabs.
- The plain Zettel Emacs takes 0.28 to 0.4 s of processor time before Zettel's own
  Lisp, in a batch run with a throwaway home (3.9 billion instructions, of which an
  empty Emacs is 1.7). Its first run took 2.0 s of processor time, with nothing in
  the file cache.
- **When no daemon runs, linking comes 2.1 to 2.7 s after init instead of 0.5 to
  1.1 s** (3 of the 16 starts). The daemon is started only once the whole
  configuration and Zettel have loaded, and then waited for.
- The 26.4 s start was one gap of 20.8 s in the tabs' opening that no timed work
  covers. The display had been turned on two minutes before. Its cause is not known.

`perf-emacs` has everything from loading Zettel's Lisp to all tabs. This team has what
comes before it, starting the daemon in time, and the measurement of the whole.

## The services

One day, from the metrics store where the service has a process group, else from the
process table over the service's life. Load on the machine was high.

| Service | Memory | Processor a day | Energy a day | Verdict |
| --- | --- | --- | --- | --- |
| resources | 21 MB | 380 s, 170 s of it on a quiet day | 386 J | its sweeps, below |
| watcher | 20 MB | 66 s | 9 J | `perf-background-services` did it |
| persistent wifi | 30 MB with its guard | 50 s | 7 J | not worth it |
| news digest | 21 MB | 13 s | 2 J | not worth it |
| login | 14 MB | about 10 s | not measured | not worth it |
| learn | 13 MB | 3 s | not measured | not worth it |
| tests | 22 MB | 90 s, on a day full of test runs | not measured | not worth it |
| launcher | 10 MB | 36 s | not measured | not worth it |
| 8 socket holders | 6 MB each | under 1 s each | not measured | not worth it |
| chess boards | not installed here | none | none | nothing runs |

- For scale: the shims use 7,700 J a day and web pages 7,300 J.
- All of them together hold about 200 MB, most of it the Go runtime and the program
  itself. Idle, each showed 0.0% of a core, and 0 to 3 idle wakeups in a 5 s sample.
- **The resources service repeats its daily sweeps at every restart.** It sweeps closed
  workspaces' worktrees at once, all worktrees after 5 minutes and stored data after 10,
  and a deploy restarts it. Restarts at 22:30 and 00:57 were each followed by their
  sweeps, and 0.3 to 0.9 GB read in minutes; a quiet hour reads 25 MB. That is most of
  the 5.2 GB a day. It is also half its processor time.
- **The extra copies are tests' copies, not a leak.** An integration test process starts
  one set of five (login, resources, news digest, wifi, chess boards) from
  `/private/tmp/artr-…/programs`, and the set ended with it. In 50 s of watching,
  no copy had lost its parent. The installed services each ran once, and each socket
  holder handed its socket on once a restart.

## The list, ranked

1. **Measure the whole start**: milestones timed from the app being opened, with the end
   of the configuration, Zettel loaded and the first page drawn added.
2. **Start the daemon when the app opens**, beside Emacs's loading instead of after it.
   Saves about 1.5 to 2.5 s of each start that finds none.
3. **A sweep keeps its day across restarts.** Built, with a cheaper build cache trim
   beside it ("Item 3" below).
4. **The plain Zettel Emacs before Zettel**: no garbage collection while it loads, its
   interpreted init compiled, and packages loaded when first used. An Emacs image with the
   packages already in it is judged against that.
5. **The unexplained 20.8 s gap**, once item 1 and the Emacs team's stall names record it.

## Goals

| What | From | Goal |
| --- | --- | --- |
| App opened to a page drawn, plain Zettel Emacs, daemon running | not recorded; about 3.9 s without the person's configuration | 1.3 s |
| The same with a person's own configuration, less that configuration's time | about 3.8 s | 1.2 s |
| The same when no daemon runs | 1.5 to 2.5 s more | 0.3 s more |
| Resources service, read from disk a day | 5.2 GB | 1 GB |
| Any other small service, idle | under 0.1% of a core | no more than that |

## Item 2: starting the daemon when the app opens

Built 2026-12-24.

- **Emacs records how it starts its daemon**, in `daemon-launch.json` of the state
  directory, at every link: the command, the variables it states itself, and the check
  that says no build is owed. No value of the person's environment is in it.
- **`bin/zettel-emacs` starts one process beside Emacs and names it to Emacs.** That
  process is the daemon's own program. It stands aside when a daemon runs, when nothing
  is recorded, when the record names another checkout's daemon or when a build is owed,
  and otherwise becomes the recorded daemon under the same process number
  (`daemon/internal/earlystart`).
- **Emacs waits for that process**, and decides again when it ends without serving. So a
  start the early daemon cannot make is the start of before.
- **Two daemons cannot come of it.** The kernel's lock on `daemon.lock` lets one serve. A
  daemon Emacs starts that loses the lock is no failure now: Emacs waits for the winner,
  and starts another when the lock comes free with no daemon serving.
- **A needless build is gone.** Emacs compared sources with each program's own time. A
  deploy leaves a program that did not change as it is, so `shim-lock` and
  `vendor-holder` looked older than a test helper for good, and every start without a
  daemon ran the whole build script to find nothing to do. The script now compares with
  the stamp every build and deploy writes (`--looks-fresh`), and Emacs's own copy of the
  source lists, one folder of which no longer existed, is deleted. A stamp carries the
  time its build began, through a deploy's install and a rollback too, so a source saved
  after that is always worth a build.
- **The check costs** 0.10 to 0.12 s of processor time. Eight runs took 0.71 to 1.36 s
  under a load of 129, beside Emacs and not in its way.
- **Not chosen: having launchd run the daemon.** Deploys replace a daemon by a second one
  beside it, which launchd's one process per label does not fit, and the daemon would run
  before anyone opens the app.
- Before: over 3 starts without a daemon, Emacs linked 2.1 to 2.7 s after its own start
  ended, where 0.5 to 1.1 s is usual with a daemon running. After: to be read from the
  next such starts (`zettel_restart_seconds{restart="editor_start"}`, `spawned`).

## Item 3: the sweeps' day, and the build cache's trim

Built 2026-12-24. How it works is `src/services/resources/AGENTS.md`, "The storage sweep".

- Each sweep keeps when it last completed under `<state root>/sweeps`, so a restart
  repeats none of them. The pass over closed workspaces' worktrees at every start
  stays: it takes 0.01 to 0.2 s.
- **All a quiet hour reads is one trim of the Go build cache.** Over 24 hours the
  service read 5.3 GB: 23 to 25 MB in each quiet hour, and 80 to 1,520 MB in the
  busy ones, where the sweeps and the trim's own cost both show.
- The trim read the size and time of every entry. It now remembers them, lists the
  names, and reads only the entries it does not know.

One trim of this machine's real cache (230,000 to 241,000 entries, 95 GB), deleting
nothing, the old and the new code in turn, each run a process of its own, at a load
average of 82 to 128:

| Run | Read from disk | Processor | Took | Peak memory |
| --- | --- | --- | --- | --- |
| Before, 1 | 1,218 MB | 15.1 s | 135 s | 57 MB |
| After, 1: nothing remembered yet | 507 MB | 6.6 s | 45 s | 87 MB |
| Before, 2 | 1,385 MB | 14.4 s | 109 s | 101 MB |
| After, 2 | 59 MB | 0.8 s | 3.9 s | 109 MB |
| Before, 3 | 1,246 MB | 14.0 s | 81 s | 103 MB |
| After, 3 | 59 MB | 0.7 s | 2.7 s | 135 MB |

- "Before" is the trim as it stands once the cache's size bound runs every hour
  (`bb7f1047f0`): two walks, one for each rule. With one walk an hour the live service
  read less than that, so the table is not the 5.3 GB's own saving.
- 24 trims at 59 MB are 1.4 GB, over the goal of 1 GB, on a day that is busy
  throughout; a second trial of the new code in a quieter spell read 16 MB on its third
  trim, 0.4 GB a day. **Whether the goal is met is read from the live service after a day.**
- The trim also runs before its hour once the cache may have grown to its bound
  (`daemon/internal/storagesweep/growth.go`), so a day of heavy building has more than
  24 trims.
- Peak memory is the cost: up to 135 MB for the seconds a trim lasts.

The live figure, a day and hour by hour:

```bash
~/.claude/skills/zettel-metrics/run.sh --query 'sum(increase(zettel_process_disk_read_bytes_total{process="resources"}[1d]))/1048576'
```

```bash
~/.claude/skills/zettel-metrics/run.sh --range 'sum(increase(zettel_process_disk_read_bytes_total{process="resources"}[1h]))/1048576' 24 3600
```

The trial builds a throwaway test into `storagesweep` through an overlay, so nothing is
added to the tree: a `TestMeasure` that makes a `Sweeper` over `MEASURE_CACHE` with a
bound of `1 << 50` and a `Remove` that always fails, runs `TrimBuildCache` once, and
prints `procmetrics.Kernel{}.Usage(os.Getpid()).DiskReadBytes` and `getrusage`. The new
code runs for real, since a dry run remembers nothing, and keeps its memory under
`MEASURE_ROOT` between runs; the old one runs as a dry run, over an overlay that puts the
package's files at `bb7f1047f0` in place.

```bash
cd daemon && go test -overlay "$OVERLAY" -c -o /tmp/measure ./internal/storagesweep && MEASURE_ROOT=/tmp/measure-root MEASURE_CACHE="$(go env GOCACHE)" /tmp/measure -test.run '^TestMeasure$'
```

## Item 1: measuring the whole start

Built 2026-12-24. What it records and what it leaves out is in
`skills/zettel-metrics/CATALOG.md`, "How a start of the app is timed"; why, in
`docs/METRICS-JUDGEMENT-CALLS.md`, call 20.

This change makes no start faster. What it owes is what the metric could say
before and after, and what the measuring itself costs a start.

| What the metric says of a start | Before | After |
| --- | --- | --- |
| Its first instant | Emacs's own clock, 0.16 s after the app is opened | the app being opened |
| Its last instant | all tabs open | all tabs open, and the first page painted |
| Parts told apart | 4 | 8 |
| A start whose clock was set (2026-12-20) | recorded as 50,160 s | not recorded; an INFO record says why |

What the measuring costs, with logging and the send left out. 20 runs of each
version, alternating, on 2026-12-24 at 02:41 with the machine under heavy load
(load average 128), so the medians are the figures to read and the maxima are the
load's:

| Work | Before, median (max) | After, median (max) |
| --- | --- | --- |
| During the start: reaching the milestones | 5.0 ms (169 ms) | 3.4 ms (109 ms) |
| One second after the start's end: asking the kernel, and the report | none | 10.2 ms (574 ms) |

- The difference during the start is within the noise: the start pays nothing more.
- The report's 10 ms are after the last tab is open. They are mostly the question to
  the kernel, which is asked once per Emacs.
- Not measured: a real start with the new phases. It needs an Emacs started on the
  landed build, and then reads as:

  ```bash
  bash skills/zettel-metrics/run.sh --query 'histogram_quantile(0.5, sum by (le, phase) (increase_pure(zettel_restart_seconds_bucket{restart="editor_start"}[14d])))'
  ```

- On the old base, the same query over the 14 days to 2026-12-24 (5 starts) read
  `init` 2.5 s, `daemon_linked` 4 s, `first_tab` 6.5 s and `all_tabs` 6.5 s.

The cost was timed by a batch Emacs (`emacs -Q --batch -l FILE`) that loads one
version of `lisp/startup.el` (`git show 14298a63a6:lisp/startup.el` for the one
before), replaces `zettel-workspace--emit-info`,
`zettel-workspace-latency-report-startup`, `zettel-workspace-verbs-fold-backlog` and
`zettel-workspace-daemon--spawned-here-p` with `ignore`, and times:

```elisp
(progn (zettel-workspace-startup-on-link-up 'c)      ; during the start
       (zettel-workspace-startup-reach :first-tab)
       (zettel-workspace-startup-ended))
(zettel-workspace-startup--report)                   ; after it; the new version only
```
