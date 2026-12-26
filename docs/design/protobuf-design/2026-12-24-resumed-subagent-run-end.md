# The run of a subagent resumed by a send ends when the run does

Built on 2026-12-25, the shim's change first and then the store's.

## The defect

- A subagent resumed by `SendMessage` runs under the send: the send's call id is the
  run's handle, its `detached_work.origin_unit`, and the activity id of its frames.
- The send settles as soon as the vendor accepts the message.
  `shim-store.internal.db.closeDetachedByOrigin()` ends every row whose origin unit
  settled, so the row ends while the run goes on.
- Read from the live database, 2026-12-24: 301 of 301 such rows ended under one second
  after their announcement. The runs took 2 minutes at the median, 5 at the 90th
  percentile, 41 at most.
- What follows, read from the code and not seen happening:
  - `GetLiveWork` never lists the run. When a shim is replaced while one is running,
    `StartSession` closes every other run that died with the old CLI process, and not
    this one: nothing ever says that it ended.
  - A re-announcement to a new daemon takes the run's owner from that same list, and
    without it files the run under the main agent, also when a subagent sent it.

## What already states the end

The shim's task notification does, and no message has to change.

- `convert/detached.ts` writes the run's terminal as a `subagent` activity under the
  send's activity id, in a row of its own, `resumed-run:<send>`.
- All 301 runs have that row, and it holds a terminal in all 301: 296 successes, 4
  stopped by a person, 1 failure.
- So one activity id carries two facts, and the arm tells them apart. `send_message`
  is the call. `subagent` is the run.

The file plane adds nothing: the sidecar reads the same notification and leaves it,
since it names a call that launched no agent.

## The two changes, the shim's first

1. The store: `settlesOnlyTheCall()` answers true for a settled `send_message` too. It
   already does for a Bash call cut before its result, for the same reason. The run's
   `subagent` terminal reaches `closeDetachedByOrigin()` as it does today, finds the
   row live, and ends it.
2. The shim: `closingInProcessWork()` closes a resumed run under `resumed-run:<send>`.
   - `closingSubagentTerminal()` files its row under `activity:<send>`, which is the
     send's own card. No row was ever live there, so the line has never run for a send.
     With the first change it would run at every replaced shim, and put a lost subagent
     in the place of the message that was sent.
   - The activity id stays the send's, so the store ends the row by it.
   - The key follows from what the record says and never from reaching that branch,
     which also takes a run whose own row the book does not show. Only a unit the book
     shows to be a send, or an announcement whose agent is not the one the handle would
     mint (the rule of `taskUnitTarget()`), takes `resumed-run:<send>`. A spawn keeps
     `activity:<spawn>`.

## Why no row stays live for good

| How the run ends | What ends the row |
| --- | --- |
| It finishes, fails or is stopped | The shim's task notification |
| Its CLI process is replaced or dies | The next `StartSession`, as LOST |
| Its session is never opened again | Nothing, as for every subagent today |

- The announcement is written before the terminal, by one writer, in order. A second
  announcement never reopens an ended row.
- A send to a subagent that is still running starts no run and has no row.
- When a background subagent sent the message, the shim knows no owner for the run and
  writes every frame of it `owner_unknown`. The store files such a frame by the send's
  card, which is in the sender's book, when the run has no row of its own yet
  (`placeUnownedLine()`). Without that, the terminal was dropped and the row stayed live.
- That holds too when the shim saw the agent's own spawn. The spawn's call is not the
  run's, so neither its owner nor its id is taken for the run's (`taskCall()`,
  `rememberToolUse()`).
- ONE CASE IS NOT COVERED. The send's card reaches the record through the sidecar alone.
  A run that ends before it does, with the sidecar down or behind, has its terminal
  answered unplaced and dropped, at ERROR in both logs. The row then stays live until the
  next `StartSession` records it as LOST. The store would have to keep the terminal and
  file it once the card lands (`modules/app/zettel/docs/todo.md`).

## What an old and a new build do together

- A new store with an old shim has the second change's fault, so the shim's change must
  not land after the store's. A landing that holds both restarts the store first, so
  for the length of that rollout a shim of the old build can meet the new store. It
  then writes the lost subagent over the card of a send only when it starts a session
  whose resumed run was announced to the new store and cut off, all within the rollout.
- Rows already ended by their send stay ended: that ending rests on evidence, and a
  later one does not replace it. Nothing is repaired. All but the runs still going when
  the new store starts are over; one of those whose shim is replaced in the same rollout
  is never closed, and its row in the feed stays on its last beat.

## Tests

- Store: a settled send leaves the row live; the run's success, failure and LOST each
  end it; a failed send ends nothing; `GetLiveWork` lists the run in between.
- Shim: a run left behind by a replaced process is closed under `resumed-run:<send>` and
  the send's card stands; a spawn whose start the book does not show is still closed
  under its own key; a re-announcement files it under the subagent that sent it.
