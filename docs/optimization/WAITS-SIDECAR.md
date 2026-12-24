# Area 4, Waits: the sidecar reads on the kernel's events

Lead: `test-waits`. Part of step 2 in `WAITS.md`.

## The delay, measured

The sidecar looks at every watched file once a second (`DefaultPollInterval`). The
assistant's answer text reaches the store only through it, so every answer waits
for the next look.

- 2026-12-23, the live sidecar's `tail-pickup` records against the vendor's own
  timestamp on the last record picked up, 41 pickups in `.jsonl` transcripts:
  median 0.52 s, p10 0.12 s, p90 0.99 s, longest 1.10 s. For the six that ended in
  answer text the median was 0.59 s.
- 97 of its 134 integration tests take 0.15 s or more and use CPU for less than
  half of it. The sidecar polls every 50 ms there, and the tests' own helpers poll
  every 20 ms on top.

## Why the poll was chosen, and what changed

`AGENTS.md` and `internal/discover/change.go` refuse a watch per file because
thousands of held descriptors exhausted the file table on 2026-09-13. At that time
every discovered file was watched. Since `active.go`, only active workspaces' files
are: 219 on 2026-12-23, with 6,526 dormant. Add about 190 candidate directories and
the cost is some 400 descriptors, 0.6% of the 65,536 the host allows.

The host does run out. From 21:35:50 to 21:36:00 on 2026-12-23 opens failed with
ENFILE in the daemon, the store and the sidecar. The commands that workspaces and the
daemon run had grown several times over in the ten minutes before. The table held
14,108 and 21,266 files in two quieter readings that day. The sidecar's 400 did not and would not decide that, but its design must live
through it:

- A watch already held costs no open, so a shortage does not stop its reports. The
  poll opens files on its ticks, and those opens failed.
- A watch refused for a shortage leaves its file on the held-record list, read again
  on the 1 s timer, and the watch is taken again there. The refusal is recorded at
  ERROR once per file, not once per try.
- No refusal ends the loop. A follower of the daemon's (`selection_follow`) ended for
  good in that shortage, which is the fault this rule prevents.
- The watches held are a gauge, so their number is seen before it matters.

Rejected: FSEvents. It needs no descriptor per file, but it reports a file's
content change when the writer closes it. A detached shell keeps its spool open for
its whole run, so its output would go unreported. A vnode watch reports each write.

## The design

1. **`kernelevent` is shared.** It moves from `daemon/internal` to
   `zettel/logging/kernelevent`. It gains a watch that paths can be added to and
   removed from while it runs, and that answers WHICH paths changed. kqueue on
   macOS, inotify on linux.
2. **A file is read because it changed.** The loop holds a set of changed paths.
   A changed directory is enumerated again, a changed file is read until nothing
   is left. A pass over all watchers is no longer the ordinary way to read.
3. **Watch first, then read.** A path is registered before its first read, so a
   write between the two is reported. A path whose inode was replaced is
   registered again.
4. **One deadline, worked out from state.** Everything that really is due at a
   time (the recovery ladder, a held record's one redelivery, the silence sweep,
   the rescan) gives its next instant, and each turn of the loop arms one timer
   for the earliest. It is computed afresh each turn, so no re-arm can be lost,
   which is the danger `recoverTick`'s comment describes. Work already pending
   (a sliced boot walk, a heal) continues at once and still yields to changes.
5. **A held record is not hurried.** It is delivered again when the file has
   grown, or after today's one second. A change that added no bytes does not use
   up its one redelivery.
6. **Bursts do not flood the store.** The first change of a quiet file is read at
   once. While a file keeps changing, its next read comes no sooner than four times
   as long as its last store write took, so one file takes at most a fifth of the
   store's time however fast it is written. That is a ratio and not a window, so a
   test pays a few milliseconds.
7. **The 30 s rescan stays, and tells on the events.** It remains the authority
   on what exists. If it finds unread bytes that no event reported, that is a WARN
   naming the file. A path that cannot be registered is an ERROR.

`--poll-interval` goes away with the poll.

## The tests

`test-tier-moves` keeps 4 of the 134 sidecar integration tests
(`tier-moves/STAY.tsv`); the rest become unit tests or go. So the 97 waiting tests
above leave with them, and this change is justified by the delay the user sees.

- The loop's new parts get unit tests of their own: which paths changed, the next
  deadline, the held record, the spacing of a burst. The changes are handed in and
  the clock is the fake, so none waits.
- One unit test covers the real kernel watch per kind of change.
- The four that stay wait on the fake store's own signal for each write it takes,
  and on the log file's changes, never on a ticker.
- Every helper keeps its failure bound and also ends when the sidecar exits.

## Goals

- Median pickup under 0.05 s, measured the same way on the live sidecar.
- No more sidecar CPU than today (0.03 cores averaged over a day), and no more
  store writes than one per change when a file is quiet.
- None of the four staying integration tests waits on a poll.

## What it waits for

`shared-clock`, which rewrites the same loop's tickers, and `cheap-test-harness`,
which is editing `kernelevent`. The movers' sidecar tests must also have landed, or
agreed to drive a read directly and not through the poll.
