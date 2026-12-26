# A rollback asks before it ends background work

## Problem

Rolling a conversation back restarts the vendor's process. Every background
shell, subagent and monitor runs inside that process, so all of them end, and
the person was never told. The owner ruled on 2026-12-26 that a rollback asks
once, after it has been chosen, and only when background work is running: "This
will stop <number> background processes. Continue? (y/n)". It changes the
earlier ruling that a rollback never asks, for this one case.

## Assumptions

- Detached work of every kind lives inside the vendor's process. Observed in the
  shim's rollback, which replaces the query whether files are kept or restored.
- One handle names one item whatever its kind. The shim already states its live
  work that way, and the daemon's live set holds the same handles.

## Decisions

### 1. The daemon decides, and Emacs only asks

- An unconfirmed rollback that would end live work is refused with a typed
  answer, `zettel.v1.RollBackError.confirm_required`, as
  `zettel.v1.InterruptError.confirm_required` is for a stop with live agents.
- So every way in is covered by one check: the rollback commands, the picker,
  the stop key's second press, an edited prompt sent in the old one's place, and
  any client that does not know the arm. Such a client is refused, and ends
  nothing.
- The webapp and the `zettel` command start no rollback.

### 2. One count

- The count is the number of distinct handles live, of every kind together:
  `sessionwatcher.LiveWorkSet.Handles()`, joined with what the shim says is live
  when it is the shim that refuses. The refusal's count is the length of the very
  list the confirmation covers, so the question and the rollback cannot differ.

### 3. A confirmation covers only the work it was asked about

- `zettel.v1.RollbackConfirmation` is an opaque value the refusal mints and the
  resend carries. The daemon keeps which handles it stands for.
- WHY NOT A BOOLEAN: "confirmed" would let work that started after the question
  end unasked. WHY NOT THE COUNT: one item can end as another starts.
- WHY NOT A NEW PLAN TOKEN: the plan and the question are different facts. The
  plan stays the same rollback under the same token, however often it is asked
  about.
- Work that ended since the question is no reason to ask again. Work that
  started is: the rollback is refused with a new confirmation and a new count.
- A plan also outlives the end of the turn it would have interrupted, because a
  person now takes time to answer. A turn that started since still makes it stale.

### 4. The shim holds the rollback to the same list

- `shim.v1.RollBackSessionRequest.may_end_work` names what may end, and
  `shim.v1.RollBackSessionFailure.live_work` answers with everything live when
  something else is.
- WHY: the daemon learns of new work from a stream, so its own check has a
  window. The shim owns the process and checks at the top of the rollback, and
  again once it has stopped the running turn. With files kept, nothing is awaited
  between that check and the restart, so no work can start unseen.
- WHAT IT DOES NOT CLAIM: with files restored, the vendor's own restore call lies
  between the check and the restart. No command restores files today.
- A shim of an older build ignores the new field, so for it only the daemon's
  own check holds, until its session is replaced.

### 5. The first press of the stop key never asks

- It stops the turn. Beside live work of any kind it does not roll the prompt
  back, so a monitor is left running as a shell is. Work the rollback finds that
  the stop did not see is treated the same way.
- Live agents still raise the stop's own question, which is unchanged.

### 6. The automatic caller ends nothing

- A prompt a try-now sent, which the vendor then blocks, is cut out of the
  conversation by the queue so it can wait in the held section again. Nobody is
  there to ask, so while background work is live the cut is not made. The failed
  turn stays drawn as the failed turn it was, which is what already happens when
  a cut cannot be made.
