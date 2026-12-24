# Editor stalls: what is measured and what is being done

Team `perf-emacs` of area 9 (`PRODUCTION-PERFORMANCE.md`). Read on 2026-12-23
from the editor's central log, 2026-12-15 to 2026-12-23, 4,545 stall records and
1,695 s of stall. No profile session was opened.

## What the evidence shows

- **The worst freeze is not counted.** A deploy's elisp reload runs in one
  piece. 44 reloads in 8 days held the editor 0.9 to 9.6 s each, 170 s together.
  `stall.el` arms its sampler again while it reloads, which forgets the stall.
  `elisp_reload` has the time; `editor_stall` did not. Since item 2 a reload that
  stalls the editor is counted and named `elisp_reload`. Since item 1 one takes
  about 20 ms, under the 0.05 s from which a stall is reported.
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
| 2 | Stalls without a name | 1,280 s of 1,697 s, of which at least 284 s was the host asleep and no stall at all | done 2026-12-23 (`attribute-editor-stalls`), see below |
| 3 | Roster and host pushes, and opening a tab from one | 77 s, 1.7 GB a day | done 2026-12-23 (`cheap-roster-pushes`), see below; a dial no longer holds the editor either |
| 4 | Garbage collection | 55 to 208 ms each | less allocation (1, 3, 5), a smaller heap, collections taken while nobody types |
| 5 | Typing in the composer | 2.2 GB on the busiest day | after 2 names it |
| 6 | Startup's hooks and idle run | 0.6 to 1.5 s each | compiled code from 1, then in pieces |
| 7 | Redisplay and native work | not separated yet | after 2 names it |
| 8 | Opening a workspace, from the key to its tab shown | not measured | a new latency, `workspace_open_shown` |

Item 8 changes the same report and contract as item 2, so it follows it. Its design
came from `start-phase-timing`:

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
- A tab made after a push (item 3) is timed as the timer
  `zettel-workspace-pieces--run-turn`. `elisp.pieces.ran` says which piece ran for
  which workspace, and `elisp.push.slow` which push held a daemon stream's filter.
- `bin/logs.sh --stalls --since 24h` ranks the stalls by culprit and by version.
- **Not built: the Lisp function inside a slow command or timer.** It needs a CPU
  sampler, and Emacs's own crashed the live editor on 2026-10-25. The way there is
  a question in `OWNER-TODO.md`.
- **Not measured yet**: how much time `native` and `blocked` hold in real use. If
  it is more than 5%, what they are is the next question.

## Item 3: roster and host pushes

Landed by `cheap-roster-pushes`. Measured on 2026-12-23 in an isolated
byte-compiled batch Emacs with collections off, the old and new code in turns,
at a host load of 20 to 40, on made-up pushes of the live shape: 91 rows, 67 tabs,
144 KB for a whole roster and 1 KB for one row. Median ms, and KB allocated.

| One push, from its bytes | Before | After |
| --- | --- | --- |
| One row changed, every hook, pages mounted | 0.4 / 146 | 0.15 / 22 |
| The tree changed (37 KB), no hooks | 1.1 / 650 | 0.7 / 352 |
| The whole roster again, no hooks | 2.6 / 2,055 | 2.2 / 1,429 |
| 150 mention targets (30 KB), read only | 0.2 / 346 | 0.2 / 227 |

- Over 280 s of live use there were 291 pushes that changed rows alone and 66 that
  changed the tree. 52 of those 66 changed only what a fold covers or the recency
  gutter, which the daemon now leaves out. By those rates the pushes allocate
  about an eighth of what they did. The goal was a tenth. What is left is mostly
  the parsed push itself.
- A tab, its page and its panels are made in turns of their own after the push,
  the one on screen first (`lisp/pieces.el`). A birth was 22 ms at the median, 121 ms
  at p95 and 233 ms at worst, and several ran in one filter. One birth is still one
  piece, so a push no longer waits for any, but the slowest single birth can still
  pass 0.05 s.
- `elisp.push.minute` records each minute's pushes by kind with their time and
  allocation (`lisp/push-cost.el`), so the live effect can be read after the deploy.

Left alone, and why:

- **A faster decoder**: nearly all that decoding allocates is its result.
- **Skipping the tab bar's repaint**: 0.01 ms and 6 KB a push.
- **Closing tabs outside the filter**: 7 stalls in 8 days, and the roster's order of
  edges depends on it.

## The freeze of 2026-12-23, 21:37 to 21:48

- **What happened.** The daemon ran out of descriptors at 21:35 and stopped
  accepting. Its listen queue filled, and the kernel then neither connects nor
  refuses. Every dial waited about 7.5 s inside the editor's loop: 78 stalls between
  21:35 and 21:50, 620 s, the longest 46.9 s. Each stall was measured and reported,
  and each report was one more dial.
- **What changed.** `zettel-workspace-connect--open-socket` waits for nothing. The
  request is written when the socket opens, in the order the calls were made. A
  dial not connected in 2.5 s fails once.
- **Measured** against a listener whose queue is full: a call held the editor 7.8 s
  before and 0 to 1 ms after. A round trip to one that accepts is 3 ms either way.
- **The cost.** A request leaves when its command returns, not inside it. For a
  workspace switch that is 4 ms later at the median, 18 ms at p90 and 37 ms at p95
  (954 switches over two days). The frame and the page have moved by then.
- **What can still hold the editor**: a request of more than about 700 KB to a
  daemon that accepts and does not read, for a 2.5 s bound each, and the calls that wait for an answer by
  contract. Each is bounded by its own timeout, 10 s unless it names another.
  On the input path: finding the entry next to one in the composer's list
  (`prompt-entries.el`), naming and creating a workspace (`verbs.el`) and rolling
  back (`input.el`). Off it: the transcript list (`conversations.el`), the doctor
  (`doctor.el`) and the merged list (`roster.el`).

## Goals

- Every stall over 0.1 s has a named cause, and no more than 5% of stall time is
  only `native` or `blocked`.
- An elisp reload holds the editor under 0.05 s at a time, and is counted.
- No stall over 0.1 s in normal use, and none over 0.25 s at startup.
- A twentieth as many stalls: 5,922 in 14 days to under 300.
- Input wait p95 from 0.47 s to 0.1 s.
