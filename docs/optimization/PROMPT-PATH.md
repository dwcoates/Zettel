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

## The list, ranked

1. A lead's prompt starts no process and writes nothing when already paused.
2. The classifier answers from a process started while the person types, and its
   answer is used when it arrives, not when the process exits.
3. Open faults are found without reading closed ones (`perf-daemon-state`).
4. Timing for every stage of a prompt, held prompts included, and for the first
   output's way from the shim to the page.
5. The shim's start of a turn: time its steps, and look a prompt up without parsing
   the whole conversation (`shim-turn-start`).
6. An edit that changes no entry costs the page and the daemon next to nothing.
7. A one-shot's mark is taken back after the prompt is drawn (27 ms, one sample).
   Happens once per workspace: only if the stage timing shows it matters.
8. A prompt to a parked session: agree the boundary with `perf-workspace-open`.

## Goals

| What | From | Goal |
| --- | --- | --- |
| Prompt echo, p95, from the send command, leads included | 0.22 s | 0.03 s |
| Held prompt drawn in the tray, p95 | not measured; 9 to 34 ms in 4 of 5, 215 ms in one | 0.03 s |
| Classifier verdict, p50 | 1.7 s in 25 records | 0.8 s |
| Row drawn to the shim holding the turn, p90 | 56 ms | 20 ms |
| `SubmitPrompt`, p95 | 0.41 s (7 days) | 0.05 s |
| First output, shim to drawn, p95 | not measured | 0.05 s |
