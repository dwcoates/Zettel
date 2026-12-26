# What an open session costs

`perf-shim`'s document: the shim, its vendor process and their helpers while a
session is up. The goals and verdicts are in
`scoreboard/production-performance.md`.

## No change of ours reaches 100 MB a session

The goal was one idle session under 100 MB. The vendor process and its helpers
hold 81 MB of it (live median, 2026-12-26), nearly all the vendor's own heap,
which no runtime setting or launch flag we tried lowered. A shim at its own goal
of 40 MB would still leave about 120. Only fewer idle sessions lower the total,
and that is the owner's question in `OWNER-TODO.md`.

## What a shim holds

Heap snapshots of a shim of our own on the mocked vendor, 2026-12-26, resuming a
12 MB conversation of 3,825 records. The live median is 12 MB and 832 records.
The agent SDK was loaded, as it is live. One run each: the footprint moves by a
few MB between runs, the heap by less.

| | Heap in use | Footprint |
|---|---|---|
| Resumed, no turn | 31.0 MB | 43 MB |
| After 160 turns | 36.4 MB | 53 MB |
| After 40 turns, without the agent SDK | 28.3 MB | 55 MB |

Live shims have 36 MB in use and 55 MB of footprint at the median, so this is
what they hold. By part, after 160 turns:

- **The agent SDK, about 8 MB:** 3.1 MB of source, the rest its compiled code and
  objects. It is the difference between two shims, one without it, at 160 and at
  40 turns. It runs the live conversation, so it cannot be let go.
- **Our bundle's source, 3.0 MB.** V8 keeps it to compile functions as they are
  first called.
- **The transcript's index, 2.7 MB** here, 540 to 680 bytes a record. At the live
  median it is about 0.6 MB, at the 90th percentile (2,901 records) about 2. The
  longest conversation seen has 38,340 records, which would be about 26.
- **The rest is spread thin:** Node's own library, compiled code, and small
  objects. Nothing else holds as much as 2 MB.

Nothing holds 5 MB or more and can be let go, so nothing was changed. The 17 MB
between heap and footprint were not taken apart; live, the heap's own
size (42 MB) is 6 of them. Without a session the footprint is 41 to 46 MB.

## The backup's comparison

Each shim compared its whole backup once: at most 20 GB in six hours, over 443
backups by 267 shims (2026-12-26). A shim now leaves a record of what it compared,
and the next one goes on from it when neither file was written since. The whole is
still compared once a day, after a crash, and whenever anything is in doubt. The
design is at the head of `agent-shim/claude/shim/src/engine/backup.ts`.

It costs a stand-down the wait for the vendor to exit, 125 to 254 ms measured on
2026-12-03 and bounded at 762. The vendor writes its last line then, and before
this 363 of 370 backups lacked it (2026-12-26).

## How to read each gain live

`/zettel-metrics` runs the queries; a figure before the change is in brackets.

- **The backup's reads:** `sum(increase_pure(zettel_process_disk_read_bytes_total{process="shim"}[6h]))`
  (14.1 GB on 2026-12-26, 04:00 to 10:00, at 46 shim starts an hour). Compare
  windows with a like number of starts, `zettel_shim_start_seconds_count`.
- **What each backup compared:** `compared_bytes` in the records "backed up the
  vendor transcript" (`shim.engine.backup`). A shim that went on from a record
  compares 1 MB, or what the last shim appended when that is more.
- **How often a record is good:** the records "the transcript and its backup are as
  the last shim left them" against "written since the last shim compared them",
  whose `changed` says which file.
- **What the wait costs:** `--restarts 6h`, `shim_restart` / `stand_down` (p50
  0.05 s, p90 0.10 s), beside `resume` (0.99 s, 1.9 s), which waited for the same
  exit when the old child outlived its shim.
- **A shim's memory:** `quantile(0.5, sum by (workspace) (zettel_process_footprint_bytes{process="shim"}) > 0)`,
  joined to idle sessions by `zettel_sessions_up{reason!~"working|detached_work"}`
  (84 MB before the lighter shim, 55 MB after).
- **A shim after a day's work:** the same query over a shim that has run a day. On
  2026-12-25 four averaged 150 MB, before no reading held a whole transcript. None
  has run a day since.
- **Skills loaded in place:** the records of `shim.engine.skill_reload` (173 in six
  hours) against `daemon.sessionwatcher.skills_changed`, which asks for a restart.
- **Seen in isolated runs only:** the reading peaks of a 202 MB transcript and the
  vendor holder's memory. Their figures are in
  `scoreboard/production-performance.md`.
