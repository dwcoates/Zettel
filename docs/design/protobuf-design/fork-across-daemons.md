# A fork whose parent another daemon serves

During a handover an older daemon goes on serving each workspace that is busy on
it, while the newest makes every new workspace. A fork's parent may therefore be
served by a daemon other than the one making the fork, and that daemon alone has
the parent's shim, its delivery hold and its turn ends.

## Core design principles

- A fork carries only finished turns whichever daemon serves the parent, by
  construction. A daemon never answers for a session it does not serve, and a
  serving daemon that cannot be asked refuses the fork.

## Landed changes

### The fork point is asked of the serving daemon, which holds the parent

- WHAT: `zettel.v1` gains `HoldForkPoint` (a stream: probe, hold or await) and
  `ReleaseForkPoint`. Both are daemon to daemon.
- WHY: the serving daemon is the only one that can name the point and keep the
  parent from starting a turn while the child's shim makes the fork.
- WHY A RELEASE CALL: a hold can be lost while the fork is being made (the
  serving daemon exits, the stream drops, the bound passes). The fork is recorded
  only when the release answers that the hold still stood.
- A HANDOVER THAT GAVE UP ON OFFERING THE PARENT WHOLE waits for no hold
  (`src/daemon/internal/rollout/handover.go`, `surrender`). So whether the serving
  daemon still serves the parent is asked again once the fork is made, while the
  hold stands: at the release or, for a parent served by the daemon making the
  fork, before it is recorded (`Fleet.ForkPointStands`).
- A `whole` POINT IS LOOKED AT AGAIN THERE TOO. It names no record to end at, and
  the hold keeps out prompts, not a session starting or a turn the vendor starts.
  A point that is no longer `whole` refuses the fork.
- ALTERNATIVE REJECTED: having the serving daemon make the fork. The vendor's
  fork is written by the child's shim, which only the daemon making the fork
  holds.
- ALTERNATIVE REJECTED: comparing the point before and after the fork. It reads
  two instants and says nothing of what ran between them.
- COST ACCEPTED: an older daemon that does not serve these calls refuses them, so
  a fork of a parent it serves is refused, saying so, until the parent moves.
- WHO SERVES THE PARENT is read from its serving row first. This daemon's own
  standing answers "owned" of a workspace it knows nothing about, so it decides
  only where no row names another live daemon.
- A PARENT THAT MOVES is followed: a daemon answering it does not serve the
  parent, or one that no longer runs, held nothing, so the row is read again and
  each daemon is asked at most once. A daemon that stopped serving goes on being
  named by its rows until it exits, so its exit is waited out first, bounded
  (`forkpeer.DefaultLeaveBound`).
- WHAT THE HOLD STOPS is prompts. A turn the vendor starts on its own is left out
  by the shim's cut, which names a record: the last of the newest concluded turn;
  with none concluded, the record its resume started from; and with no such record
  the opener of the turn in flight.
- A RESUME AT A CUT STARTS FROM THE CUT. The transcript still holds the branch a
  rollback dropped after it, which a shim that resumed there leaves out of the
  point it names.
- A ROLLED-BACK TURN IS IN NO FORK OF A WORKSPACE, WHOLE OR CUT. A parent rolled
  back with nothing sent since still ends on the dropped branch in its transcript,
  so `shim.v1.ForkSessionRequest.rolled_back_turns` states every rolled-back turn.
  A `whole` fork ends where a resume would start (the shim's `readLiveChain`); a
  point that names a record on the dropped branch is refused (`record_absent`),
  as is a cut before an opener filed just after that branch, which only a shim of
  an earlier build names while its turn runs;
  and a parent whose live end cannot be read is refused (`transcript_unreadable`).
  The same turns are recorded as uninherited, because the parent's book, which the
  fork's past is read from, still holds them.
  - THE POINT CARRIES THEM (`conversation.v1.ForkCut.rolled_back`), as the shim
    that names it knows them: the daemon records a rollback only once the shim's
    account of its settling arrives, which the point may overtake. The daemon's
    record stands in for a parent no shim runs, and for a shim of a build before
    the field.
  - NOT COVERED: a fork taken in the moment after a rollback from a shim of a
    build before the field, which names the dropped turn while no record holds the
    rollback yet; and a fork of a transcript FILE, whose rollbacks no record here
    names.
- A CONVERSATION WITH NOTHING RECORDED IS NOT FORKED: just started, cleared, or
  rolled back to empty. Its shim answers `nothing_finished`, so the create is
  refused before anything is made. With no shim running, the create cannot tell,
  and the bring-up is refused by the child's shim (`unknown_session`, or
  `conversation_emptied`).
- WHAT IS STILL FORKED WHOLE: a conversation whose transcript held no record when
  its shim took it up and in which no turn has concluded since, one whose shim is
  connected and has started no session (one at its cold gate), one no shim runs
  (up to its live end, if it was rolled back), and one whose idle shim is of a build before the cut at a resume's record.
- A TURN THAT WAS CUT SHORT IS A FINISHED ONE. A turn whose shim died or was
  replaced is closed as interrupted, as one the user stopped is, so a fork carries
  it as far as it came. What Zettel sends to continue it is a turn of its own
  (`src/daemon/internal/promptqueue/restartredrive.go`), which the fork leaves out
  until it ends.

### The fork-point messages moved to `conversation.v1`

- WHAT: `ForkPoint` and its arms, `ForkRecordToken` and the former
  `shim.v1.GetForkPointSuccess` (now `conversation.v1.ForkCut`) moved. Field
  numbers are unchanged, so a running shim of the previous build stays
  wire-compatible.
- WHY: both the daemon-to-shim surface and the daemon-to-daemon one carry them,
  and `zettel.v1`, which the webapp generates, imports nothing of `shim.v1`.

## Implementation consequences

- This daemon holding no client of the parent's shim is never read as nothing
  running it: the whole transcript is forked only on the serving daemon, and only
  when the workspace's kernel lock is free (`src/daemon/internal/workspace/forking.go`).
  A held lock with no client is a shim being adopted, handed on or stopped: the
  fork waits, bounded, for the connection, the move or the end.
- A held create waiting on its requester's first turn waits at the serving
  daemon (`Fleet.ForkableLatch`), whose turn ends are the only ones that fire. A
  requester that moves mid-turn is waited on where it went.
- The subagent fork's spawner is found from disk (`internal/subagentmaker`), so
  every daemon answers it alike; it needed no change.
