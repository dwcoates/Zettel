# Editor stalls: what is measured and what is being done

Team `perf-emacs` of area 9 (`PRODUCTION-PERFORMANCE.md`). Read on 2026-12-23
from the editor's central log, 2026-12-15 to 2026-12-23, 4,545 stall records and
1,695 s of stall. No profile session was opened.

## What the evidence shows

- **The worst freeze is not counted.** A deploy's elisp reload runs in one
  piece. 44 reloads in 8 days held the editor 0.9 to 9.6 s each, 170 s together.
  `stall.el` arms its sampler again while it reloads, which forgets the stall.
  `elisp_reload` has the time; `editor_stall` did not. Since item 2 a reload that
  stalls the editor is counted and named `elisp_reload`. Live, one still held it
  0.12 to 1.01 s after item 1: see "The reload, live".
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
| 1 | The elisp reload and the compile after it | 0.9 to 9.6 s a deploy, then 60 slices; 40% of a day's allocation | done 2026-12-23 (`precompiled-elisp-reload`): a child Emacs compiles what changed, the editor loads compiled code in one piece; and 2026-12-26 (`perf-emacs`), see "The reload, live" |
| 2 | Stalls without a name | 1,280 s of 1,697 s, of which at least 284 s was the host asleep and no stall at all | done 2026-12-23 (`attribute-editor-stalls`), see below |
| 3 | Roster and host pushes, and opening a tab from one | 77 s, 1.7 GB a day | done 2026-12-23 (`cheap-roster-pushes`), see below; a dial no longer holds the editor either |
| 4 | Garbage collection | 55 to 208 ms each | less allocation (1, 3, 5) and a smaller heap; `collect-while-idle` takes a fifth to a tenth as many, and in pauses, see below |
| 5 | Typing in the composer | 2.2 GB on the busiest day | done 2026-12-24 (`cheap-composer-keystrokes`): a key does work on the word it touched, see below |
| 6 | Startup's hooks and idle run | 0.6 to 1.8 s each | done 2026-12-24 (`first-hooks-in-pieces`): one function a turn, see below |
| 7 | Redisplay and native work | not separated yet | after 2 names it |
| 8 | Opening a workspace, from the key to its tab shown | not measured before | done 2026-12-24 (`workspace-open-latency`): a new latency, `workspace_open_shown`, and cheaper births and teardowns, see below |

## Where it stands, 2026-12-26

Read from the editor's log in the hours its display was on. "Before" is 2026-12-19
10:23 to 2026-12-22 24:00 (20.3 hours), "after" is 2026-12-25 21:51 to 2026-12-26
10:00 (2.2 hours, so its figures are rough).

| | Before | After | Goal |
| --- | --- | --- | --- |
| Stalls an hour | 78 | 27 | 0.9 |
| Seconds held an hour | 9.4 | 2.6 | none set |
| Stalls over 0.1 s an hour | 14.7 | 9.1 | 0 |
| Collections an hour | 316 | 34 | none set |
| Stall time with no better name than `native` or `blocked` | 23% | 22% | 5% |
| Input wait, p95 | 0.87 s | 0.69 to 0.78 s | 0.1 s |
| An elisp reload | 0.9 to 9.6 s | 0.12 to 1.01 s, before the change below | 0.05 s |

No goal is met yet.

**How to read each gain live.** All of it is in the editor's central log, so
`bin/logs.sh` answers it:

- **The reload**: `elisp.elisp-build.reload-complete`. `held-ms` is the whole piece,
  `loads-ms` the modules' part of it, and `slowest` names three modules. Compare
  reloads with the display on: with it off, the same work took four times as long.
- **False stalls**: no `editor_stall` longer than a few seconds may follow
  `reload-complete` while the display is off.
- **Input waits**: `elisp.stall.input-wait`, one record for each wait of 0.25 s or more.
  `read=` counts the kinds of the events that ended it. `key` is typing. A wait of only
  `mouse-movement`, `xwidget-event` or `focus-in` is not. `read=none` means nothing was
  read, so something else than input was pending.
- **Collections**: `elisp.alloc.minute` counts them, and `bin/logs.sh --stalls` names
  the ones that were a stall.

## The reload, live

- **What was found.** A calm reload on 2026-12-26 at 09:50 held the editor 117 ms. In a
  batch Emacs as full as the live one (180,000 symbols, 1,300 files), 40 to 50% of the
  piece was three walks of every symbol in Lisp, and another 10% to 15% was three
  variable watchers added again, each of which walks every symbol too.
- **What changed.** The names are compared in C, once before the loads and once after. A
  watcher that is there is not added again. The true names of the files are resolved
  before the piece.
- **Measured** in the same batch Emacs, at background priority:

  | Part of the piece | Before | After |
  | --- | --- | --- |
  | Defaults and function kinds from before the loads | 47 to 60 ms | 13 ms |
  | Evaluating all 97 modules | 35 to 50 ms | 20 ms |
  | Functions no file defines | 19 ms | 15 ms |

  The live 117 ms is expected to become about 50 ms. That is worked out, not measured.
- **Every module is still evaluated, also those that did not change.** A module can be
  left out with the same result only when its top level does nothing but define: 24 of
  97, and they are the cheapest. 41 read or write another module's state as they load.
  All 97 cost 5 ms to evaluate. The other 15 of the 20 are Emacs matching each file
  against what waits for a file. So a skip would save 4 ms at most, and one wrong skip
  leaves the editor on two builds.
- **The piece is not cut into turns.** A timer, a process filter or a key between two of
  them would run on half of each build.

## A paused sampler, and a long input wait

- The stall sampler is paused while the display is off. A reload armed it again with the
  time of its last run, so the pause was reported as a stall: four records, 9,240 s
  together. A paused sampler now stays paused through a reload, and starts from now.
- The input wait counts everything Emacs has pending, not typing alone, and it is
  charged from the first look that finds something to the look that finds nothing. The
  waits went from 33 to about 125 an hour while the stalls fell, which typing does not
  explain. `elisp.stall.input-wait` now says what was read during a long one, by kind
  and count, and never which key. What the long ones are is the next question.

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

## The tab asked for without end, 2026-12-23 from 23:08

- **What happened.** One workspace was still served by the older daemon. The newer
  one refused its `OpenTabs` and named the daemon to ask, but every daemon is
  reached at one shared address, so it named itself. The editor already stood there
  and asked again at once, over 100 times a second.
- **What it cost**: 660 MB allocated and 80 collections a minute, 6 s of each minute
  spent collecting, half a core, and a 67 MB log file every few minutes.
- **What changed.** Such a tab waits two seconds, or until its reattach, a roster walk
  or a link-up, before it is asked for again (`lisp/open-tabs.el`).
- **Still open, in the daemon**: `OpenTabs` names several workspaces, so it is never
  forwarded to the daemon that serves one of them as other calls are. Until it is, a
  tab opened during a handover stays shut until its workspace moves.

## Goals

- Every stall over 0.1 s has a named cause, and no more than 5% of stall time is
  only `native` or `blocked`.
- An elisp reload holds the editor under 0.05 s at a time, and is counted.
- No stall over 0.1 s in normal use, and none over 0.25 s at startup.
- A twentieth as many stalls: 5,922 in 14 days to under 300.
- Input wait p95 from 0.47 s to 0.1 s.

## Asking again after a refusal

No refused call is asked again without an event, or a growing delay between the asks
(`production-performance`, 2026-12-23). One rule holds the delay,
`zettel-workspace--ask-again-next` in `lisp/core.el`: each refusal in a row waits twice
as long, and one a minute after the last starts over. Branch `grow-refusal-delays`,
which lands after `emacs-stream-at-handover`:

- **The adopt walk in `lisp/host.el`**: at once or 0.2 s, then up to 10 s. Before, a
  refusal naming an address walked again at once, and the others every 0.2 s.
- **An adopt lost in transport**: 0.2 s, then up to 2 s, since calls are held for it.
- **The waiting tabs in `lisp/open-tabs.el`**: 2 s, then up to 10 s. Before, a fixed 2 s,
  and again whenever any row of the roster changed.

These ask at once: a transfer, a link-up, a promotion, a rename, and the user turning
to the workspace. What the editor sends by
itself must not count as the user: the selection each attach sends for the workspace on
screen did, and it reset the delay of the very refusal it was part of.

The link's reconnect grows its own delay. The roster's stream waits for a link edge.

Two older faults in the same walks, found by the review, are fixed on
`host-walk-strands`:

- A workspace with no stream whose adopt is answered `no_transfer_announced`,
  `participant_not_expected`, `transfer_deferred` or `workspace_ref_mismatch` owed no
  walk, and stayed severed until a link-up, a promotion or its own selection. It now
  registers once, and later refusals wait longer each time.
- A rename while an adopt or a registration was in flight dropped the answer. A walk is
  now found by its token, which belongs to one workspace whatever its name.

## The check whether a daemon lives

While a handover lasts, a timer asks every 5 s whether any daemon still lives, and so
does the reconnect loop. The question runs the daemon's program and used to wait for it.
On `ask-claim-in-background` the program runs beside the editor and its answer calls
back. An answer whose asker was cancelled or armed again changes nothing, and neither
does one older than the dial that stands.

Measured in a batch Emacs of its own, 100 runs each, under a load of 34:

| | median | p95 | worst |
|---|---|---|---|
| held the editor before | 15.0 ms | 24.1 ms | 63.7 ms |
| holds the editor now | 0.2 ms | 0.3 ms | 3.8 ms |

## Item 4: garbage collection

What a collection costs hardly depends on how much garbage there is, so what is felt is
how many there are. In a batch Emacs with 104 MB live:

| garbage | median | worst of 5 |
|---|---|---|
| 5 MB | 23 ms | 26 ms |
| 64 MB | 28 ms | 30 ms |
| 128 MB | 38 ms | 42 ms |

The editor's own minute records (`elisp.alloc.minute`) say how many it takes:

| when | collections | time held | allocated | expected now |
|---|---|---|---|---|
| 2026-12-21, 10:00 to 20:00 | 3,434 | 222 s | 20.7 GB | 323 to 650 |
| 2026-12-22, 13:00 to 17:00 | 1,168 | 93 s | 6.1 GB | 96 to 190 |

The last column is worked out from the allocation, not measured: the fewer if every
collection waits for 64 MB, the more if pauses take them all at 32 MB. The cause is the
owner's configuration together with Zettel's pushes. `gcmh-mode` collects about a second
after every command, whatever there is to collect, and then puts Emacs's 800 KB limit
back until the next command, while the pushes go on arriving.

`lisp/collect.el` holds one limit of 64 MB, collects early in a pause of 2 s once 32 MB
were allocated, and turns `gcmh-mode` off, since two policies cannot set one limit.
`zettel-workspace-collect-manage` nil leaves it all to the user's configuration.
Emacs may hold up to 64 MB more before it collects.

### Can the user feel a collection in a pause?

From 2026-12-25 21:51 to 2026-12-26 10:00, in 2.2 hours with the display on, 75
collections held the editor 10.6 s. 36 of the 39 stalls that were one were our own, in
a pause of 2 s.

- **How long**: such a stall was 0.135 s at the median, 0.165 s at p90 and 0.18 s at
  worst. It is counted as about 0.09 s, since the sampler's own 0.05 s comes off.
- **Whether a key was pressed during one: the records cannot say.** None of the 36 has
  a command in its window, but the sampler runs before the key is read, so a key
  pressed during a collection would not show there either.
- **How likely it is**: they take about 0.06% of the time. A key that falls into one
  appears 0.07 s late on average and 0.18 s at worst. That can be noticed, once, by
  someone who starts typing again at that moment.
- **Recommendation: keep them, and keep counting them as stalls.** Without them the same
  garbage is collected while the user types, at 64 MB, where the wait is certain to be
  felt. `elisp.stall.input-wait` will show the ones that did meet a key.

## What the editor does when nothing happens, and what it logs

Read 2026-12-24 from the records since 2026-12-22, the tab loop's half hour left out:

- 2,380 of 2,800 minutes were quiet (under 5 MB) and still allocated about 0.5 MB each:
  0.28 MB in no timed unit, 0.08 MB in the stall sampler, 0.04 MB in the tab bar's
  repaint on a timer. `quiet-idle-editor` took the timer out: the bar is redrawn when
  what it draws changes. One render went from 1,092 to 379 us and from 465 to 238 KB
  (median of 200, batch Emacs, 2026-12-24), and a rule test keeps any timer that runs
  often out of an idle editor.
- Of 226 MB of per-workspace records, 213 MB are three records of the tab asks
  (`elisp.open-tabs.refused-handover`, `elisp.host.served-here-already`,
  `elisp.open-tabs.handover-ask-again`), 88,000 of each. `grow-refusal-delays` ends
  them. The next largest, `elisp.roster.drawn-status`, is 2.7 MB, so no other record is
  worth making smaller.
- The last start took 3.67 s to the end of init, 5.62 s to the first tab and 6.33 s to
  all tabs, then stood still for 0.96 s in idle work.

## Item 5: a key in the composer

Measured 2026-12-24 in a batch Emacs, compiled, before the review's corrections, which
change none of the work a key does in prose:

| Composer | A key before | A key after |
| --- | --- | --- |
| 100 characters | 0.183 ms, 15.4 KB | 0.064 ms, 3.7 KB |
| 10,000 characters | 0.232 ms, 14.7 KB | 0.095 ms, 3.7 KB |
| 10,000 characters on one line | 2.47 ms, 167 KB | 0.20 ms, 9.8 KB |

- A key marks the words it touched, not the whole line, and reads the entries once.
- A word hunspell already called correct starts no hunspell: 255 ms to 0.001 ms. The
  words are forgotten when a word list changes.
- Typing is reported to the daemon at most once a second, not on every key.

## Item 8: opening a workspace

`workspace_open_shown` runs from the command that asks for the open to the workspace's
panels standing in its tab. An open that is refused, fails or is never answered reports
nothing as shown, and neither does an arrival nobody asked for. In a batch Emacs,
2026-12-24: tearing a workspace down went from 7.2 to 2.1 to 2.4 ms, making its tab from
1.5 to 1.1 to 1.3 ms, and 90 of them from 135 to 90 ms. No live open is measured yet.

## Item 6: Emacs's own start

The start of 2026-12-23 19:34, from the editor's log. Each row is a stretch in which
the editor answered nothing, and what removes it.

| Stretch | Held | What removes it |
| --- | --- | --- |
| Loading `status.el`, `spell.el`, `frontend.el` | 0.25, 0.23, 0.17 s | compiled modules (`precompiled-elisp-reload`): 860 ms to 214 ms for all of them in a batch Emacs |
| Compiling in the background, 64 slices over 2.3 s | up to 0.16 s each | the same change: nothing is left to compile |
| The first roster push: 12 pages at about 20 ms each | 0.41 s | landed that evening (`lisp/pieces.el`): a page a turn |
| The rest of the configuration, after Zettel has loaded | 0.34 s | not Zettel's |
| Doom's one-time setup, once idle | 0.96 s | `first-hooks-in-pieces` |

- **The one-time setup** held the editor 0.6 to 1.8 s at each of 16 starts since
  2026-12-18. Each function now has a turn of its own. Keys, redisplay and the daemon's
  messages come between two turns, and after a key the rest waits for 0.5 s of idle.
- A tab switch or a file visit between two turns runs what is left through Doom's own
  path, as before.
- `elisp.startup.first-hooks-idle` now names each function with its time. **Not known
  yet: whether one function alone takes over 0.25 s.** The next start's log says.
- Doom's setup for the first key (`doom-first-input-hook`) was checked and left alone:
  no start shows a stall of over 0.25 s charged to a first key.
- Doom's own incremental package loader holds up to 0.47 s a package while idle. It
  belongs to Doom, and the plain Zettel Emacs has none.

## The rest of the long stalls, read 2026-12-24

What still stands over 0.12 s since 2026-12-20, once the finished work is taken out,
the tab loop left out:

- **Nearly all of it is garbage collection.** Of the 33 such stalls in
  `WatchHostWorkspace`'s filter, 30 are a collection of 0.17 to 0.46 s. All 7 of
  `ListMergedWorkspaces` are one, and so are those of the heap census.
- **A smaller heap of Zettel's would not shorten one.** The live heap is 57 to 63 MB
  after a start and 95 to 99 MB after six hours. Zettel's code with its docstrings is
  12 MB of that loaded from source and at most 17 MB compiled, in a batch Emacs.
- **The host's load decides how long one takes.** With load at 113, a batch Emacs that
  had loaded nothing took 82 ms a collection, and the same Emacs with all of Zettel in it
  45 to 150 ms. In the calmer case of 2026-12-23 it was 23 to 38 ms with 104 MB live.
  The long live ones fall in the evening of 2026-12-21 and the afternoon of 2026-12-22.
  That those hours were as loaded is likely and not checked.
- **The editor already goes first**: priority 54, against 31 for everything else, and the
  test runs at nice 10 and 19.
- So the work here is fewer collections, and those in pauses (`collect-while-idle`).
  Nothing more is planned before that is measured live.
- **Not garbage collection:**
  - Sending latencies, 0.13 to 0.87 s, 20 times, 16 of them in the evening of 2026-12-21.
    Scheduling them, seven times and up to 4.6 s: that was the dial, which no longer
    holds the editor (`cheap-roster-pushes`).
  - At a start only: the first switch (0.17 to 0.30 s, four times) and asking for the
    daemon (0.5 s, twice).
  - Left alone: five pushes of `WatchDaemon` (0.12 to 0.25 s, one of 1.13 s) and one
    hourly sweep of old log files (0.51 s).
