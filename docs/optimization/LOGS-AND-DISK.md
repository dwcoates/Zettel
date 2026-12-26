# What the runtime writes to disk, and what it leaves there

Team `perf-logs-and-disk`, area 9. Read on 2026-12-24 between 01:20 and 01:35,
from every log record still on disk (9.9 million), the metrics store, file sizes
and open files. Nothing was run or stopped for it.

## Where it stands on 2026-12-26

Read from the logs on disk on 2026-12-26 at 10:00. The sections after this one are
the first assessment, of 2026-12-24.

| What | Before | 2026-12-26 | Goal |
| --- | --- | --- | --- |
| Logs an hour, at work | 115 MB (12-25, 11:00 to 22:00) | 65 MB (05:00 to 10:00) | about 9 MB, which is 120 MB over 14 hours |
| Logs in the worst hour | 1,378 MB | 109 MB (09:00) | under 100 MB |
| Logs in a day | 1,435 MB (12-25) | 556 MB by 10:00 | under 120 MB |
| `state/logs` | 5.6 GB | 7.7 GB, of which 2.1 GB under the former name reaches its three days that day | under 1 GB |

The hour's goal is far off still, and the 556 MB hold the last hours before the
earlier changes were deployed.

**Most repeats are restarts.** From 08:00 to 10:00 that day about 17 daemons and 11
sidecars started, and each new one stated every old run, every restored row and
every workspace over again. Folding cannot see them: it holds a minute, in one
process.

What `perf-logs-and-disk` changed that day, with what each record had cost in those
two hours, of the 182 MB all runtimes wrote:

| Change | MB in two hours |
| --- | --- |
| Sidecar: the claims one pass leaves waiting are one record a reason, and a claimed run is stated once and not three times | 15.8 |
| Daemon and sidecar: `template` is left out when it equals `message` | 11.9 |
| Sidecar: the store's socket is on the start's record and the store calls', not on all | 2.5 |
| Feed: rows drawn again from their durable records are counted, not listed | 14.0 |
| Footer: a change made to every workspace is one record in the central log, not one for each workspace whose directory is gone | 8.3 |

The parts overlap a little, so together they are at most 52 MB, 29%. No level was
lowered. Each new state is still recorded when it begins: a waiting run by its
claim's record, a row by its first draw, a line by the record that names its
workspaces.

The largest that are left, over the same two hours:

- The first arm and line record of each workspace at a daemon's start: about 6.6 MB.
- `daemon.merge.race_finding`, one record for each unmatched test: 3.4 MB.
- The sidecar's `spool-claim`, `lost-policy` and `record-spawn`: 5.9 MB, one each for
  every run at every start.
- `daemon.feed.row_republished`, each a real change.

The first and the third come down with fewer restarts too.

## Log bytes a day

| Window | Bytes | Of it, repeats |
| --- | --- | --- |
| 2026-12-21, a working day before the program | 371 MB | 106 MB |
| 2026-12-22 | 157 MB | 20 MB |
| 2026-12-23, 11:00, 22:00 and 23:00 only | 2,325 MB | see below |
| 2026-12-23, the whole day | 2,591 MB | 1,953 MB |
| 2026-12-24, 00:00 to 01:22 | 281 MB | about 159 MB |

- A repeat is a record from the same log call, in the same file, with the same
  context but for times and ports, within 60 s of the last one written in full.
- The first two rows are low: the daemon's central log keeps five files of
  64 MB, and its records of those days had already rolled away.
- The 4.7 GB in the area's list is the size of the files written to that day, not
  the bytes written that day.

## Where the bytes go

On the working day (344 MB from 09:00 to 21:59): the daemon's feed 14%, Emacs
12%, the page's composer highlight 11%, the daemon's topbar 5%, response drawing
5%, the sidecar's `identity-resolve` 5% and `spool-claim` 4%. No one call is over
8%, so no single fix is enough.

In the first 82 minutes of 2026-12-24: `spool-claim` 41% (115 MB),
`daemon.server.conn_requestless` 17% (49 MB), `daemon.feed.row_placed` 8%.

What a record is made of, over the working day:

| Part | MB of 371 | Could go because |
| --- | --- | --- |
| `template` equal to `message` | 19 | it says the same text twice; gone from the daemon and the sidecar since 2026-12-26 |
| `message` rendered from `template` | 21 | the template and the context hold it |
| `verbosity`, the directory and its hash, `component`, the store's socket | 71 | the same in every record of a file, or derived from another field |

## Causes confirmed

- **`zettel_log_bytes{runtime="other"}`, 3.4 GB, is log files under the product's
  former name.** Their names begin with the old prefix. `isDaemonLogFamily`
  (`daemon/internal/dlog/retention.go`), the sweep's `workspaceLog` and the
  metric's `logRuntime` all ask for the new one, so nothing removes them, ever.
  The oldest was last written 10.6 days ago, against a retention of three.
- **`daemon.stdio.log.1` has no cap: 108 MB against 64.** The daemon takes the file
  over only when its stdout is the file at that exact path (`adoptStdio`). A
  successor inherits a descriptor its predecessor's roll had renamed to `.1`, so
  it adopts nothing and writes to `.1` for good.
- **`spool-claim`: 634 background commands, 114,676 records, up to 502 for one.**
  `resolveTarget` (`shim-sidecar/held.go`) runs at every rescan and logs the claim
  each time, not when it changes.
- **The shims' reads are the transcript backup.** Each turn end compared the whole
  transcript with the whole copy: 55.4 GB in 1,892 backups by their own records,
  of the 59.7 GB the metric gives. Fixed in two steps; `SESSION.md` says how
  to read what is left.
- **The store's writes rose from about 1 GB an hour to between 8 and 20 at 20:20 on
  2026-12-23.** Its checkpoint records account for 2.6 to 5.5 GB of each hour.
  `perf-store` has the cause and the design, in `STORE.md`.
- **Not confirmed: the daemon's 15 GB written and 43 GB read.** Its logs are at most
  2 GB of the writing. The state database is the other file it holds open for
  writing. `state-operation-metrics` (queued) will say which operations.

## Disk space

"Private" is what no other file shares. Files copied as clones share blocks, so
the sizes `du` prints overstate what a deletion frees.

| Directory | Allocated | Private | What it is, and what removes it |
| --- | --- | --- | --- |
| `state/logs` | 5.6 GB | not read | three days after the last write, but for the 3.4 GB above |
| `state/shim` | 2.4 GB | 1.2 GB | transcript copies; the daily sweep, for closed workspaces |
| `state/deploy/staging` | 1.0 GB | 0 | six builds whose deploy died before its cleanup; the daily sweep, after five days |
| `state/merge-logs` | 0.9 GB | not read | three days; 0.63 GB of it is the gates' event files, which compress 7.7 times |
| `state/wsm.db` | 3.4 GB | not read | 87% free pages; `perf-daemon-state` |
| `store` | 4.4 GB | 0.9 GB | `perf-store` |
| `metrics` | 3.4 GB | 0.2 GB | 30 days; the area lead's implementer |
| `node-store` | 2.4 GB | 1.5 GB | the build's own cleanup |
| `test-passes` | 1.4 GB | 1.3 GB | five days |
| `src` | 1.0 GB | 0 | the source and build of Zettel's Emacs |
| `archive` | 9.8 GB | at least 2.4 GB | nothing; the owner's question |
| the old home (the `zettel` folder of `~/.cache`) | 11.0 GB | 2.0 GB | nothing; Chrome still runs the Claude extension's program from its `node-store`; the owner's question |

## The list, ranked

1. **Fold repeats in every runtime's log writer.** 29% of a working day, 75% of the
   day of the outage. It bounds every loop, those not yet written included. The
   design is below.
2. **Say each thing once in a record.** Up to 111 of 371 MB. The equal template and
   the store's socket are done (2026-12-26). `verbosity`, the directory and its hash
   stay: every reader finds a record by them.
3. **Retention by a log's shape, not its prefix**, with the stdio log always taken
   over: 3.4 GB of disk, once, and no file without a cap.
4. **State a thing when it changes.** All with their owners already, checked on
   2026-12-24: the sidecar's claims and admissions (`sidecar-drained-stays-dropped`,
   `sidecar-cheap-rescan`), the page's composer highlight and response records
   (`feed-log-volume`), the topbar's records (`perf-daemon-views`).
5. **A rule for every directory without one.** Deploy staging left by a deploy that
   died takes no disk space of its own (its files are clones). Done on 2026-12-26: it
   is one of the storage sweep's aged directories, removed after five days. A deploy
   holds the kernel lock of its own staging directory, so one still running is never
   taken, and one the sweep cannot judge stays. The gates' event
   files are already removed after three days, so compressing them would only shave
   about 0.55 GB off a bounded directory. Not planned.

## Found on the way

- **A log whose roll fails once stays shut until its process restarts.**
  `RotatingFile.rollLocked` (`agent-shim/logging/go/rotate.go`) lets go of the file
  before it renames and reopens, so running out of file descriptors at that moment
  closes the log for good. Every later record is refused. The daemon's workspace
  sinks are put out of service by the same failure. A roll that cannot finish
  should go on writing to the file it holds and try again. Built in
  `roll-survives-failure`, reviewed three times and queued. It lands third, after
  `log-retention-gaps` and `fold-repeated-records`.
- **Closed workspaces' logs are discarded by a process that cannot do it well.** The
  storage sweep runs in `zettel-resources`, which has no tally of log sites and
  none of the daemon's open files. So the records it removes may never be counted,
  and it must skip every log the daemon still holds. The rule belongs in the
  daemon, which has both.
- **Emacs's 144 log files under the former name (69 MB) are removed by nobody.**
  Emacs can still write to three of them, so the daemon may not. `perf-emacs` is
  adding their name to Emacs's own sweep.

- **Ten programs dropped the error of closing their log.** Done in
  `logs-age-and-close`. A close answers a failed roll nobody recorded, so dropping
  it lost a failure. The daemon, `zettel-login`, `zettel-watcher`, `zettel-wifi`
  and its thaw guard, `zettel-resources`, `zettel-chessboard`, `zettel-newsdigest`,
  `learn`, `testservice` and `vendor-holder` now close through
  `logging.CloseReporting`, and a rule scan
  (`daemon/reposcans/goscans/logclose_test.go`) refuses a program that does not.

- **A writer that aged its own generations could remove a younger one.** Done in
  `logs-age-and-close`. `RotatingFile.expireGenerationsLocked`
  (`agent-shim/logging/go/retention.go`) looked at a slot and then removed the file
  at that path, holding no lock. While two daemons held one log during a handover,
  the other's roll between the two steps could shift a younger generation into the
  slot, and that one went. Found by reading. A writer now holds the lock of the
  roll's replacement while it ages its generations. Every roll holds that lock, so
  the two never overlap, and a writer that finds it taken removes nothing until its
  next pass. It also leaves a generation that a process still writes: a second
  daemon that had yet to find the log rolled lost what it wrote to a removed file.

## Next: folding in Emacs's log writer

`perf-emacs` agreed on 2026-12-24 that this team builds it in Emacs's log writer.
`fold-emacs-records` is building it on the queued branches `land-collect-while-idle`
and `fold-repeated-records`, and lands after both. The conditions of `perf-emacs`,
which reviews the diff:

- A written record costs under 5 microseconds and 200 bytes of garbage more, and a
  folded one less.
- The table is bounded.
- No repeating timer: one armed only while a count waits is fine.
- A count still waiting is written when Emacs exits.

## Goals

| What | From | Goal |
| --- | --- | --- |
| Logs on a working day | 371 MB, undercounted | under 120 MB |
| Logs in the worst hour | 1,378 MB | under 100 MB |
| `state/logs` | 5.6 GB | under 1 GB |
| Directories nothing prunes or bounds | staging, the old prefix, the stdio log | none |

## Design: a repeat is counted, not written again

- **What repeats.** The same site, level, workspace and context as a record the
  writer wrote in full in the last 60 s. A call names the context fields that only
  measure, such as a port or a duration. Every other field must match.
- **What is written.** The first record in full. When the 60 s end, one record from
  the same site with `repeats`, `first_repeat` and `last_repeat`, and for each
  measuring field its least and greatest value.
- **What a diagnosis keeps**: that it happened, how many times, from when to when,
  and the range of what varied. What it loses is each repeat's own instant.
- **Warnings and errors are never folded.** Each one is written in full.
- **Nothing is lost at an exit.** An orderly end writes the open counts. A kill
  loses at most 60 s of counts, never a first record. A roll of the file writes
  them before it renames.
- **Counts stay true.** The daemon's tally of log sites, which the deploy checks
  read, adds `repeats` to its count. The reader ships before any writer folds.
- **Memory is bounded**: a fixed number of open repeats per file. Past it, the
  oldest is written out and dropped, so a full table costs bytes and not records.
  Measured on 2026-12-24 (`BenchmarkQuietSinks`): 202 bytes for a quiet file, and
  206 KB for one with 256 different records of 300 bytes inside one minute.
- One vocabulary file holds the Go, TypeScript and Emacs writers to the same shape,
  as `proto/vocab/log-timestamp.json` does for times.
