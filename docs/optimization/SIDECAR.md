# Area 9, the sidecar

Team `perf-sidecar`, of `production-performance`. It owns
`agent-shim/claude/shim-sidecar` and `daemon/internal/sessionwatcher`. Until
`sidecar-kernel-events` lands, `cycle.go` and `internal/discover/change.go`
belong to `test-waits`, whose design is in `WAITS-SIDECAR.md`.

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
| 7 | One record for each batch read | 34,000 `tail-pickup` | after 6 lands, with a histogram of the delay in its place |
| 8 | Reading a transcript from its start for keep-alives | the 1,086 transcripts written that day hold 1.7 GB; there were 8 restarts | the design below |
| 9 | Probing workspace locks | 2.5 ms of CPU a tick, 285 locks | after 6 lands |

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

## Design: a restart reads only the keep-alive lines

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
- On a resume it reads exactly those lines and classifies them with the same rule.
  An offset at which no keep-alive record starts is a violated invariant: it is
  recorded at ERROR and the file is read from its start, which is the full answer
  and not a guess.
- A cursor served without the message has no set that is complete. The file is read
  from its start once, and the set is stated from then on, empty or not.
- A rotation, a truncation or a re-derivation starts again at 0 with the empty set.

Rejected: walking back from the position along `parentUuid` until a prompt
decides. In 2,135 transcripts it was right for every record that is prose, and it
needs a read from the start in 371 of 47,930 other cases, mostly compactions. But
nothing makes the vendor keep to that shape, and a wrong answer stores a
keep-alive as a message. The stated set cannot be wrong that way.

Agreed with `perf-store`, who reviews the store's part:

- It is built on `store-ledger-numbers`, in the cursor code only.
- It joins the merge queue after both `store-ledger-numbers` and
  `land-store-keeps-tables` are deployed.
- The offsets are kept apart from `through`, so that an ordinary advance writes one
  small page more and never the offsets.
- Its tests include an advance that says neither followed by one that says
  "unchanged", an older store's advance, a rotation to 0, and the deletion of the
  cursor row.

## Goals

| What | From | Goal |
| --- | --- | --- |
| Idle | 0.027 cores | under 0.001 |
| Disk reads a day | 15.5 GB | under twice the bytes the vendor wrote |
| Log records a day | about 274,000 | under 27,000, no fact lost |
| A scan with nothing changed | 0.5 to 0.8 s of CPU | under 20 ms |
| Bytes read again after a restart | up to 1.7 GB | under 50 MB |
