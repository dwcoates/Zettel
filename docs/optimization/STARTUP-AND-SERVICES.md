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
3. **A sweep keeps its day across restarts.** Saves about 4 GB of reading a day.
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

Designed 2026-12-24, not built.

- **What a launch needs is known only after the configuration has loaded**: the daemon's
  arguments and the variables Emacs states come from Lisp settings a person may change.
- So Emacs keeps the last launch as a record under Zettel's home: the program, its
  arguments and the few variables Emacs states itself. It writes the record whenever it
  links to a daemon and what it would launch differs from the record. The login
  environment is not copied into it, because the `env` file already holds that.
- `bin/zettel-emacs` reads the record as the app opens. When no live process stands behind
  `daemon.addr`, it starts that daemon, detached as Emacs does it, and goes on to Emacs
  without waiting.
- **Two daemons cannot come of it.** A daemon takes the kernel's lock on `daemon.lock`
  before it serves, and one that loses it to a serving daemon exits at once. Emacs must
  learn one thing: a claim held while no address is out is a daemon on its way, to wait
  for and not to start beside.
- **A record older than the settings is no new case.** A daemon outlives its Emacs, so a
  changed setting already meets a daemon started with the old one, and is treated the same.
- A failed early start is recorded, and Emacs's own start then does what it does today,
  with its own report. A program older than its source is started, as a daemon already
  running would be, and the next deploy replaces it.
- **Not chosen: having launchd run the daemon.** Deploys replace a daemon by a second one
  beside it, which launchd's one process per label does not fit, and the daemon would run
  before anyone opens the app.
- Files: `bin/zettel-emacs` and `lisp/daemon.el`, the second agreed with `perf-emacs`; the
  daemon's own start time stays with `perf-merge-and-tools`.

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
