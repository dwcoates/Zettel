# A test run says it waits for a RAM disk

A test run takes a RAM disk before it plans, and the host's runs share a bounded
amount of memory for them. A run that waited printed nothing: `zettel test run`
showed no `planned` for as long as the wait lasted. On 2026-12-23, 98 of the last
100 runs waited, half of them over 641 seconds, and several agents took such a
run for a hung one and stopped it, which put them at the back of the crowd
again. The run now says what it waits for, and when the wait ends.

Designed autonomously (no co-design was asked for).

## Assumptions

- Built: two events on the stream `zettel test run` already prints. No frontend
  component is new. The merge bubble's tests tab keeps reading the same wait off
  the gate's log lines (`tools/test/runner/seatwait`).
- Systems: the runner (`testrun`) writes the events, the daemon relays them
  verbatim (`src/daemon/internal/server/runtests.go`), and the command line prints
  each event as it arrives.
- Every change is an addition. A daemon or a command line from before it relays
  and prints an event with no arm it knows.

## Iteration sequence

The event's arms, then the wait's reason, then its holders, then its end.

## Landed changes

### `testrun.v1.TestRunEvent` gains `waiting_for_ram_disk` and `ram_disk_wait_ended`

- What: a run states its wait when it begins and each time what it waits for
  changes, then its end once, before any other event. `refused` and `aborted`
  are now a run's last event rather than its only one, since a run may have
  waited before it.
- Why: the owner's agents could not tell a waiting run from a hung one.
- Consequences:
  - The runner opens its event stream before it takes its RAM disk, not after.
  - A reader that took the first event for `planned`, `refused` or `aborted`
    would be wrong. None does: the daemon and the command line switch on the arm.
  - A run stopped while it waits states no end, as a run stopped at any other
    point does. The daemon already answers that as a run that never said how it
    ended.

### The reason is a choice of four

- What: outranked, in line with the number of runs ahead, no room for the disk,
  or low memory. Each carries only the figures that mean something for it.
- Why: "in line behind 3 runs" is what a waiting agent can act on. The log line
  folds it into "ceiling", because a daemon that predates a reason refuses the
  line that names it (`tools/test/runner/seatwait.Parse`). The event has no such reader, so
  it names the reason apart.
- Not embedded from `frontend.v1.FeedMergeTestsRunSeatWait`, which holds the
  same facts: that message is what the merge bubble draws, resolved by the
  daemon, while this one is what the runner states. The runner imports no
  frontend message.
- Consequence: the number of runs ahead comes from the numbered tickets of a
  rank's line (`tools/test/runner/internal/seats/line.go`), so the wait is stated again
  each time the run at the head of the line is served or leaves. A run in line
  looks at nothing else meanwhile, so the holders it named can be out of date.

### A holder is a workspace by name, or a process by its id

- What: each run holding a disk, as the seat's own record names it.
- Why: it tells a waiting agent whose run it waits for. The name is the one
  recorded when that run started, since the runner has no registry to resolve a
  later name from.

### The end says whether the run has its disk

- What: how long the run waited, and granted or failed.
- Why: a wait that failed does not stop the run. It goes on the host's own disk,
  and a reader is told so rather than left to infer it.
