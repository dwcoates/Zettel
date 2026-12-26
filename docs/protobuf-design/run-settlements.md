# GetRunSettlements: a settled run is never tracked again

A detached run that settled can never be tracked again, or concluded LOST, by
any sidecar process, including one started after the settle. The settle is
durable in exactly one place, the run's `detached_work` row, and the sidecar
had no verb to read it.

## The defect (2026-09-30, workspace footer-activity-updates)

- Background Bash run `bs38ysohm`, spawning call
  `toolu_01XEyqbMGgxwBUbC65ofDkHx`, finished normally.
  - At 18:55:30 the sidecar read `EXIT=0` and logged `lost-policy` "run settled
    by a terminal read from its own file".
  - The store took the file-plane terminal: ledger key
    `bash:toolu_01XEyqbMGgxwBUbC65ofDkHx:terminal`, write_seq 351590, at source
    offset 1118, in the same transaction as the cursor advance to 1118.
- Two deploys restarted the sidecar (19:18:34 and 19:22:33).
  - Each new process re-claimed the spool, resumed it at cursor 1118 (its end,
    past the marker), read nothing, and logged "tracking detached run
    kind=shell-spool last_activity_ms=1790808930576" (19:19:07, 19:23:04).
- At 19:27:05 the silence window concluded `went_silent` and minted a LOST
  terminal (write_seq 373625).
  - The store's file-plane supersession let it replace the real terminal.
  - `detached_work.ended_at_ms` became 1790810825213, the LOST instant.
- Root cause: every way a run settles lived only in the sidecar's memory.
  - The four ways are `settling`, `concluded`, `stopped`, and a LOST
    conclusion.
  - The restarted process re-derived tracking from files and cursors, and a
    terminator behind the cursor is never read again.
  - The same was true of an agent run its notification concluded and a run a
    person stopped.

## Landed shape

1. `store.v1` rpc `GetRunSettlements`, under Recovery in `service.proto`
   (`endpoint_get_run_settlements.proto`).
   - Request: `repeated string run_ids`.
     - Each is a spawning call's activity id, which is the `detached_work`
       row's `origin_unit`.
     - It must be non-empty, every id must be non-empty, and it is unscoped,
       like `GetShellRunClaims`.
   - Success: `repeated RunSettlement settled`, where `RunSettlement { string
     run_id = 1; int64 ended_at_ms = 2; oneof ending { on_evidence = 3; lost =
     4; } }`. The `ending` arm is the 2026-12-24 addition below.
   - Failure: `detail` plus `oneof kind { invalid_request{field} |
     storage_failure }`, mirroring `GetShellRunClaims`.
   - No terminal arm: nothing acts on how the run ended beyond what `ending`
     says.
2. Why absence means "not settled".
   - The store answers a run only when every row its origin unit locates has
     ended.
   - A run with no row yet, or with a live row, is absent.
   - "Not settled" is the honest reading of both: the file plane can observe a
     spool before the stream plane announces it, so "no row" is ordinary.
   - Absence is never an error and never a guess that the run ended.
   - A store that cannot answer is the failure arm, never an empty success.
3. Store guard (lead approval, 2026-09-30): a file-plane LOST terminal over a
   run whose row has already ended is refused whole.
   - It answers `invalid_request` naming `entries[i]`, at site
     `lost_over_settled`.
   - The original terminal and `ended_at_ms` stand.
   - It is recorded once at ERROR as an invariant violation.
4. Sidecar (`settle.go`).
   - A watched detached run is queued, and every `watchTargets` pass asks once
     for all queued runs.
   - A run the record holds as ended is settled (`stale.SettledByRecord`, one
     `lost-policy` INFO record); any other is observed.
   - A store failure leaves the runs untracked, with one `run-settlements`
     ERROR, until the next pass.
   - A sweep's conclusions are asked about before any LOST is minted.
   - Every in-process settle goes through `settleRun` into the tracker's
     settled set, and observing a settled run panics.
   - The corrupted `bs38ysohm` row is not hand-repaired.

## LOST or on evidence (2026-12-24)

The sidecar also asks before it writes a terminal from a task notification,
because a transcript's turn is read again after a restart or a store outage and
its notifications with it. "Ended" alone was not enough to decide that.

- The rule, for a run the record holds as ended:
  - Ended on evidence (its own terminator, a stop, an earlier notification): the
    notification adds nothing.
  - Ended LOST: the notification's terminal replaces it. LOST is "we stopped
    seeing it", and a shell that ends while its agent is busy is notified late,
    after its spool may have gone.
- `RunSettlement.ending` is a `oneof` of two empty messages, `on_evidence` and
  `lost`.
  - A bool would make an older store's silence read as one of the two answers.
    An unset `oneof` is neither.
  - No "unknown" arm: unset is the only signal an older store can give.
- Unset, the sidecar writes the notification's terminal and says so at WARN.
  - Both harms were weighed. Writing can replace a terminal with one that states
    the same ending without its output and exit status, and only where the turn
    was read again and its spool is gone. It can also replace a person's stop
    with an interruption that names nobody. Not writing can leave a finished run
    shown as lost for good.
  - Holding the notification back until a store answers would suspend production
    for as long as an older store runs, and forever over a terminal the store
    cannot read.
- The store's source is `detached_work.terminal`, written with `ended_at_ms` in
  the same statement since the table exists, so rows from before this change are
  answered too and no layout changes.
  - The column holds one of two messages, a shell run's `AgentBash` or the
    `AgentFrame` whose activity closed the row, with nothing beside it saying
    which. They are told apart by `AgentFrame.update`, whose field number no
    `AgentBash` terminal uses. A test pins that.
  - A terminal that cannot be read is answered unset, and recorded at ERROR. It
    does not fail the lookup: one bad row would leave every run asked about with
    it untracked.
- A subagent's row is closed by the settle of its spawning activity. A later
  settle does not move an ending on evidence, and replaces a LOST one: before
  this, `closeDetachedByOrigin` closed live rows only, so a subagent concluded
  LOST kept that terminal though the record held how it ended.
- No source existed that needed no contract change and held across a restart. The
  sidecar's own memory of what it concluded LOST ends with its process.
- The LOST terminal has a write identity of its own (`bash_lost`), and so has the
  notification's (`bash_notified`).
  - Every terminal used to digest one identity from the spool's position, and a
    quiet spool's LOST terminal and its later notification are minted at the same
    position. The store absorbed the notification's as a replay, so asking about
    the ending would have changed nothing there.
  - What the shared identity gave, a LOST after an exit absorbed, the store now
    gives by refusing the LOST.
  - LOST rows written before this lands keep the old shared identity, so a late
    notification for one of those runs may still be absorbed as a replay.

## The true ending always reaches the record and the views (2026-12-26)

Evidence replaces LOST, and nothing replaces evidence.

- **The store.**
  - A Bash call a stop cut before any result, and a settled send, end no run: they
    speak of the call (`settlesOnlyTheCall()`). How a run a send resumed ends is in
    `2026-12-24-resumed-subagent-run-end.md`.
  - A shim's ending replaces the LOST terminal the sidecar wrote. The file plane's
    terminal outranks the stream's only when it rests on evidence.
  - An ending that observed no output keeps the LOST terminal's, and never states that
    it is all of it: `conversation.v1.AgentBashOutputText.extent` stays unset.
  - A LOST terminal a revived shim writes over a subagent's ending is absorbed.
- **The live view.** `shim.v1.WatchBash` and `store.v1.WatchBashRun` stand past a LOST
  terminal and end at one that rests on evidence. The daemon retires the run from the
  live set at LOST and keeps its watch.
- **The sidecar.** A stop asks the record exactly as a notification does, replaces a
  LOST terminal, and adds nothing to an ending on evidence. Its own `AGENTS.md` says
  when each is applied.
