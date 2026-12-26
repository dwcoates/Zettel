# The prompt path: what sending a prompt costs, and the ranked list

Team `perf-prompt-path`, area 9. Read on 2026-12-23 from the metrics store
(14 days unless stated), the logs that remain, and the state database, without a
profile session.

## What was found

- **The echo is already fast for most workspaces, and slow for repository
  leads.** Over 14 days 255 of 414 echoes took 50 ms or less, and 132 took more
  than 100 ms. Two workspaces account for 123 of those 132. The one still open is
  a repository's lead, where 82 of 86 were slow. The other is gone, so its kind is
  not known.
  - A user's prompt to a lead pauses its production checks before the prompt is
    drawn (`merge.PauseProductionForUser`). That resolved every registered
    repository twice with `git rev-parse`: about 17 processes, one after another.
    They took 75 ms at p50 and 83 ms at p90 on 2026-12-23, over 40 rounds outside
    the daemon at a load of 19. The two file reads that replace them take 0.23 ms.
  - It does so even when the checks are already paused, and then records the
    refused write at ERROR.
  - The processes are not proven to be the whole delay, since the slow echoes took
    over 100 ms. The lead's echo after the change says.
- **Every turn start holds the state database's one connection for about 260 ms.**
  `OpenFaults` scans 81,565 rows to find one open fault. It does not delay its own
  prompt's echo, but any prompt sent in that window waits behind it. The daemon's
  step after the shim takes a turn is 16 ms at p50, 131 ms at p90 and 335 ms at
  worst over 159 turns. `perf-daemon-state` has this.
- **A prompt sent while a turn runs waits for a model's verdict on where it goes.**
  The classifier starts a vendor process for each one. Timed once by hand: 2.81 s
  to the answer from a cold start and 3.19 s to the process's exit, which is what
  the daemon waits for; 0.75 s from a process already started. In the logs, 25
  verdicts took 1.1 to 3.9 s, 1.7 s at the median.
- **The shim takes a turn in 14 ms at p50 and 56 ms at p90** after the row is
  drawn, 742 ms at worst (192 turns). It writes the prompt durably and then reads
  a page back from the store.
- **The sidecar is hardly on this path.** Answer text streams from the shim. 270
  of about 37,000 feed rows were placed within 5 ms of a sidecar pickup.
- **Typing costs one call per edit.** 102,000 `ReportComposerEntries` calls in 7
  days, 0.7 ms each in the daemon. The page also logs a record at INFO for each
  one, whether or not anything changed, and re-marks every drawn row.
- **The first prompt of a newly started shim parses the whole conversation file.**
  The shim looks up whether the prompt is already recorded, in one blocking step.
  A script doing the same took 128 ms for a 3 MB file and 478 ms for 14 MB, once
  each on a loaded machine (2026-12-24). Later turns read only what is new. A
  shim's first turn opens at 50 ms p50 and 243 ms p90, later ones at 25 and 94 ms
  (723 turns in 4 hours), but the file's size did not explain that spread.
- **The echo's clock starts late and misses held prompts.** It starts 3 to 14 ms
  after the send command begins (30 sends), and a prompt held behind a running
  turn is not timed at all.

## Measured, and not worth more work here

- **A prompt waiting behind a turn starts at once.** 9 and 26 ms after the turn's
  end in the two ordinary cases of 5 hours on 2026-12-23 and 24. The others took
  1.3 to 11 s because the session was being replaced at that moment, by a rollout,
  changed skills or a merge. That is the time a session takes to start.
- **The queue's own work after a turn's end has a slow tail:** 32 ms at p50, 259 ms
  at p90 and 2.1 s at worst over 1,260 turns. It holds back only what waits behind
  the turn; the "done" state is drawn before it. The likely cause is the open
  faults scan (item 3), so it is to be read again once that has landed.
- **The sidecar**, as above.

## Answers from the wrong daemon during a handover

While two daemons run, the newer one takes every call, and the older one keeps
serving a busy workspace, sometimes for hours. Nine reads on the newer daemon answered
for such a workspace from its own memory, which holds nothing about it, so they said
"idle". They were found by reading the code on 2026-12-24. None was reproduced.

1. **Changes files under a running turn** (`served-workspace-files`, whose main sync half
   lands first as `land-main-sync-waits`): the main sync
   fast-forwards a main checkout, and a merge that closes another workspace when it
   lands (`-close-after`) removes that workspace's worktree. The rule: outside a landing,
   a daemon never changes the files of a workspace it does not serve. It puts the act
   off until it does. A landing moves its target's checkout whoever serves it, as it
   does with one daemon. The list first named a merge that lands another workspace's
   branch. That cannot happen: no request can carry that source since 2026-10-13.
2. **Wrong answers** (a second change, after the first): a gather accepts a target that
   stands at a question or says it is working when it needs input, a followed
   workspace is reported idle during a turn, hiding a family leaves a child's turn
   running, and a hidden workspace's keep-alives stop. "Running" and "free" get a third
   answer, "served elsewhere", which every caller has to handle. One more is fixed in
   `registry-follow-revision`: a followed link is recorded on the daemon that takes the
   click, not on the one serving the workspace. That change makes the store refuse what
   the wrong daemon writes, so the two land together.
3. **Left until somebody sees them happen**, since the code alone does not settle
   whether they do:
   - The sidebar's memory popup may say that nothing runs in such a workspace
     (`daemon/internal/memorypopup`). It is display only.
   - A finish that waits for a child may miss that the child finished on the other
     daemon (`daemon/internal/workspace/standingfinishes.go`).

## What the shim's turn start costs, before and after

Measured by `shim-turn-start` on 2026-12-24, before and after taken in turn, on made-up
conversations and a private store, at a load of 86 to 126. In ms:

| step | before | after |
|---|---|---|
| look a prompt up, 3 MB conversation, p50 | 11.9 | 0.8 |
| the same, 8 MB | 91 | 2.1 |
| the same, 14 MB | 226 | 6.7 |
| the same, 29 MB | 576 | 11.2 |
| write the row and read the page, p50 | 42.2 | 17.3 |
| the same, p90 | 173 | 102 |

The goal of 20 ms at p90 is not shown to be met: at this load the store call alone
takes longer. It is to be read from live turns, whose records now time each step.

Two things are left to read there:

- **The vendor submit** waits for a keep-alive's rollback, which can replace the vendor's
  query. That may be the worst case seen (742 ms); `submit_ms` will show it.
- **The shim's write to the store has no time limit**, and never had one. It now also
  reads the page, so a stuck read would hold back the session's later rows. The limit is
  two to three times the slowest healthy write in the new records.

## The list, ranked

1. A lead's prompt starts no process and writes nothing when already paused.
2. The classifier answers from a process started while the person types, and its
   answer is used when it arrives, not when the process exits.
3. Open faults are found without reading closed ones (`perf-daemon-state`).
4. Timing for every stage of a prompt, held prompts included, and for the first
   output's way from the shim to the page.
5. The shim's start of a turn: time its steps, and look a prompt up without parsing
   the whole conversation (`shim-turn-start`, in the merge queue). Then a time limit on
   the shim's write to the store, from the times it records.
6. An edit that changes no entry costs the page and the daemon next to nothing.
7. A one-shot's mark is taken back after the prompt is drawn (27 ms, one sample).
   Happens once per workspace: only if the stage timing shows it matters.
8. A prompt to a parked session: agree the boundary with `perf-workspace-open`.
9. A send that takes longer than the 10 s Emacs waits is tried again and must mean the
   same (`held-prompt-references`). Today a question about a card, or a prompt sent with
   highlighted words, can reach the asker as an ordinary prompt as well as, or instead
   of, where it was meant to go. A prompt that quoted a bubble arrives without the quote.
   The held entry will carry what the prompt referred to when it was sent. Read from the
   code on 2026-12-24, not reproduced: 17 of 2,294 sends in 7 days took over 10 s, most
   sends come from agents, which are not affected, and no prompt was held in 12 hours.
10. A prompt the vendor refuses must not cost the failed turn its promised retry
    (`refused-prompt-keeps-retry`). The shim ends the retry when the prompt is submitted,
    not when it is taken, so after a refusal the failed work is lost without a word. The
    daemon goes on waiting for the retry, and a merge or a check that waits for that turn
    stands still until some later turn ends. Read from the code on 2026-12-24. The same
    change ends the retries when a rollback removes the failed turn. Whether an interrupt
    between two tries should end them too is asked in `OWNER-TODO.md`.
    Added on 2026-12-24, also read from the code: a prompt sent while a retry replaces the
    vendor's query is refused and fails, after its row was drawn; it must wait for the
    replacement.
11. A landing that leaves a workspace open must also leave it its session and worktree
    (`served-workspace-files`). Today it removes both by force when the workspace's own
    pull requests are not merged yet, or when the landing could not be stamped, with one
    daemon too. Read from the code on 2026-12-24.
12. Handover edges, one change, started 2026-12-24: a finished workspace can be claimed by
    another daemon; a takeover stops offering queues at the first error; a failed
    take-back leaves the workspace marked as taken; a surrender skips the suspension of
    merges; a merge can wait for the old daemon's exit; a held prompt waits for the next
    roster change; and a workspace whose older daemon died is answered as served here
    before its shim is adopted.
    Three more, from `served-workspace-files`: a finish frees the serving row before the
    session stops and the worktree goes, so a successor can dial the shim in the middle of
    the teardown; a take-back that loses the row to the successor never releases the
    transfer's hold, which then lasts until the process exits; and two landings waited out
    one after the other could take 44 s, more than the 42 s the wait for an adoption has.
    Seen live on 2026-12-24: four workspaces taken back by a daemon started before
    `f78d92b374` stayed drained there, so it refused their prompts and their merges never
    started. That cause is fixed on master.
    At work in `handover-edges`. An Opus review added three: replacements lost when the
    carry fails after the seal, a session left without a watcher when its close fails, and
    perhaps merges taken back while the daemon exits.
13. Retries, the edges left, read from the code by `refused-prompt-keeps-retry` on 2026-12-24.
    Five are fixed on 2026-12-26, each shown first by a unit test that failed: a rollback
    past a turn whose retry was already made was refused; a keep-alive's rollback could
    overlap the user's; a retry owed but not stated was lost with its shim (the contract's
    new `owed` arm, `docs/protobuf-design/2026-12-26-owed-retry-statement.md`); a retry
    could go out into a network fault that opened again; and a reaped session's cleanup
    could delete a cold gate an answer had taken.
    The sixth, a prompt queued before the failure runs and the retry is still made after
    it, may be meant: it waits for the owner (`OWNER-TODO.md`). Three more were
    `stale-retry-status`'s.
14. Known and accepted in `registry-follow-revision`: across the one deploy that brings it,
    a followed link's view asked of an older daemon is lost and recorded; and a link
    followed just as its workspace moves can draw the row as viewed over a draft.

## Goals

| What | From | Goal |
| --- | --- | --- |
| Prompt echo, p95, from the send command, leads included | 0.22 s | 0.03 s |
| Held prompt drawn in the tray, p95 | not measured; 9 to 34 ms in 4 of 5, 215 ms in one | 0.03 s |
| Classifier verdict, p50 | 1.7 s in 25 records | 0.8 s |
| Row drawn to the shim holding the turn, p90 | 56 ms | 20 ms |
| `SubmitPrompt`, p95 | 0.41 s (7 days) | 0.05 s |
| First output, shim to drawn, p95 | not measured | 0.05 s |

## Retries, the edges left

- **A daemon that dies while a refused prompt is held.** The prompt's turn row is
  open until the prompt runs, so the next daemon's boot closes the row as cut and
  owes the workspace a "continue" as well as the held prompt
  (`wsm` `CloseOrphans`). A turn whose prompt stands held was not cut.
