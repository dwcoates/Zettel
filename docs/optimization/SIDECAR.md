# Area 9, the sidecar

Team `perf-sidecar`, of `production-performance`. It owns
`agent-shim/claude/shim-sidecar` and `daemon/internal/sessionwatcher`. How the
sidecar waits on the kernel is `WAITS-SIDECAR.md`.

Read on 2026-12-24, for the 24 hours before unless stated. The host was busy
(load 50 to 85) and its vnode table was full, so a stat of a file nobody holds
open often reads the disk.

## Where the cost goes

- **Idle:** 95 CPU-seconds an hour, the same in every night hour in which it read
  almost nothing from disk.
- **The day:** 3,487 CPU-seconds, 15.5 GB read, 0.1 MB written.
- **Busy**, a 92 s profile of the live process, 9.0 CPU-seconds: the change probe
  27%, re-reading the shim's identity records 19%, the full scan 12%, polling
  transcripts 8%, forwarding log records 6%, probing locks 5%.

| # | What | Measured | Change |
| --- | --- | --- | --- |
| 1 | The full scan every 30 s | about 8,440 files; 0.5 to 0.8 s of CPU, 3.5 to 5.5 s of wall, up to 43 MB read; no answer is read while it runs | `sidecar-cheap-rescan`: list again only directories that changed |
| 2 | Asking whether each dormant transcript owes a re-derivation | 0.11 s of CPU and 1.1 s of wall a scan, 7,337 files | the same |
| 3 | The shim's identity records | 28 ms a refresh, 355 files; 3.2 ms of CPU a tick for two fingerprints | the same |
| 4 | Files of an ended session dropped and taken back | 163,217 admissions and 195,875 `spool-claim` records for 710 files, of about 274,000 records in all | `sidecar-drained-stays-dropped` |
| 5 | One record for each new spool | 10,024 | the same |
| 6 | The change probe | 2.4 of 9.0 CPU-seconds, three quarters of it stats of directories | `sidecar-kernel-events` |
| 7 | One record for each batch read | 34,000 `tail-pickup` | `sidecar-lock-events`: the pickup design below |
| 8 | Reading a transcript from its start for keep-alives | the 1,086 transcripts written that day hold 1.7 GB; there were 8 restarts | the design below |
| 9 | Probing workspace locks | 2.5 ms of CPU a tick, 285 locks | `sidecar-lock-events`: the lock design below |

**Rows 1 to 3 are done** by `sidecar-cheap-rescan`. The table above is what they
cost before; this is what the code cost before and after, run by itself in a
program that only reads the live tree. The host was busy both times, so CPU is the
number to compare and wall time is not. Disk reads are the kernel's count for that
process. All on 2026-12-24.

| # | What | Before (01:34, load 94, 8,540 files) | After (02:10, load 43, 9,426 files) |
| --- | --- | --- | --- |
| 1 | A scan with nothing changed | 0.45 to 0.69 s of CPU, 1.2 to 4.6 s of wall, 0.1 to 20.1 MB read, in five scans | 13 to 26 ms of CPU, 18 on average; 13 to 26 ms of wall; nothing read, in five scans |
| 1 | The first scan of a process | the same | 0.24 s of CPU, 0.67 s of wall, 12.3 MB read |
| 2 | Which dormant transcripts owe a re-derivation | 24 to 219 ms of CPU, 0.03 to 1.28 s of wall, up to 26 MB read, in two passes over 7,742 files | not taken by itself: one walk of about 4,300 cursors in memory, and no file is asked |
| 3 | A refresh of the identity records | 17 to 24 ms of CPU, 20 to 111 ms of wall | 0.6 to 1.2 ms of CPU; 6 to 13 ms once every five minutes, when all are read again |
| 3 | The identity check of a tick | 2.0 to 4.8 ms of CPU, two looks at every directory | 0.8 to 1.5 ms of CPU, one look at every directory and one at the links alone |

- The first table's row 1 stands as it was read from the live process. Alone, the
  scan was a little cheaper: its lower end is 0.45 s and it read at most 20.1 MB.
- The second look of a tick stays. It runs right before the transcripts are read,
  and a link that lands between the two looks would otherwise be missed by that
  read, whose rows stay under the wrong conversation.
- Row 2 was 0.11 s in the live process, inside the range above.
- A scan now costs one stat for each directory, link, meta file and held
  transcript, about 13 ms of system calls in a profile of 100 scans. It grows with
  those, not with the number of transcripts.
- From the landing on, `zettel_sidecar_scan_seconds`,
  `zettel_sidecar_scan_directories_total` and `zettel_sidecar_read_bytes_total`
  hold the live figures.

Rows 1 to 3 and 9 add up to the idle cost, by arithmetic. The metric after the
landing is what confirms it.

## Not worth doing

- **`sessionwatcher`.** It has no poll. In a 102 s daemon profile taken minutes
  after a restart, 16% of the CPU passed through it, but nearly all of that was
  the feed's and the footer's resolvers, which it calls. The same holds for the
  89 MB of heap under it.
- **Holding whole records in memory.** The sidecar's live heap was 31 MB, of which
  the largest part was 5.6 MB for the list of dormant files. No transcript bytes
  stood out.
- **Fewer store transactions.** 595 of 34,426 batches carried no record, 1.7%.
  Merging batches would delay answers. To be looked at again once reads follow
  the kernel's events, which may make batches smaller.
- **Rewinding a transcript that was silent for over 60 minutes with a call open.** A
  watch started in that time does not re-read the call, so its late result is stored
  unpaired. In the 426 transcripts written on 2026-12-26, 2.4 GB, none of 50,785 tool
  results came after such a silence.
- **Remembering the rewind of a transcript whose position stays short of its end.** It
  is scanned back again at each restart or outage, at most 4 MiB a file. Only a file
  being written then, or a parked one, is in that state, and there were 8 restarts in
  the day measured above.
- **Timing every byte once in the pickup histogram.** A second store outage during the
  re-read after a first can count some batches twice. Only the metric is affected.

## Design: a restart reads only the keep-alive lines

Built, and deployed 2026-12-26 04:54. What it does live, and the one reader it left,
are under "What a restart reads" below.

A reader that resumes past the start of a transcript must know which earlier
records a keep-alive produced, because later ones may descend from them. It finds
out by reading everything before its position, once per file after every restart,
at the file's first new bytes.

What is needed is small. Of the day's transcripts, 102 hold keep-alives. Their
keep-alive lines are 29 MB of 1,207, and the offsets of those lines encode to a
median of 28 bytes a file, 2.3 KB for the worst.

- `store.v1.CursorState` gains an optional `keepalive` message: the byte offsets
  of the keep-alive records before `offset`, in ascending order, as differences.
- Every advance by a sidecar that knows the message says one of two things: the new
  set, or that the set is unchanged. The store keeps the offsets, and beside them
  `through`, the position they are complete to.
- A new set puts `through` at the new position, in the advance's transaction.
  "Unchanged" does so only if `through` equaled the position before the advance.
  An advance that says neither leaves `through` behind.
- The store serves the set only while `through` equals the cursor's position.
  This is for a rollback: an older sidecar moves the position without a word about
  the set, and an older store does not know the table. Either would otherwise leave
  a set that lacks the newest keep-alives and looks whole.
- One case stays open: a file rewritten in place under the same inode while no
  sidecar sees it shorter than its position. It can happen under any build, when the
  file is at least as long as the position again before the next poll. It can also
  happen while an older sidecar or store is in charge, when the rewritten file is
  read to exactly the old `through`. The old set is then taken for the new bytes. A
  stated line that is no keep-alive's is caught at ERROR, a missing one is not.
  Transcripts are only appended to, so this is accepted.
- On a resume it reads exactly those lines and classifies them with the same rule.
  An offset at which no keep-alive record starts is a violated invariant: it is
  recorded at ERROR and the file is read from its start, which is the full answer
  and not a guess.
- "Unchanged" is said only of a set the reader itself had committed, so a
  resumed reader's first advance states its set whole. The cursor it resumed from
  may have been carried from an earlier spelling of the file's identity, under
  which the store keeps the set.
- An advance also says neither when the file is of a kind whose reader does not
  classify keep-alives, which is every kind but a session transcript, and when the
  reader resumed without the set and has read nothing since.
- A cursor served without the message has no set that is complete. The file is read
  from its start once, and the set is stated from then on, empty or not.
- A rotation, a truncation or a re-derivation starts again at 0 with the empty set.

Rejected: walking back from the position along `parentUuid` until a prompt
decides. In 2,135 transcripts it was right for every record that is prose, and it
needs a read from the start in 371 of 47,930 other cases, mostly compactions. But
nothing makes the vendor keep to that shape, and a wrong answer stores a
keep-alive as a message. The stated set cannot be wrong that way.

The offsets are kept apart from `through`, so an ordinary advance writes one small
row more and never the offsets.

**Where the store has moved since.** The database file is rewritten compact while the
store serves (`STORE.md`). The rewrite takes its tables from the file's own schema and
follows changed rows by their rowid, so both tables are ordinary ones with a rowid. The
rewrite's tests hold rows in each of them. An older store that does not know the tables
still deletes their rows with the cursor's, by the foreign keys.

**Each pair a deploy or a rollback can run:**

| Sidecar | Store | What a resumed reader is given |
| --- | --- | --- |
| new | new | the set, once it has been stated |
| old | new | nothing: its advances say nothing, so `through` stays behind the position |
| new | old | nothing: the old store passes over the message and serves none |
| old | old | nothing |

After any of the last three, a new pair finds `through` behind the position of every
file that grew, serves no set for it, and the file is read from its start once. A file
that did not grow keeps its set, which is still whole. The exception is the rewritten
file described above.

### What a restart reads

With test data, 2026-12-26: a transcript of 104 MB with 40 keep-alives of two lines
each, one line added after the position, through the real handler.

| | Read | Time |
| --- | --- | --- |
| Without the set, as before | 104,240,617 bytes | 515 ms |
| With the set | 320,168 bytes | 0.4 ms |

Live, `zettel_sidecar_read_bytes_total{file="transcript"}` at the first scrape of a
process, a minute or less after its start:

| Processes, 2026-12-25 to 26 | Read by then |
| --- | --- |
| 7 of the build before | 684 to 1,033 MB |
| the first of this build, which had no sets yet | 882 MB, and 1,426 MB 50 minutes later |
| the 14 after it | 215 to 258 MB, and at most 385 MB 80 minutes later |

At 09:34 the store held 82 sets, all complete, and the log held no `keepalive-lines`
error.

**The rest was one transcript.** 194 of those 215 MB were read to learn the workspace
of a single session. It had begun in one directory and moved to another, and the
sidecar read forward to the first record that names the directory its folder is called
after, which is 194 MB into 343. It now reads the first 64 KiB, which is enough for
nearly every transcript, and then backward from the end, where a moved session names
the new directory. That transcript costs 131,072 bytes and 0.3 ms, from 193,585,331
bytes and 1.2 s. By subtraction a restart then reads 21 to 64 MB. By a count over the
62 transcripts changed in the hour before, 53 MB, nearly all of it is the turn in progress of each transcript changed within the hour: found by the backward
scan, then read again. That grows with the sessions at work and not with their history.

**To check after the deploy:**

- The first restart after it: the same counter, a minute after the start. Under
  50 MB is the goal, and 21 to 64 is what the arithmetic says.
- No `keepalive-lines` record at ERROR in the sidecar's log. One is a set that was
  wrong for its file.
- `resolve-transcript-workspace` at INFO with reason `first_cwd_fallback` names a
  transcript that is still read whole at each restart, because no record in it names
  its folder.

## Design: a session's start and end are events

Built by `sidecar-lock-events`, 2026-12-24, with one correction, below.

`sidecar-kernel-events` ends the poll of files, but keeps one look a second,
because taking or releasing a workspace's lock raises no event it watches. That
look asks all 285 locks: 2.5 ms of CPU every second is 0.0025 cores, more than twice
the idle goal by itself.

Both edges can be events. Tried on 2026-12-24, on macOS 26, with a program of its
own on a file of its own:

| What happened to a watched lock file | What the kernel reported |
| --- | --- |
| The holder was killed, or its input ended | `NOTE_FUNLOCK`, 0.7 to 4.1 ms later |
| The holder unlocked it | `NOTE_FUNLOCK`, at once |
| The lock was taken | nothing |
| The lock was taken and the holder set the file's times | `NOTE_ATTRIB`, at once |
| A claim was refused, or the sidecar asked with `F_GETLK` | nothing |

- **The end needs only the watch.** `kernelevent` asks for `NOTE_FUNLOCK` too. The
  kernel raises it however the holder dies, so no program has to remember to say so.
  On linux the holder's close of a file it opened for writing is `IN_CLOSE_WRITE`,
  which is asked for already.
- **The start needs one act.** `shim-lock` sets the lock file's times once it holds
  the lock and before it answers `locked`. So the event is raised before the shim's
  session does anything at all.
  - It is done in `claim(fd, stdout, log)`, on the descriptor, after the lock is
    taken. `land-session-helpers` brings that function, which both of `shim-lock`'s
    forms go through, so the change is built on that branch and lands after it.
    `perf-shim` owns the helper, agreed, and reviews it.
  - In the newer form the shim opens the file and holds the lock itself, and the
    helper exits at once. `perf-shim` tried both events with that form on macOS: the
    helper's exit raises nothing, and the shim's death raised `NOTE_FUNLOCK` after
    1.2 ms. Linux has not been tried.
  - A refused claim does not touch the file. A failure to set the times is an ERROR
    and the claim stands: the lock is held, and the rescan finds it.
- **A handover is an end and a start close together.** The lock is let go and taken
  again, so the conversation may drain for an instant before it is active again.
- **An event is a reason to ask, never the answer.** The sidecar asks `F_GETLK` about
  the one lock the event names. A late, doubled or foreign event costs one question.
- **Watch first, then ask**, as for files. A lock taken between the two is reported.
- **A lock file that does not exist yet** is made by the first claim. Its directory
  is watched, and so is the shim's identity directory, which a new workspace's
  session writes.
- **The rescan asks every lock**, as today. It finds a claim made by an older
  `shim-lock`, which says nothing, within 30 s. That is only so after a rollback of
  `shim-lock` alone, which the deploy does not do.
- **The look runs only while something needs it**: a path the kernel refused, or a
  file held for a reason that can end without an event. Backfill requests are a
  directory, so they are watched. With none of those the loop has no deadline but
  the rescan.

The correction: **on linux the event can come before its answer.** The kernel reports
the holder's close (`fsnotify_close`) just before it lets the lock go
(`locks_remove_file`), both in `__fput`. The question can then find the lock still
held, and nothing further is reported. So a lock still held when its event named it
is asked about once more a second later. macOS posts `NOTE_FUNLOCK` only after the
unlock succeeded. Read in the sources of both; linux has not been run.

What the design left open:

- A path that is not there yet is reported by its directory, so it needs no look
  while the kernel reports that. Without this a workspace whose lock file nobody has
  made would have kept the look running for good.
- `<state>/shim` or the lock directory missing altogether, on a machine where no shim
  has run, still needs the look: nothing above them is watched.
- A watched file that was deleted used to be tried once a second for as long as its
  session lived. It is forgotten after the second try now, unless an open run waits
  on it.
- The sidecar makes the backfill requests' directory, so there is one to watch.
- A drained conversation is retired at the end of a rescan too. The look used to do
  it, and between two rescans there may be none.
- The daemon's own probe of a lock takes it and lets it go, which is an event. It
  runs at a boot and at a spawn, and costs one question.

What is left when nobody writes is one rescan every 30 s, about 20 ms of CPU, and the
locks asked once in it. That is under 0.001 cores, by arithmetic.

## Design: a pickup is counted, and stated once a burst

Built by `sidecar-lock-events`, 2026-12-24.

Each batch read wrote one INFO `tail-pickup`: 34,000 a day, 14% of the records left
after rows 4 and 5. Kernel events make batches smaller, so there will be more.

- Each pickup is stated at debug, with what it says today.
- A file's burst is stated at INFO once, when the file has been quiet for one rescan
  or is dropped: the offsets it went from and to, how many batches and records, and
  the slowest pickup with its record's time.
- The first pickup of a file by a process stays INFO. It is what says that the file
  is read at all.
- A histogram, `zettel_sidecar_pickup_seconds`, holds every delay from the vendor's
  timestamp to the store's answer. `test-waits` measures the same delay from the
  records today, so the histogram lands with the change, and they are told first.
- A batch that fails is stated as it is now.

What the design left open:

- The delay is that of the batch's last record that carries a timestamp, as
  `test-waits` measured it. A spool's bytes carry none.
- A record from before the process began producing is not in the histogram, nor is a
  re-derivation: a restart's backlog waited for a reader and not for this one. Both
  are in their file's burst.
- A burst also ends where the file is replaced or cut short, and at an orderly stop.
- During the startup catch-up every pickup is counted by the one `catchup-summary`
  record, as before, and so is every burst.
- Nothing in production reads `tail-pickup` records. Of the integration tests,
  `sigterm_batch_test.go` read them at the default level, and now asks for debug.

## What the log should hold after rows 4, 5 and 7

An estimate, not a measurement: the 274,437 records of the day before
2026-12-24 01:25, with the finished changes applied to them by arithmetic.

| Records | That day | Expected |
| --- | --- | --- |
| `spool-claim` | 198,394 | about 700, one for each spool |
| `tail-pickup`, and the new `pickup-burst` | 34,054 | about 6,300: 1,031 files, 5,300 bursts |
| `identity-resolve` | 13,563, of which 13,473 for one session dropped and taken back | about 100 |
| `hold-spool` | 11,291 | at most 2,880, two a minute |
| `watched-set` and `rescan` | 5,195 | fewer, as most told of files taken back |
| everything else | 11,940 | the same |

That is 21,900 to 27,100, so the goal is just missed if `watched-set` and `rescan`
stay as they are, and met as they fall. Forwarding records was 6% of the busy
CPU, and falls with their number, so it gets no change of its own. The live count
after the landings decides.

## Goals

| What | From | Goal |
| --- | --- | --- |
| Idle | 0.027 cores | under 0.001 |
| Disk reads a day | 15.5 GB | under twice the bytes the vendor wrote |
| Log records a day | about 274,000 | under 27,000, no fact lost |
| A scan with nothing changed | 0.5 to 0.8 s of CPU | under 20 ms |
| Bytes read again after a restart | up to 1.7 GB; 215 to 258 MB since 2026-12-26 04:54 | under 50 MB |
