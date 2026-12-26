# The prompt path: what sending a prompt costs, and the ranked list

Team `perf-prompt-path`, area 9. Closed on 2026-12-26: "Goals" says where each one
stands and "The list" says how each item ended. Nothing here waits for work. Two
questions wait for the owner, both in `OWNER-TODO.md`.

## What was found, before any change

Read on 2026-12-23 from the metrics store (14 days unless stated), the logs that
remained, and the state database, without a profile session.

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
  worst over 159 turns.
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
  the turn; the "done" state is drawn before it. The likely cause was the open
  faults scan (item 3). Read again another way, from the shim closing the turn to the
  queue finding nothing to deliver, the median went from 107 ms (548 turns on
  2026-12-23) to 56 ms (513 turns from 2026-12-25 21:50 on). The slowest tenth cannot
  be compared this way: it is sessions that were being replaced.
- **The sidecar**, as above.

## Answers from the wrong daemon during a handover

While two daemons run, the newer one takes every call, and the older one keeps
serving a busy workspace, sometimes for hours. Nine reads on the newer daemon answered
for such a workspace from its own memory, which holds nothing about it, so they said
"idle". They were found by reading the code on 2026-12-24. All are settled.

1. **Changes files under a running turn** (landed in `served-workspace-files`): the main sync
   fast-forwards a main checkout, and a merge that closes another workspace when it
   lands (`-close-after`) removes that workspace's worktree. The rule: outside a landing,
   a daemon never changes the files of a workspace it does not serve. It puts the act
   off until it does. A landing moves its target's checkout whoever serves it, as it
   does with one daemon. The list first named a merge that lands another workspace's
   branch. That cannot happen: no request can carry that source since 2026-10-13.
2. **Wrong answers** (landed in the same change): a gather accepts a target that
   stands at a question or says it is working when it needs input, a followed
   workspace is reported idle during a turn, hiding a family leaves a child's turn
   running, and a hidden workspace's keep-alives stop. "Running" and "free" have a third
   answer, "served elsewhere", which every caller handles. One more landed in
   `registry-follow-revision`: a followed link is recorded on the daemon that takes the
   click, not on the one serving the workspace. That change makes the store refuse what
   the wrong daemon writes.
3. **The two left open, settled on 2026-12-26:**
   - **A finish that waits for a child did miss that the child finished on the other
     daemon**, and waited until something else happened to its workspace. Shown by a unit
     test that failed, and fixed: a daemon that takes in what the other one wrote to the
     registry looks again at every finish that waits.
   - **The sidebar's memory popup cannot say that nothing runs in such a workspace.**
     The daemon refuses the call for a workspace it does not serve, and the page then
     asks the one that does. `TestGetWorkspaceMemoryNeverAnswersForAnotherDaemonsWorkspace`
     holds it to that.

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

**Live**, from the shim's own records of 802 turns, 2026-12-25 21:49 to 2026-12-26
10:05, in ms:

| | turns | p50 | p90 | p95 | worst |
|---|---|---|---|---|---|
| a turn's start in the shim | 802 | 10 | 61 | 87 | 1,103 |
| a shim's first turn | 402 | 16 | 81 | 113 | |
| its later ones | 400 | 6 | 14 | 21 | |
| looking the prompt up | 802 | 1 | 8 | | 101 |
| the write to the store, page read included | 802 | 5 | 14 | 22 | 1,049 |
| handing the prompt to the vendor | 802 | 1 | 9 | 48 | 1,094 |

- **A keep-alive's rollback is not the worst case of the vendor submit.** Of the 40
  submits that took 50 ms or more, none had a rollback or a replaced query. Those looked
  at one by one are prompts an agent sent, just after the session started. The shim waits
  until the vendor has queued such a prompt, and the vendor queued it 3 to 10 ms after it
  answered the account's usage, which the shim asks for as a session starts. It costs up
  to half a second before an agent's first prompt. It is left alone: nobody watches that
  prompt being sent, and asking later would draw the usage later. Whether it also delays
  a user's first prompt inside the vendor is not known, since no record would show it.
- **The shim's write to the store has a time limit since 2026-12-26: 12 seconds**, 2.6
  times the slowest healthy write on record (4,566 ms for 64 rows, 2026-12-24 03:27). In
  the metrics store, 3 of 179,769 writes took over 2.5 s and none over 5 s. In the hour
  from 01:20 on 2026-12-24 the disk stalled and seven writes took 19 to 59 s. The limit
  is for that: the shim says that the store does not answer, and sends the batch again.
  - The store dropped a write when its caller left, so under a limit a write slower than
    12 s would have started over each time and never landed. A write that has the
    store's writer now runs to its end, and the resend is answered by its number.

## The list, and how each item ended

1. A lead's prompt starts no process and writes nothing when already paused. **Landed**
   (`fork-across-handover`, 2026-12-25).
2. The classifier answers from a process started while the person types, and its answer is
   used when it arrives. **Landed** (`land-spend-output-tokens`, 2026-12-25).
3. Open faults are found without reading closed ones. **Landed** (`perf-daemon-state`).
4. Timing for every stage of a prompt, held prompts included, and for the first output's
   way from the shim to the page. **Landed** (`land-spend-output-tokens`;
   `first-output-joined-prompts`, 2026-12-23).
5. The shim's start of a turn: its steps timed, a prompt looked up without parsing the
   whole conversation (`shim-turn-start`, 2026-12-25), and a time limit on its write to
   the store (2026-12-26). **Landed.**
6. An edit that changes no entry costs the page and the daemon next to nothing.
   **Landed** on 2026-12-24, with typing reported at most once a second.
7. A one-shot's mark is taken back after the prompt is drawn. The stage timing showed that
   it matters: the prompt waited 52 and 98 ms while the whole sidebar was read and drawn, in
   2 of 36 prompts. **Fixed on 2026-12-26**: the mark is cleared before the prompt goes, and
   the sidebar is drawn after it.
8. A prompt to a parked session. **Not this list's:** its time is the time a session
   takes to start, which is `perf-workspace-open`'s.
9. A send that takes longer than the 10 s Emacs waits is tried again and means the same.
   **Landed** (`held-prompt-references`, 2026-12-26).
10. A prompt the vendor refuses does not cost the failed turn its promised retry.
    **Landed** (`refused-prompt-keeps-retry`, 2026-12-26).
11. A landing that leaves a workspace open leaves it its session and worktree.
    **Landed** (`served-workspace-files`, 2026-12-25).
12. The edges of a handover. **Landed** (`handover-edges`, 2026-12-26).
13. The edges of a retry. **Landed** (`refused-prompt-keeps-retry` and
    `stale-retry-status`, 2026-12-26). The last one was fixed the same day: a daemon that
    died while it held a prompt no session had taken left the prompt's turn open, so the
    next daemon closed it as cut and owed the workspace a "continue" as well as the
    prompt. The record is now taken back as the prompt is held.
14. Known and accepted in `registry-follow-revision`: across the one deploy that brought
    it, a followed link's view asked of an older daemon is lost and recorded; and a link
    followed just as its workspace moves can draw the row as viewed over a draft.

## Goals

Read on 2026-12-26 at 10:10. "After" starts at 2026-12-25 15:45, once the changes to the
lead's prompt and the classifier were deployed, or at 21:50 for turn starts. The fixes to
items 5, 7 and 13 of 2026-12-26 were not deployed yet. All of it is live use, none of it a
bench run.

| What | Before | After | Goal | Standing |
| --- | --- | --- | --- | --- |
| Prompt echo, p95, from the send command, leads included | 0.22 s (414 echoes, 14 days to 12-23) | 0.135 s, p50 0.032 s (26 echoes) | 0.03 s | not met |
| Held prompt drawn in the tray, p95 | 9 to 34 ms in 4 of 5, 215 ms in one | 0.091 s, p50 0.042 s (7) | 0.03 s | not met, few samples |
| Classifier verdict, p50 | 1.7 s (25) | the user's prompts: 0.96, 1.09 and 1.34 s. All 12: 2.5 s | 0.8 s | too early |
| Row drawn to the shim holding the turn, p90 | 241 ms, p50 40 ms (2,572 turns from 12-23 10:47) | 80 ms, p50 21 ms (721). The user's own: 89 ms (34) to 36 ms (16) | 20 ms | not met |
| `SubmitPrompt`, p95 | 1.78 s, p90 0.80 s, p50 0.071 s (3,414 calls from 12-23 10:00) | 0.96 s, p90 0.19 s, p50 0.028 s (265) | 0.05 s | not met |
| First output, shim to drawn, p95 | not measured | 0.088 s, p50 0.038 s (89) | 0.05 s | not met |

The first readings, 56 ms at p90 for a turn's start (192 turns) and 0.41 s for
`SubmitPrompt` (7 days), were taken over quieter windows than the "before" above, which
is measured the same way as the "after".

What holds the rest:

- **The echo.** Emacs takes 2 to 24 ms from the command to the send, and the daemon
  about 10 to 30 ms from there to the row, so 30 ms at p95 leaves no room. Of the four
  prompts that took 65 ms or more to their row, two waited for item 7's sidebar draw,
  fixed since. One waited 62 ms for the first read of its workspace's row after a long
  idle. The fourth left no record of its wait. What is left is not worth more work: a
  typical echo is two frames.
- **A held prompt** takes the same way, so it gains from the same fix. 7 samples do not
  carry a p95.
- **The classifier.** All nine cold verdicts were for the daemon's own notices about merge
  conflicts, which nobody types, so no process can be started ahead of them. All three of
  the user's prompts found one ready. The rest is the time the model takes to answer.
- **A turn's start and `SubmitPrompt`.** The slowest tenth is mostly the wait for the
  vendor to queue a prompt an agent sent, described above. Such prompts are most of the calls:
  only 36 of the 265 were the user's.
- **The first output** goes through the store before the page draws it. No record times
  the parts of that way, so what holds it is not known. At 38 ms for a typical one, below
  what anyone sees, no work on it is worth proposing.
