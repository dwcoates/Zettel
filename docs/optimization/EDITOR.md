# Editor stalls: what is measured and what is being done

Team `perf-emacs` of area 9 (`PRODUCTION-PERFORMANCE.md`). Read on 2026-12-23
from the editor's central log, 2026-12-15 to 2026-12-23, 4,545 stall records and
1,695 s of stall. No profile session was opened.

## What the evidence shows

- **The worst freeze is not counted.** A deploy's elisp reload runs in one
  piece. 44 reloads in 8 days held the editor 0.9 to 9.6 s each, 170 s together.
  `stall.el` arms its sampler again while it reloads, which forgets the stall.
  `elisp_reload` has the time; `editor_stall` does not. Since item 2 the stall is
  counted and named `elisp_reload`.
- **The stall sampler does not cost what it is charged.** Its records hold 366 s.
  After it closes the window it calls `input-pending-p`, which in the macOS port
  runs the Cocoa event loop (`ns_read_socket`, `[NSApp run]`). Native work that
  lands there is charged to the sampler, and the same work that lands in the
  idle wait is `unattributed` (914 s). The code path is confirmed. Which native
  work it is, is not known yet.
- **At least a third of the unattributed time is the host asleep.** The sampler
  called a gap a sleep only past 60 s. 26 unattributed gaps are 3 s or longer,
  627 s together. The machine's sleep log (`pmset -g log`) reaches back to
  2026-12-16 20:59 and covers 14 of them: 9 overlap a sleep, holding 284 of
  their 343 s. The other 12 (284 s) are older than the log, so they are
  unchecked, but look the same. Under 3 s it is the reverse: 1,676 gaps (271 s)
  with the host awake against 12 asleep.
- **What is left is many short gaps**: about 1,700 with the host awake, half of
  them no longer than about 0.1 s.
- **A collection was charged to whatever it interrupted.** In 1,803 stalls
  (229 s) more than half of the named unit's time was garbage collection.
- **A collection costs 55 to 130 ms**, up to 208 ms on a loaded day, so each one
  is a stall. The count follows the allocation: 3,864 on the worst day, 401 on
  2026-12-23. The live heap is 64 MB.
- **What allocates**: on 2026-12-23, 7.8 GB, of which the reload 2.2, roster
  pushes 1.1, compiling 1.0, host pushes 0.6. On the busiest day typing in the
  composer allocated 2.2 GB and work no unit covers, redisplay included, 9.2 GB.
- **Opening a tab from a roster push** held the loop 0.26 s, all of it in the
  push's filter.
- Doom's own timers (`gcmh`, `battery`, its incremental package loader) hold
  1,410 of the 4,545 records. They belong to the owner's configuration and are
  absent from the plain Zettel Emacs.

## The list, ranked

| # | What | Measured | How |
| --- | --- | --- | --- |
| 1 | The elisp reload and the compile after it | 0.9 to 9.6 s a deploy, then 60 slices; 40% of a day's allocation | done 2026-12-23 (`precompiled-elisp-reload`): a child Emacs compiles what changed, the editor loads compiled code in one piece of 17 to 23 ms |
| 2 | Stalls without a name | 1,280 s of 1,697 s, of which at least 284 s was the host asleep and no stall at all | built, see below |
| 3 | Roster and host pushes, and opening a tab from one | 77 s, 1.7 GB a day | decode and apply only what changed; a tab's birth off the filter |
| 4 | Garbage collection | 55 to 208 ms each | less allocation (1, 3, 5), a smaller heap, collections taken while nobody types |
| 5 | Typing in the composer | 2.2 GB on the busiest day | after 2 names it |
| 6 | Startup's hooks and idle run | 0.6 to 1.5 s each | compiled code from 1, then in pieces |
| 7 | Redisplay and native work | not separated yet | after 2 names it |
| 8 | Opening a workspace, from the key to its tab shown | not measured | a new latency, `workspace_open_shown` |

Items 1, 2 and 3 touch different files and go side by side.

Item 8 waits for item 2, which is changing the same report and its contract. Its
design came from `start-phase-timing`:

- A new `zettel.v1.EditorLatencyKind`, from the command that asks for the open to
  the workspace's panels shown in its tab. Buckets on both sides of the 1 s goal.
- `zettel-workspace-verb-open` keeps the start from the moment it sends, since the
  tab can arrive before the answer, and forgets it when the open is refused, fails
  or is never answered.
- `zettel-workspace--panels-open-on-arrival` reports it. `perf-switching` owns that
  file, so agree with it first.
- An arrival nobody asked for reports nothing.

## Item 2: how a stall gets its name

- Redisplay, other processes' output and a command's hooks are timed as work of
  their own, and so are the reload and each of the sampler's own steps.
- Garbage collection is taken out of the work it interrupted.
- What no timed work covers is split by the CPU time the editor used: `native`
  if it computed, `blocked` if it waited. There is no `unattributed` left.
- The daemon takes the host's sleep out, by a clock that stops while the host
  sleeps. A sleep that ended before the daemon started is not known to it.
- `bin/logs.sh --stalls --since 24h` ranks the stalls by culprit and by version.
- **Not built: the Lisp function inside a slow command or timer.** It needs a CPU
  sampler, and Emacs's own crashed the live editor on 2026-10-25. The way there is
  a question in `OWNER-TODO.md`.
- **Not measured yet**: how much time `native` and `blocked` hold in real use. If
  it is more than 5%, what they are is the next question.

## Goals

- Every stall over 0.1 s has a named cause, and no more than 5% of stall time is
  only `native` or `blocked`.
- An elisp reload holds the editor under 0.05 s at a time, and is counted.
- No stall over 0.1 s in normal use, and none over 0.25 s at startup.
- A twentieth as many stalls: 5,922 in 14 days to under 300.
- Input wait p95 from 0.47 s to 0.1 s.
