# A retry owed as soon as the main agent is free

A failed turn's retry waits for an instant or for the network, and the shim
states which. Once the vendor answers another turn, that wait is void: the
retry is made as soon as the main agent is free, asked for every five seconds,
and was stated nowhere. A daemon whose shim died in that time found no retry
stated, so it owed the workspace nothing and the failed turn's work was lost.

Design mode: autonomous.

## Assumptions

- Objective: a retry the shim still owes is never lost with the shim.
- Built: one more way a pending retry is stated. Nothing new is drawn.
- Frontend: none.
- Systems: the shim (producer) and the daemon's session watcher (reads the
  debt). The footer and the feed receive the statement and draw nothing for it.
- Non-additive: none. What "unset" means narrows, since the owed retry was one
  of its cases.

## Iteration sequence

One stage: the arm on the session statement.

## Landed changes

### 1. `conversation.v1.SessionVendorErrorRetry` gains the arm `owed`

- WHAT: a fifth arm of `stated`, `SessionVendorErrorRetryOwed`, with the attempt
  and the failure, as its sibling arms carry them, and no instant.
- WHY: a debt that lives in one process and is stated nowhere is lost with it.
- WHY NOT `scheduled` with the next beat as its instant: the footer would count
  down to a retry while no fault stands, which the owner ruled out on
  2026-12-23, and the instant would be a guess.
- WHY NOT unset plus the session's busy statement: the vendor's activity also
  stands for work that owes no retry.
- CONSEQUENCES:
  - `src/daemon/internal/sessionwatcher/route.go` reads the arm as a retry still to
    be made, so a departure owes its resumption
    (`src/daemon/internal/promptqueue/restartredrive.go`, `oweRetry`) and
    `TurnMayRun` holds until the retry's turn opens.
  - The footer (`src/daemon/internal/resolve/footer/vendorretry.go`) reads any arm
    but its three as none pending, which is what it must draw here.
  - The shim states the arm once per attempt, never per beat.
- OLD PEERS: an older daemon reads the arm as unset, which is what it read
  before; an older shim never states it. Neither fails, and the debt is kept
  once both are new.

### 2. `shim.v1.RollBackSessionRequest.dropped_turns` covers turns drawn nowhere

- WHAT: the comment alone. A retry's turn, or a turn the vendor started, has no
  prompt row, and the caller names it all the same.
- WHY: the shim refused a rollback past a retried turn, because the daemon named
  only the turns it drew a prompt for.
