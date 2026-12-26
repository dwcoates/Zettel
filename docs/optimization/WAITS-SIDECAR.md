# Area 4, Waits: the sidecar reads on the kernel's events

Lead: `test-waits`. Part of step 2 in `WAITS.md`.

## The delay, measured

Until this change the sidecar looked at every watched file once a second. The
assistant's answer text reaches the store only through it, so every answer waited
for the next look.

- 2026-12-23, the live sidecar's `tail-pickup` records against the vendor's own
  timestamp on the last record picked up, 41 pickups in `.jsonl` transcripts:
  median 0.52 s, p10 0.12 s, p90 0.99 s, longest 1.10 s. For the six that ended in
  answer text the median was 0.59 s.
- 97 of its 134 integration tests take 0.15 s or more and use CPU for less than
  half of it. The sidecar polled every 50 ms there, and the tests' own helpers
  polled every 20 ms on top.

## Why the poll was chosen, and what changed

The sidecar's `AGENTS.md` refused a watch per file because thousands of held
descriptors exhausted the file table on 2026-09-13. At that time
every discovered file was watched. Since `active.go`, only active workspaces' files
are: 219 on 2026-12-23, with 6,526 dormant. Add about 190 candidate directories and
about 308 of the shim's identity-record directories (303 workspaces, 4 of them with
links, 2026-12-24), and the cost is some 700 descriptors, 1.1% of the 65,536 the
host allows.

The host does run out. From 21:35:50 to 21:36:00 on 2026-12-23 opens failed with
ENFILE in the daemon, the store and the sidecar: one test had opened about 45,000
files at once. The table held 14,108 and 21,266 files in two quieter readings that
day. The sidecar's 700 did not and would not decide that, but its design must live
through it:

- A watch already held costs no open, so a shortage does not stop its reports. The
  poll opened files on its ticks, and those opens failed.
- A path the kernel refuses is looked at once a second, and the watch is asked for
  again there. The refusal is recorded at ERROR once per path, not once per try.
- No refusal ends the loop. A follower of the daemon's (`selection_follow`) ended for
  good in that shortage, which is the fault this rule prevents.
- The watches held are a gauge, so their number is seen before it matters.

Rejected: FSEvents. It needs no descriptor per file, but it reports a file's
content change when the writer closes it. A detached shell keeps its spool open for
its whole run, so its output would go unreported. A vnode watch reports each write.

## The design

1. **`kernelevent` is shared.** It moved from `daemon/internal` to
   `zettel/logging/kernelevent`: kqueue on macOS, inotify on linux.
   `kernelevent.PathSet` is a watch that paths are added to and removed from while
   it runs, and that says which changed. A path's reports can be paused and taken
   up again. A signal says there is something to take, and `Take` answers every
   path that changed since the last one, with the refusal for a path the kernel
   gave up. The daemon keeps its own follower (`daemon/internal/pathfollow`),
   because what a shortage means there is the daemon's.
2. **A file is read because it changed.** Each turn of the loop (`loop.go`) takes
   the changed paths. A changed directory is enumerated again and only its new
   entries are classified. A changed file is read until nothing is left. No pass
   over all watchers is left in the ordinary way to read.
3. **Watch first, then read.** A path is registered before it is first looked at,
   so a write between the two is reported. A path whose inode was replaced is
   registered again.
4. **One deadline, worked out from state.** Everything that really is due at a
   time gives its next instant, and each turn waits for the earliest. It is
   computed afresh each turn, so no re-arm can be lost. Work already pending (a
   boot's walk, a re-derivation) continues at once and still yields to changes. A
   re-derivation rests three times as long as each step took.
5. **A held record is not hurried.** It is delivered again when a complete record
   follows it, or after one second. A change that brought no complete record does
   not use up its one redelivery.
6. **Bursts do not flood the store.** The first change of a quiet file is read at
   once. After a write the file is read again no sooner than four times as long as
   the write took, its reports paused until then, so one file takes at most a fifth
   of the store's time however fast it is written. That is a ratio and not a window,
   so a test pays a few milliseconds. It ends at one second, so a store that took
   five seconds for a batch does not hold the next line back for twenty.
7. **The 30 s rescan stays, and tells on the events.** It remains the authority on
   what exists. A change it finds that no event reports within the next second is a
   WARN naming the path. A path that cannot be registered is an ERROR.
8. **What raises no event is looked at once a second, while there is any.** That is
   a refused path, something that could not be read, or a hold found at once. As
   first built the look also asked every workspace's lock and read the backfill
   requests, so it always ran. Both are events since `sidecar-lock-events`
   (`SIDECAR.md`), and with nothing to look for the loop waits for its rescan.
9. **The shim's identity records are watched.** `<state>/shim`, each `<key>/` below
   it and each `<key>/vendor-id`. The named directories go to the identity index
   through one function, `refreshIdentity(dirs)`.

`--poll-interval` went away with the poll. The gauge of held watches is
`zettel_sidecar_watched_paths`.

### What the rescan costs the delay

The rescan holds the loop while it enumerates, whatever the kernel reports. It took
0.5 to 0.8 s of CPU and 3 to 5 s of wall on 2026-12-24, and not the 820 ms measured
on a quiet host. Two things bound that:

- `sidecar-cheap-rescan` made the enumeration list only the directories that
  changed: 13 to 26 ms of wall when nothing did (`SIDECAR.md`).
- Between the rescan's steps the loop reads what the kernel reported meanwhile
  (`readReported`): before its targets are offered, and after every 256 of them.

The enumeration itself is one step, so a line written during it waits for its end.
The pickup delay is measured with the rescan in it.

## The tests

`test-tier-moves` keeps 4 of the 134 sidecar integration tests
(`tier-moves/STAY.tsv`); the rest become unit tests or go. So the 97 waiting tests
above leave with them, and this change is justified by the delay the user sees.

- The loop's parts have unit tests of their own (`loop_test.go`,
  `watches_test.go`): which paths changed, the next deadline, the held record, the
  spacing of a burst, a refused watch, a change the rescan finds. The changes are
  handed in and the clock is the fake, so none waits.
- The real kernel watch is tested once per kind of change, in `kernelevent`.
- The four that stay wait on the fake store's own signal for each batch it takes
  (`awaitTaken`), on the fake daemon's for each record it is sent, and on the
  process's exit, never on a ticker. None of them waits on the log file.
- Every wait keeps its failure bound and also ends when the sidecar exits.

## Goals

- Median pickup under 0.05 s, measured the same way on the live sidecar:
  `zettel_sidecar_pickup_seconds` holds that delay for every batch.
- No more sidecar CPU than today (0.03 cores averaged over a day), and no more
  store writes than one per change when a file is quiet.
- None of the four staying integration tests waits on a poll.

## Measured after

Read on 2026-12-26 at 08:45, from `zettel_sidecar_pickup_seconds` on the live
sidecar since its restart at 04:54 that morning: 9,440 pickups, from the vendor's
timestamp on a batch's last record to the store's answer that holds it. The median
is 0.09 s and the p90 0.15 s, from 0.52 s and 0.99 s.

**What is left is the vendor's own delay.** The delays fall in two groups, one
around 0.01 to 0.02 s and a larger one from 0.08 to 0.15 s. The vendor writes many
of its lines about 0.09 s after the time it stamps on them. In the 119 transcripts
written in the two days before, the last write came under 5 ms after the last
record's time in 47 and 0.08 to 0.15 s after it in 63, 0.089 s at the median. No
reader can have a line before it is written. So the goal of 0.05 s, counted from
the vendor's timestamp, cannot be met, and the two medians being equal says the
sidecar and the store add little to it. How little was not measured by itself.
