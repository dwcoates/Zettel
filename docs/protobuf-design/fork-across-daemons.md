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
  each daemon is asked at most once.
- WHAT THE HOLD STOPS is prompts. A turn the vendor starts on its own is left out
  by the shim's cut.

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
  when the workspace's kernel lock is free (`daemon/internal/workspace/forking.go`).
  A held lock with no client is a shim coming up, being adopted or being handed
  on: the fork waits, bounded, for the connection or the move.
- A held create waiting on its requester's first turn waits at the serving
  daemon (`Fleet.ForkableLatch`), whose turn ends are the only ones that fire.
- The subagent fork's spawner is found from disk (`internal/subagentmaker`), so
  every daemon answers it alike; it needed no change.
