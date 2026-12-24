# Starting the app, and the small services

## Item 1: measuring the whole start

Built 2026-12-24. What it records and what it leaves out is in
`skills/zettel-metrics/CATALOG.md`, "How a start of the app is timed"; why, in
`docs/METRICS-JUDGEMENT-CALLS.md`, call 19.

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
