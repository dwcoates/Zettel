# Zettel Optimization: questions for the owner

Only what truly cannot be settled without the owner. Any lead or implementer
commits here, with the change the question relates to. Look for an existing entry
first. Once the owner has answered, the team that raised it acts on the answer
and removes the entry in the same change.

UX changes and behavior the owner would notice belong here and are not built
unasked. Internal contracts do not: settle those and report them.

Each entry:

    ## The question, in plain words
    - Raised by: area and workspace, date
    - Options: each option, and the one recommended with its reason
    - Waits on the answer: what is held
    - Goes ahead without it: what is not

## May agents' own Go commands in this repository build as the test runs do?
- Raised by: area 6 Builds, `test-builds`, 2026-12-23
- What it is about: a Go command an agent runs by hand stores its results under
  its worktree's own path, so every worktree keeps its own copy. That was about
  a quarter of the 110 GB Go build cache on 2026-12-23. Test runs and deploys
  pass `-trimpath` and `-gcflags=all=-dwarf=false` and share one copy.
- Options:
  - Set `GOFLAGS=-trimpath -gcflags=all=-dwarf=false` under `env` in the
    repository's `.claude/settings.json`. Recommended: hand-run commands then reuse what the
    gates compiled. Panics in hand-run programs show module paths instead of full
    file paths, and a debugger on such a build has no symbols.
  - Leave it. The cache stays within its bound, but useful entries are pushed
    out of it sooner.
- Waits on the answer: that one setting, because it is Claude Code's own config.
- Goes ahead without it: everything else in the area.

## May the page skip an unreadable row that a newer push replaced before it was drawn?
- Raised by: area 9, `perf-webapp-feed` (change `feed-draw-newest-only`), 2026-12-23
- What changes: the page will draw a row only in its newest state. A row that its card
  cannot read is found out as it is drawn, so one replaced while it waited is no longer
  reported. Every row that is drawn still reports it, and a push with a field the page does
  not know is still refused as it arrives.
- Options: accept it (recommended: nobody would have seen that state, and a daemon that keeps
  sending unreadable rows is still reported by the newest one), or keep drawing every push of
  a row, which gives up the change: 300 waiting pushes of one response took 306 ms to draw
  and take 15 ms with it.
- Waits on the answer: landing `feed-draw-newest-only`, which is finished and tested
- Goes ahead without it: the team's other changes
## May a new workspace open under a temporary name while its real one is chosen?
- Raised by: production performance, `perf-workspace-open`, 2026-12-24
- Today a create with no name waits 1 to 2.5 s for a model to name it before anything else starts, because the name becomes the branch and the directory.
- Options: (a) keep waiting, and only make the wait shorter; (b) open at once under a temporary name and rename the workspace, its branch and its directory a second or two later. Recommended: (a). You would see the name change in (b), and a rename moves the directory of a session that is already running.
- Waits on the answer: only (b).
- Goes ahead without it: `name-from-ready-process` shortens the wait, and `create-starts-sooner` shortens what follows it.

## What does the feed show when a short conversation is kept word for word instead of being summarized?
- Raised by: production performance, `perf-workspace-open`, 2026-12-24
- Today a session that resumes by compacting waits for a model to write a summary, and the feed shows that summary in a bubble under the "context compacted" divider. When the whole conversation is no longer than a summary (up to 15,000 characters), its own text can be given to the model instead, with no wait. That was 8 of 64 recorded compactions, and each of the 8 waited 13 to 19 s.
- Options: (a) the bubble holds one fixed sentence, for example "This conversation was short, so it was kept word for word instead of being summarized."; (b) the bubble holds the raw text, with its tool calls and their results; (c) the divider alone, with no bubble; (d) leave it as it is and keep the wait. Recommended: (a). The same conversation already stands in the feed above the divider, so (b) repeats it in a form that is hard to read, and (c) does not say why there is no summary.
- Waits on the answer: skipping the model call for short conversations.
- Goes ahead without it: `short-chats-skip-summary` stops a compacting start from holding up other workspaces' starts.
## How old a daemon database must a new version still open?

Today a new Zettel opens a database written by any version since October, by
running up to 263 upgrade steps in turn. Your own database takes each step once
and never needs it again. The steps matter only to an install that has not been
updated for a while.

- Raised by: Pruning, `test-pruning`, 2026-12-23
- Options:
  1. Recommended: open databases up to 30 days old. An older one is refused with a
     message naming the release to install first, which still holds every step. The
     old steps and their tests go, some 170 tests and 3,800 lines at most, in the
     most expensive unit test package there is.
  2. Keep every step for good. Each new step then makes every older step's test
     slower.
- Waits on the answer: removing old steps and their tests.
- Goes ahead without it: making the package's other tests cheaper.
## After a deploy that replaces the daemon, should the hot reload card's elisp row finish?

- Raised by: handovers, `emacs-stream-at-handover`, 2026-12-24
- Today the row reads "waits for the new daemon" until the next deploy, because
  nothing tells the card when the new daemon has checked Emacs.
- Options: (recommended) the row finishes when Emacs connects to the new daemon,
  reading "every Emacs runs the fresh elisp" or "pushed to 1 Emacs, which loads
  it itself", because that is when it is decided; or leave the row as it is.
- Waits on the answer: that one row of the merge queue lead's card.
- Goes ahead without it: everything else. Emacs itself is reloaded either way.
## May a repository lead nobody has used for a week stop running until you next open it?

- Raised by: area 9, `perf-shim`, 2026-12-23
- What it is about: a workspace with remote control on keeps its session running
  for good, so the phone always finds it, and every repository lead has remote
  control on by default. Over the last week that held about 9 of the 13
  sessions running at a time. Seven are leads that only have it by default. Each
  costs about 140 MB once the lighter shim is deployed, so about 1 GB together.
- Options:
  1. Recommended: a lead that has remote control only by default stops running
     after seven days with no prompt, and starts again, remote control included,
     the next time you open or prompt it from this machine. Until then the phone
     does not list it. A workspace whose remote control you turned on yourself
     keeps running for good, as now.
  2. Leave it: every lead stays reachable from the phone at any time, for about
     1 GB.
- Waits on the answer: the change to the default. Nothing is built.
- Goes ahead without it: everything that makes each running session lighter.
## May the merge gate also select every suite that declares it reads a changed file?

- Raised by: test reuse, `test-reuse`, 2026-12-24.
- What is wrong: the gate picks suites from a table of paths kept by hand
  (`daemon/internal/merge/suiteselect.go`), and each suite separately declares
  every file it reads. The two disagree: a merge that changes such a file lands
  without the suite, and the next merge that does select the suite fails on
  someone else's change. Found by comparing the two over every file in git:
  - `lisp/`: `protohelpers`, whose codec guard reads the elisp decoders;
  - `daemon/` and `e2e/`: `testrun`, whose scans read their sources;
  - `daemon/`, `lisp/`, `webapp/src/`, the shim's, the store's and the
    sidecar's sources: `logging-density`;
  - the `bin/` scripts a system's tests run (`bin/lib-home.sh`,
    `bin/ensure-deps.sh`, `bin/fake-git.sh` and nine more): `daemon`, `shim`,
    the webapp's suites and `e2e`;
  - `logging-contract.md`: `ert-rules` and `sidecar`;
  - `.githooks/reference-transaction`: `daemon` and `e2e`;
  - `e2e/realtest/`: `realtest-harness`; `daemon/internal/checkout/checkout.go`:
    `build-frontend-harness`; four files of `lisp/`: `zettel-emacs-harness`,
    `runtime-harness`, `orchestrator-harness` and `safe-test-run-harness`.
- Options:
  - Select them too, from each suite's own declaration (recommended). A selected
    suite whose inputs did not change is reused, so only the tests the change
    could break run: about 4 CPU-s more a landing, most of it on `daemon/`
    changes. No later declaration could be forgotten in the table.
  - Leave the table as it is, and find such a failure one merge late.
- Waits on the answer: these selections. The ruling in `AGENTS.md`, "The merge
  queue's test gate and remediation contract", says what a path selects changes
  only after a conversation with the owner.
- Goes ahead without it: a change to a script of `bin/`, `.githooks/` or
  `.claude/` now selects every harness whose scripts come from there, which is
  what the ruling already says and the table did not do for thirteen of them.

## Ruled: how much of the host the tests use with the governor off

- Raised by: Admission, `test-admission`, 2026-12-23. Ruled 2026-12-25.
- The ruling: units are scheduled by the cores they use, within a fixed budget
  that depends on the setup. Plugged in with the lid closed under persistent
  Wi-Fi is the highest, on battery with the lid closed is lower, and an open lid
  is lower still.
- The numbers, chosen by `Zettel Optimization` and the owner's to change: 12, 8
  and 6 of 16 cores (the table in `testrun/internal/cores/budget.go`).

## May the old copies of Zettel's data be deleted?

- Raised by: production performance, `perf-logs-and-disk`, 2026-12-24
- What they are:
  - The `zettel` folder of `~/.cache`, 11.0 GB: the home Zettel used before the move of
    2026-12-23. One thing still runs from it: the program Chrome starts for the
    Claude extension, out of its `node-store` (0.9 GB). Chrome's settings already
    name the new home, so restarting Chrome ends that.
  - `archive/doom-repository`, 8.2 GB, under Zettel's home: the old repository's
    metrics, test records and settings, kept as the program's baseline.
  - `archive/doom-tests-2026-12-23`, 1.6 GB, beside it: the test records copied a
    little earlier. The folder above holds nearly all of them; 3,107 small reuse
    records (1 MB) are only here, and 2,906 differ.
- What deleting frees: less than the sizes say, because the copies share blocks
  with each other and with the live files. All three together free at least 4.4 GB
  and at most 20.8.
- Options:
  - Recommended: delete nothing yet. When the program ends, delete both archive
    folders. Delete the `zettel` folder of `~/.cache` after a restart of Chrome, once a check of
    open files finds nothing in it.
  - Delete `archive/doom-tests-2026-12-23` now, and lose those reuse records.
  - Keep all three until the program ends.
- Waits on the answer: only the deletion. No agent deletes any of it unasked.
- Goes ahead without it: all other work on logs and disk space.
## May we patch our Emacs so its CPU sampler is safe to run in the live editor?
- Raised by: area 9, `attribute-editor-stalls`, 2026-12-23
- Why: a stall is now named by the command, timer or other work that held the
  editor, but not by the Lisp function inside it. A CPU sampler running all the
  time would say. Emacs has one, and on 2026-10-25 it crashed the live editor: its
  signal reached a thread of the web view that held a lock.
- Options:
  - Recommended: a small patch to our Emacs fork that sends the signal to the main
    thread only. It removes the cause of the crash. It means a push to the fork,
    a rebuilt Emacs and one relaunch.
  - Leave it. Stalls keep their present names, and a slow function is found by
    reading the code of the work named.
- Waits on the answer: the Lisp function inside each stall
- Goes ahead without it: everything else in `EDITOR.md`
## May the session ending "deleted" be removed?

- Raised by: tier moves, `test-tier-moves`, 2026-12-23
- What it is: a stored session can be marked as ended by deletion, and four parts
  of the daemon refuse to bring such a session back. Nothing in the daemon writes
  that mark. No code that writes it was found by search.
- Options:
  - Remove the mark and its four refusals (recommended). They guard against a
    state the program cannot reach, and tests are kept only to exercise them.
    A database holding an old row with the mark must first be ruled out, or the
    row turned into the "killed" ending by a migration.
  - Keep it as it is.
- Waits on the answer: the removal, because it takes away error handling.
- Goes ahead without it: every tier move. The refusals keep their unit tests.

## Should stopping a turn also stop its background shells?

- Raised by: tier moves, `prompt-tests-to-units`, 2026-12-23
- What it is: today, stopping a turn also stops the shells it left running in the
  background, without asking. A comment in the code (`daemon/internal/workspace/interrupt.go`)
  says the opposite: they keep running unless the person confirms the stop.
  Background agents are already protected this way: with one running, the stop
  first asks.
- Options:
  - Follow the comment: a plain stop leaves background shells running, and a
    confirmed stop ends them (recommended). It treats shells as agents are
    treated, and no work is lost by surprise.
  - Keep today's behavior and correct the comment.
- Waits on the answer: the change, which is written and kept on the branch
  `stop-leaves-shells-running`.
- Goes ahead without it: every tier move. The tests assert today's behavior.

## May four unused webapp test files be deleted?

- Raised by: tier moves, `e2e-tests-to-units`, 2026-12-23
- What it is: the e2e suite no longer runs `cards.layer.test.ts`,
  `client-log.layer.test.ts`, `warmup.layer.test.ts` and `layer-server.mjs` in
  `webapp/test/webapp-layer/`. The checks that stay are in
  `restart-handover.layer.test.ts`, and unit tests cover the rest: every fault
  injected for them was caught. A permission check stopped the deletion.
- Options:
  - Delete them, with the lines of configuration that only they need
    (recommended). Git keeps them.
  - Keep them, unused.
- Waits on the answer: the deletion alone.
- Goes ahead without it: the landing, which is correct with the files in place.
- Raised by: Admission, `test-admission`, 2026-12-23. Ruled 2026-12-25.
- The ruling: units are scheduled by the cores they use, within a fixed budget
  that depends on the setup. Plugged in with the lid closed under persistent
  Wi-Fi is the highest, on battery with the lid closed is lower, and an open lid
  is lower still.
- The numbers, chosen by `Zettel Optimization` and the owner's to change: 12, 8
  and 6 of 16 cores (the table in `testrun/internal/cores/budget.go`).

## May the next merge be tested while the last deploy is still being checked?

- Raised by: Admission, `test-admission`, 2026-12-23
- Why: the queue does nothing while a deploy is checked. Six of 38 checks sent
  work to the merge queue lead and held the queue about 17 minutes each. Spread
  over the landings, that is about 278 seconds each, as much as the gates. You
  ruled that the queue is held from a deploy's start until it is approved.
- Options:
  - Leave it.
  - Test the next merge during the check, and land it only once the deploy is
    approved. Recommended: it saves 35 to 60 seconds a landing and lands nothing
    early. Your ruling of 2026-11-14 stays: no test starts once a fix is
    dispatched. A test already running then goes on, so it can overlap the test
    of the fix, and part of it is repeated after the fix lands.
- You would see: a merge being tested while the last one still reads deploying.
- Waits on the answer: building it.
- Goes ahead without it: everything else on the Admission list.

## May a waiting merge run the quick rule checks before its turn?

- Raised by: Admission, `test-admission`, 2026-12-23
- Why: about one merge in ten fails only these checks, and finds out at the head
  of the queue. You ruled that a waiting merge never runs tests.
- Options:
  - Leave it. Recommended: a failed rule check holds the head only about 51
    seconds, so this saves 10 to 16 seconds a landing.
  - Run them once for each waiting branch, after the gate's own work.
- Waits on the answer: building it.
- Goes ahead without it: everything else on the Admission list.

## When a finished workspace is purged, may its conversations be deleted from the record store too?

- Raised by: area 9, `perf-store`, 2026-12-24
- Why it is asked: the purge, three days after a finish, already deletes the
  transcripts and the workspace's record, but its conversations stay in the store
  forever. 956 of them, about 490 MB of 4.3 GB, belong to no workspace and no fork
  and have no transcript. Deleting them cannot be undone. The daemon would also
  have to ask the store for the deletion, and the ruling of 2026-10-27 says that
  the daemon only reads the store.
- Options:
  - Delete them with the purge, and the 956 once (recommended). Nothing in Zettel
    can show them any more. The daemon gets one narrow call that deletes a
    conversation and can change nothing else. What a fork still reads is kept.
  - Delete them with the purge from now on, and keep the 956.
  - Keep everything. The store then grows with every workspace ever made.
- Waits on the answer: the deletion, design in `STORE.md`.
- Goes ahead without it: everything else that makes the store smaller.

## May an idle one-shot workspace's session stop after fifteen minutes, as every other workspace's does?

- Raised by: area 9, `perf-shim`, 2026-12-24
- What it is about: your November rules stop an idle session fifteen minutes
  after its last use, but never a one-shot's, which runs until the one-shot
  finishes. That was cheap when a one-shot worked and finished. Many now wait for
  hours between turns, for a test run, a review or a parent. On 2026-12-24 at
  03:31, with tests paused and the merge queue long, about 41 of 93 running
  sessions were held this way, up from 16 of 99 an hour earlier; the longest had
  been idle for six hours. Sessions so held were up to 14% of all
  the time sessions ran in the last day, and up to 21% in the last six hours (the
  metric then also counted the few that were up for a keep-alive). Each costs
  about 170 MB.
- Options:
  1. Recommended: a one-shot follows the same fifteen minutes. A message to it
     starts its session again, as for any other workspace, so that message takes
     a few seconds longer. Its conversation and its place in the sidebar stay as
     they are, and its prompt cache is kept warm as now.
  2. Leave it: a one-shot always answers at once, for about 2.5 to 6 GB when
     many are open, and about 7 GB at 03:31.
- Waits on the answer: the one rule in `shimHoldOf`
  (`daemon/internal/resolve/sidebar/page.go`). Nothing is built.
- Goes ahead without it: the metric now counts these sessions as
  `held_by_allocation`, where it used to call them keep-alives.
## May shim tests go on the new measurement, though the shim's coverage baseline is unfinished?

You ruled on 2026-10-15 that no removal may count on a coverage baseline that does
not hold every tier, and the shim's still does not. The old tool refused such a
removal by itself. The new one has no coverage step: it keeps every injected fault
caught and every place a fault can sit reached, which is stricter in what it
proves but says nothing of a statement that holds no fault.

- Raised by: Script suites, `shim-suite`, 2026-12-24
- Options:
  1. Recommended: yes, with a coverage run of the shim before and after each
     removal, and no statement lost. The old report command and its budget code
     then go, since nothing writes what they read.
  2. No removal from the shim until its baseline holds every tier.
- Waits on the answer: removing shim tests as redundant, and deleting the old report
  code.
- Goes ahead without it: moving tests to a cheaper tier. Nothing presses: a
  measurement costs more CPU than its removals save the gates in a month
  (`SCRIPT-SUITES.md`, "Measuring vitest's redundant cases").

## Should an interrupt also stop a retry that is still waiting?

- Raised by: prompt path, `refused-prompt-keeps-retry`, 2026-12-24
- Today: after a turn fails on a vendor or network fault, Zettel tries again every
  30 seconds for up to two hours. An interrupt between two tries finds no turn to stop,
  and the next try is made all the same. An interrupt during a try ends the retries.
- Options: (recommended) an interrupt between two tries ends the retries as well,
  because the person has asked for the work to stop, and it then no longer matters in
  which second they ask; or leave it, so that only an interrupt during a try, or a new
  prompt, ends them.
- Waits on the answer: this behavior only.
- Goes ahead without it: a prompt the vendor refuses no longer ends the retries, and a
  rollback that removes the failed turn does.
## May the realtests that can no longer pass be retired?

- Raised by: tier moves, `test-tier-moves`, 2026-12-24
- What it is: the nine realtests (`e2e/realtest`, started by hand with
  `bin/realtest.sh`) drive the real Emacs. Read against today's code, none can
  pass: they wait for log records and call functions that are gone, and several
  keys have moved. They were not run to confirm it. Do not run 5, 6 or 8 before
  this is settled: the keys they press now create work in Zettel's own
  repository, or start a one-shot, instead of touching a throwaway repository.
- Options:
  - Retire 2, 3, 5, 6, 7 and 8, whose acts unit tests cover, and rewrite 1, 4
    and 9, which alone prove real keys, focus and drawing (recommended).
  - Retire all nine, with the 275 helper tests, the script and its shell tests.
    This saves about 4 CPU-seconds a gate, and nothing then proves real keys.
  - Repair all nine.
- Waits on the answer: any change to `e2e/realtest` and `bin/realtest.sh`. The
  275 helper tests run in no gate today, and stay as they are until then.
- Goes ahead without it: every tier move.

## Should a change to the deploy settings' own code run the build script's checks?

- Raised by: tier moves, `deploy-config-in-binary`, 2026-12-24
- What it is: the merge gate picks its suites by the files a merge changes. A
  merge that changes only `daemon/internal/builtconfig/` or
  `daemon/internal/checkout/` does not run `build-frontend-harness`, which checks
  that the build script really puts the deploy settings into the daemon. Which
  region selects which suite is the owner's to change
  (`daemon/internal/merge/suiteselect.go`).
- Options:
  - Run that harness for those two directories (recommended). They rarely
    change, and the harness then sees every change to what it checks.
  - Leave the selection as it is.
- Waits on the answer: that one rule.
- Goes ahead without it: the landing, whose own gate runs the harness.

## Should a prompt queued before a turn failed also stand in for its retry?

- Raised by: prompt path, `refused-prompt-keeps-retry`, 2026-12-26
- Today: a prompt sent after a turn failed takes the place of the retry. One already
  waiting in the queue when the turn failed also runs, and the retry of the failed turn
  is still made after it.
- Options: (recommended) leave it, because the person wrote that prompt expecting the
  turn before it to finish, so the failed turn's work is still wanted; or let any prompt
  that runs after the failure take the retry's place, which is one rule for both cases
  but leaves the failed turn's work undone unless the prompt asks for it.
- Waits on the answer: this behavior only.
- Goes ahead without it: everything else about retries.
