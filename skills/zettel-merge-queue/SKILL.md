---
name: zettel-merge-queue
description: 'Land work through the Zettel merge queue, the ONLY way into master in this repository, and control the queue. Work lands by the workspace that did it finishing: `workspace finished here` deploys its own branch as its repository''s `.zettel/lifecycle.yaml` says (for Zettel: landed where its landing target says, then the runtime rolled out), in place once the current turn ends, holding the feed, and finishes this workspace as landed once the deploy succeeds, removing its worktree and keeping its branch (a failure leaves it open and is reported back). A LANDING CHILD (`workspace create -relationship child -one-shot -source-branch BRANCH`) only RESCUES an existing branch that no workspace can land by finishing (its workspace is purged, or it is a leftover hand-cut branch or a lead''s old branch), or lands one the user asks for. A piece of work that must land while this workspace goes on is given to a one-shot before any of its code is written. Any merge may go to the FRONT of the queue (a hotfix), and a merge that must run before the one ALREADY RUNNING commandeers its spot. A deploy onto a versioned repository''s main branch (Zettel''s master) gives its changelog line (`-changelog-line`), and `-major` only when the user asked for a major version. Also reads the queue''s status, prints its plain-text summary for reading on a phone, takes a merge off it, puts a merge that left the queue without landing back in line as itself (requeue), discards one, moves a waiting merge up, down, or to any place in one call (front, back, behind a merge, or an index), pauses, hard-stops or resumes a queue, and subscribes this workspace to a queue''s depletion, pause and resume (following one workspace''s merge is `workspace subscribe`, `/zettel-workspaces`). Use whenever work is finished and must reach master or a parent workspace, whenever a piece of this workspace''s work should land while the rest goes on, whenever a leftover branch no workspace can finish must be rescued, whenever you would otherwise run git merge, commit, cherry-pick or push onto master, whenever a queued merge must be removed or moved, a merge that failed or was evicted must go back in line or be discarded, or the queue paused, hard-stopped, resumed or followed. Holding a repository''s deploys is /zettel-runtime''s.'
argument-hint: "here [front] [-changelog-line TEXT [-major]] | rescue <branch> ... | status | summary [-repository here|DIR|-all] [-window AGE] | dequeue | requeue | discard | move-up | move-down | move | pause [-hard] [-to-land] | resume | subscribe | unsubscribe"
allowed-tools: Bash(~/.claude/skills/zettel-merge-queue/zettel:*)
---

## What This Skill Does

Every operation is one `zettel` command over the serving daemon's RPCs,
run through `~/.claude/skills/zettel-merge-queue/zettel`. The DAEMON
owns each command's flags and refusals: run `zettel workspace` or
`zettel merge-queue` with no verb for their usage. This skill says WHEN
and WHY. Nothing merges by hand. What a deploy does once it reaches the front
is its repository's lifecycle config, which `/zettel-workspaces` documents.

## 0. Finish `here`: the way to land

The workspace that did the work lands it by finishing `here`. Why, and what is
split off or dispatched instead, is the metaprompt's "One task is done and
landed by the one workspace that does it".

- Work that must land while this workspace keeps working is never this
  workspace's branch: dispatch it as WORK to a one-shot
  (`/zettel-workspaces`, `create-relationship-landing`), which implements and
  lands it. Create it BEFORE any of that work's code is written. That covers:
  - a tangential fix;
  - an attempt to be tried on master;
  - a round of an instrumentation loop (step 3e);
  - any work started from the repository's MAIN worktree, which NEVER finishes
    `here`.
- Work already done in another workspace is landed by THAT workspace: prompt
  it to finish, reopening it first when it is finished.
- A LANDING CHILD only RESCUES an existing branch that no workspace can land
  by finishing: its workspace is purged, or it is a leftover hand-cut branch
  or a lead's old branch. The one other case is a branch the user asks to be
  landed so. NEVER cut a branch to give to one.
  - A subagent's branch (`-context subagent -subagent AGENT_ID`) is refused
    loudly for now: land it by another route the user names.

Before finishing `here`:

- Every ruling the user gave in this workspace is implemented, and nothing the
  user asked for is unfinished. CRITICAL: if anything is, finish it or STOP and
  surface it. NEVER finish the workspace instead.
- Every change is committed with its tests passing; work left uncommitted when
  the turn ends fails the merge.
- Once the finish stage has run, and before the merge goes in line, this
  workspace's conversation is compacted for remediation and its session
  switched to the latest Sonnet. No flag controls it.
  - Keep-alives while the merge waits, and every test-failure or conflict
    turn the queue hands back, run on that compacted Sonnet context.
  - A merge that ends without landing hands the workspace back on the model
    it ran before, with no second compaction.
  - A deploy remediation's finish, which lands directly, is never compacted.

Before a landing child:

- `workspace find` lists no workspace, open or finished, that made the branch.
  One that did lands it itself, as above, unless the user asked for this child.
- The branch holds exactly the work to land, committed, with its tests passed.
- Fork the context of the workspace that knows the change (`-context fork
  -fork WS`), since the child resolves its own merge's conflicts. When none
  does, give `-context fresh` and put what the change is for in the prompt.
- The child works on a NEW branch cut at the branch's tip when it is created;
  the branch itself is left untouched.
- Give `-cleanup-source-worktree` unless the branch's worktree must be kept
  (it removes only the worktree that had the branch checked out, never the
  main worktree or a registered workspace's), and `-close-after WS` when the
  user asked for the branch of an open workspace that is done once it lands.
- `-compact-requester-after` ONLY when the user asked for this workspace to be
  compacted once the landing is told; `-profile-gate` ONLY when the user asked
  for the merge's test gate to be profiled.

Every landing (a child's placement and changelog line go on its own
`workspace finished here`):

- `-placement front` only for a merge that must land before the work already
  waiting (a hotfix); `-placement behind=MERGE` to land directly after a named
  merge in line (the name `merge-queue status` lists), taking its front mark;
  otherwise `-placement back`. A name not in line is refused
  (`placement_behind_not_in_line`).
  - A merge placed `behind=MERGE` waits on MERGE: it is not admitted until
    MERGE has left the queue.
  - If MERGE leaves without landing, the merge behind it fails too, naming
    MERGE, and its requester is told.
  - Once MERGE is requeued, or discarded and asked for again, a merge behind
    it that has not failed yet waits on it again. When MERGE comes back behind
    that very merge, that merge waits on nothing.
- `-compact-after`, and the hook flags `-pre-deploy-prompt`,
  `-pre-deploy-script`, `-post-deploy-prompt` and `-post-deploy-script` (which
  replace the repository's hooks of that stage), ONLY when the user asked for
  them on this merge; never copy this workspace's own deploy hooks in.
- The version increment, by these rules, in order:
  1. The merge lands on the main branch of a repository whose lifecycle config
     sets `version_tag` (Zettel's master): give only `-changelog-line TEXT`, in
     the voice of a release note. The daemon decides the increment when the
     merge lands (owner ruling): MINOR when the landing's own changes add,
     change, remove or rename a `.proto` file (generated bindings alone do not
     count), else PATCH.
  2. Any other merge (an unversioned repository, or into a parent workspace):
     neither `-changelog-line` nor `-major`.
  - NEVER state minor or patch: the flag `-version-part` is gone and is
    refused.
  - CRITICAL: NEVER give `-major` unless the user asked for a major version. It
    is the only increment that can be stated, goes beside `-changelog-line`,
    raises MAJOR and resets the other two numbers.

## 1. Request it

- Finish this workspace (outcome `landed`, the default; `-outcome delivered` and `abandoned` land nothing and take none of these flags): `workspace finished here -placement back|front
  [-changelog-line TEXT [-major]]`.
- One-shot child for a piece of work: `workspace create -repository here
  -relationship child -parent here -lands-into main -context fork -fork here
  -one-shot -prompt TEXT` (or `-context fresh`, with a prompt that carries
  everything), the prompt naming the piece to implement and its tests.
- Landing child, for a rescue or at the user's ask only: `workspace create -repository
  here -relationship child -parent here -lands-into main -source-branch BRANCH
  -context fork -fork WS -one-shot -prompt TEXT [-close-after WS]
  [-cleanup-source-worktree] [-compact-requester-after] [-profile-gate]`.
- Either child's prompt tells it to land itself with `workspace finished here
  -placement back|front` and, for Zettel's master, `-changelog-line TEXT`.
  - The child is drawn in this workspace's feed as a bubble (its name opens
    it, with its short and long summary, bordered in its status color while
    open) and listed in the footer's children panel while open, then in the
    topbar summary's click menu once merged or finished. A child acknowledged
    merged is finished.
- Refused: report the printed arm verbatim and STOP.

## 2. End the turn

- After finishing `here`: say in one line that the deploy is requested, finish
  the turn's work, and end the turn normally. When it ends, the repository's
  finish-stage hooks run first, before the deploy is put in line
  (`/zettel-workspaces`); the deploy starts after them.
  NEVER request it a second time.
- After creating a child that lands work: say so in one line and carry on with
  this workspace's work. The child lands itself; do NOT wait, poll or check on it.

## 3. Answer the merge's prompts (later turns)

- a. A conflict-resolution prompt: finish the WHOLE rebase in this one turn, in
  the worktree the prompt names. Resolve the conflicted files so the result
  builds, `git add` them, continue with the exact command the prompt gives, and
  do the same at every later stop until git says the rebase is done.
  - CRITICAL: NEVER end the turn with the rebase unfinished, and NEVER run
    `git rebase --abort`.
  - The queue then checks the rebase. When it is not finished, or a commit is
    missing, it prompts again saying exactly what is left; after three attempts
    in all the merge fails.
  - A commit the rebase drops on purpose is declared from that turn:
    `merge-queue dropped-commit -commit SHA -reason TEXT`.
- b. A test-failure prompt: remediate as a TARGETED loop over exactly the
  failing cases it hands over: run them with the commands it gives, fix, rerun,
  until every one passes; then commit the fix with its tests and end the turn.
  CRITICAL: NEVER run a whole suite or `tools/test/test-all.sh` while remediating, and
  NEVER end the turn while a handed-over case still fails. A turn that commits
  nothing fails the merge without another run.
- When a conflict or a failure cannot be repaired correctly, give the merge up
  from that turn: `merge-queue give-up -reason TEXT`, then end the turn saying
  why. The merge leaves the queue at once and no test run starts. CRITICAL:
  NEVER leave a repair broken, unresolved or uncommitted on purpose to make the
  merge fail; that spends a whole test run on a merge that cannot land.
- When a conflict's resolution leaves the target carrying ALL of the branch's
  work under other commits, so the rebase drops every commit of the branch,
  declare it from the resolving turn: `merge-queue already-landed -reason TEXT`.
  The merge then ends as already on the target with nothing to land, instead of
  failing as work lost. A rebase that drops every commit undeclared still fails.
- c. The line "Your child `X` deployed; this is its one update to you.": report
  it in one line, then go to step 3e when it was a round of an
  instrumentation loop;
  otherwise STOP. A merge that left without landing stays off the queue with
  its request: requeue it with `merge-queue requeue NAME` (NEVER re-request it,
  NEVER make a new workspace), or end it with `merge-queue discard NAME`. A
  request whose enqueue compaction ended killed, failed or timed out (or whose
  finish stage or turn wait failed) stands off the queue the same way, cause
  `enqueue_failed`, listed by `status` and `summary`, and its workspace is told
  the cause; `requeue` compacts it again before it goes in line. A request is
  never held only for the next boot. A
  report of a landing
  on Zettel's master arrives once the build carrying it runs; a report that
  the repository's deploy stage is held or the rollout failed means the
  running build does NOT carry it. The line arrives once the child's change is
  deployed: for a merge in Zettel's own repository once the build
  carrying it runs, and in any other repository at the landing. If the rollout
  stops short, you are told of a failed deploy ("workspace `X`: deploy failed") instead.
- d. A notice that a subscribed queue depleted, was paused or was resumed: act
  only as far as the work the subscription was taken for calls for; otherwise
  report it in one line and STOP. A paused notice means the queue is held; the
  resumed notice that follows says it runs again. NEVER poll the queue between
  notices. A notice that waited behind your turns lists every change since the
  last one you were told, oldest first, and its queue is the queue as it stands
  when it reaches you. A notice saying the subscription ended is the last;
  subscribe again only if the work you subscribed for still needs it.
- e. A landing report for an instrumentation round: reproduce, read the records
  the round added, and dispatch the next round as work to a one-shot, which
  writes and lands it: the fix, or the records still missing. When the round's
  own workspace added them, the next change to them is rework, and goes to it.
  While a round runs, work the next open question; never wait on it.
- f. A report that a deploy HOOK failed (a script that exited non-zero, ran
  past its timeout or could not start, or a prompt hook that did not
  complete): investigate it from the hook's tab and its log, fix the cause,
  and finish again. A failure after the local merge landed keeps the landing.

## 4. Controlling the queue

- `merge-queue status [-repository here|DIR]` reads every queue, or one. Each
  queue's `offQueue` lists the merges that left it without landing, with name,
  branch, kind and cause, and its `size` counts the queue now: `inQueue`
  (running, waiting and out of line together), `running`, `waiting`,
  `outOfLine` and `offQueue`. Its `contextOptimization` says what the queue
  does to a workspace entering it (`merge-queue context`, next). Its
  `batching` says whether it lands its merges in batches, and which merges the
  batch at hand holds, why, and where it stands (`merge-queue batching`).
  - **A NEW QUEUE FEATURE OR SETTING UPDATES THIS REPORT IN THE SAME CHANGE**
    (owner ruling, 2026-12-23): whatever changes how a queue treats its merges
    is read here, so nobody has to guess it from the merges' behavior.
- `merge-queue context on|off -repository here|DIR [-only compaction|model-switch]`
  turns what ONE repository's queue does to the context of a workspace
  entering it on or off, whole or one half alone. Both halves are on unless a
  repository turned them off.
  - `compaction` compacts the workspace's conversation before its merge goes in
    line.
  - `model-switch` runs its session on Sonnet while its merge is in the queue
    and on Opus for a test repair, then returns it to its own model. Off, the
    workspace keeps its own model throughout.
  - A merge already in the queue keeps the model it entered on.
  - Change it only when the user asks.
- `merge-queue batching on|off -repository here|DIR` turns on or off whether
  ONE repository's queue lands its merges in BATCHES. It is off unless turned
  on, and survives restarts. Change it only when the user asks.
  - While it is on, the merge queue lead chooses which waiting merges go
    together and in what order. Zettel chooses none itself. They run as
    ordinary merges, each rebased onto the one before it with a merge commit
    and version of its own, are tested once, landed at once and deployed once.
  - Each merge's own workspace rebases it and resolves its conflicts, one merge
    at a time. A batch of several has a workspace of its own, its MEDIATOR, which
    repairs its failing tests. A batch of one has none: it goes by its merge's
    name, and that merge's own workspace repairs it. A batch whose tests failed
    steps aside while it is fixed, another runs meanwhile, and the fixed one goes
    next.
  - Merges that arrive join a batch that waits, up to 8 in one, and no new batch
    is made while a waiting one can take them. Only a batch whose status is
    waiting grows, one whose tests were fixed included.
  - At most three batches exist at a time, one whose tests are being fixed
    included. The ones behind the head are rebased onto the main branch, their
    conflicts resolved, while the head tests, and again whenever it moves.
  - The mediator closes by itself once its batch's deploy is approved. The
    sidebar draws the batch as the mediator's row with its merges beneath it, and
    a batch of one as its merge's own row. The queue's section holds nothing
    that is not in the queue.
  - A merge that cannot be landed in its batch leaves the queue with cause
    `dropped_from_batch`, and its workspace is told why; `requeue` puts it back.
  - Turned off, a batch that has not landed is taken apart, and its merges land
    one at a time.
  - Refusals: `no_merge_queue_lead` (the lifecycle config sets no
    `deploy_checks`), `unknown_repository`.
- `merge-queue batch` is the merge queue lead's word on a batch.
  - `batch MERGE... -name NAME -why TEXT` chooses the next one in landing order,
    only in answer to a brief that asks for it. NAME names its mediator; leave
    `-name` out for one merge alone. Refused while a waiting batch can take one of
    the merges, naming that batch, and while three batches exist.
  - `batch -add MERGE... -to BATCH -why TEXT` puts more merges at the end of
    BATCH, while it waits. They are rebased onto its last merge at once. With a
    batch of one, `-name NAME` names the mediator made with the addition; a batch
    that has its mediator takes no name.
  - `batch -drop MERGE -why TEXT` takes a merge out of its batch and off the
    queue. The batch's mediator may say it too, of its own batch.
  - Refused `not_merge_queue_lead` from any other workspace. `batch_refused`
    says what to correct, and a refused choice changed nothing.
- `merge-queue summary [-repository here|DIR|-all] [-window AGE]` prints the
  queue's state as plain text, for the owner to read on a phone while
  remote-controlling a workspace. It is the answer to "how is the queue",
  "what is merging" and "when does mine land" from a phone; relay it as it is
  and do not reformat it.
  - The text is plain: one fact per line with a blank line between every two
    lines, no table, no markdown, no JSON. The daemon composes it
    (`zettel.v1.GetMergeQueueSummary`), so it is assembled in one place and
    the command only prints it.
  - It covers the calling workspace's repository unless `-repository DIR`
    names another or `-all` asks for every one. `-window` is the history
    window as an age (`90m`, `36h`, `7d`), `24h` by default.
  - Each line is present only when it applies: whether the queue runs or is
    paused (and who paused it), a standing deploy hold, the waiting merges in
    order with their marks (front-placed, waiting behind another merge, parked
    at a cold gate), the active merge with its time, step, repair rounds and
    the version it will tag, the merge queue lead's state, the window's landed,
    failed and evicted merges with a reason for each failure, the average and
    slowest enqueue to landing, the average test gate, the last landings with
    their version and duration, the merges that left the queue without
    landing and wait to be requeued or discarded, and an ESTIMATE of when the
    last waiting merge lands.
  - The failure and timing figures come from the metrics store
    (`/zettel-metrics`), which does not label them by repository: they
    count every repository, and the text says so when it covers one. When the
    store cannot be read, a line says so in their place and the daemon logs
    it at ERROR.
- `merge-queue landings -repository here|DIR -since WHEN [-until WHEN]`
  answers what landed on the repository's main branch in the window, from the
  record the daemon writes at each landing naming its path. WHEN is an age
  (`90m`, `36h`, `7d`), a date (`2026-11-20`, local midnight) or an RFC 3339
  instant; an unset `-until` is now; both edges are inclusive.
  - `throughQueue` lists, with its `count`, the merges the queue landed: a
    finish, a one-shot's or a landing child's included.
  - `otherwise` lists, with its `count`, every other landing, each with its
    `path`: `queueBypass`, `mergeQueueLead`, or `direct` (`land-direct.sh` run
    by a caller holding neither role).
  - `land-direct.sh` records each landing it makes itself, with
    `merge-queue record-landing -repository DIR -branch BRANCH -head COMMIT`
    from the caller's worktree. Run it by hand only as the one command the
    script prints when it exits 5, a landing the daemon did not record.
  - `land-direct.sh` gets a landing's next version from the read-only verb
    `zettel merge-queue next-version -previous VERSION [-major]` (changed paths
    on stdin). Agents never need to run it.
  - CRITICAL: "merged through the queue" is the `throughQueue` list ONLY.
    Report the `otherwise` list separately, and NEVER fold it into the
    queue's count.
  - A `coverage` of `partial` means recording began after the window's start,
    at `recordedSinceMs`: the lists hold only the landings since then. Say so
    in the answer; NEVER count commits on the main branch to fill the gap.
  - NEVER count `merge(<branch>): ...` commits or grep logs to answer how
    many landed.
- `merge-queue dequeue MERGE`, `merge-queue move-up MERGE` and
  `merge-queue move-down MERGE` take a merge off the queue or move it one
  place. MERGE is the name `merge-queue status` lists it under (a landing child's workspace name), or `here` for this workspace's own merge.
- `merge-queue move MERGE|here -placement front|back|behind=MERGE|index=N`
  moves a WAITING merge to any place in its queue in ONE atomic call. CRITICAL:
  use `move` whenever a merge must go more than one place; NEVER loop
  `move-up`/`move-down`.
  - `front` is the head of the waiting line: directly behind the running merge,
    ahead of every other waiting merge INCLUDING earlier front placements; the
    merge becomes a front merge.
  - `back` is behind every waiting merge.
  - `behind=MERGE` is directly behind the merge the queue lists under that name
    (waiting or running; behind the running merge is the same place as front).
    Unlike `-placement behind=` on a request, it sets up no wait on that merge
    landing.
  - `index=N` is the 0-based place among the WAITING merges (the running merge
    is not counted; 0 is the front).
  - The moved merge takes the front mark of its new place (front at the head,
    otherwise the mark of the merge directly ahead), so front merges stay ahead
    of ordinary ones. A merge already on that place answers success and stays.
  - Refusals, each changing nothing: `no_such_queued_merge` (the workspace has
    no WAITING merge: none, running, only requested, or stepped aside for a
    repair), `placement_behind_not_in_line` (`behind=` names no merge in line on
    that queue), `index_out_of_range` (carries `index` and `waiting`; the last
    place is waiting-1).
- A merge's request lives until it lands or is discarded. Any exit short of a
  landing (dequeue, failure, a restart that could not resume it, backlogged at its
  cold gate, the merge ahead not landing) keeps it OFF THE QUEUE with its
  cause, keeping its branch, changelog line, `-major`, hooks and cleanup
  flags.
- `merge-queue requeue MERGE|here [-placement back|front|behind=MERGE]
  [-model M]` puts the SAME request back in line as itself (same workspace,
  same branch and values). Placement defaults to back.
  - `-model M` makes the merge's session resume on model M in the same step,
    so a cold conversation is read once on it, with no separate SetModel; M
    not in the login's catalog is refused `not_in_catalog`.
  - A merge whose workspace is parked at its cold gate is requeued too: it
    goes in line skipped, and the daemon answers the gate at once by a
    compaction of the whole conversation with Haiku, keeping the prompts held
    at the gate. The merge resumes at its place once the session is up.
  - MERGE names any merge off a queue, one `status` hides because some of its
    own work is on the main branch included.
  - Refusals: `unknown_merge`, `ambiguous_name` (several merges off the queues
    share the name; run the verb with `here` in the workspace of the one
    meant), `still_queued`, `branch_gone`, `already_landed`,
    `workspace_finished`, `placement_behind_not_in_line`, `not_in_catalog`.
- `merge-queue discard MERGE|here` ends a request off the queue, finishing no
  workspace. It names its merge as `requeue` does. No branch is ever deleted.
  A merge still in line is refused `still_queued` (dequeue first).
- `workspace finished` answers at once: the
  queued merge's gate runs the repository's rule suites (`repo-scans`,
  `byte-compile`, `shellcheck`, `ert-rules`, `webapp-rules`) first, and a
  failure reaches the workspace as the gate's fixing attempt. The contract is
  `AGENTS.md`, "The merge queue's test gate and
  remediation contract".
- `merge-queue pause -repository here|DIR|all` and `merge-queue resume
  -repository here|DIR|all` suspend or resume a queue. `-repository` is
  required; `all` names every repository's queue.
- `merge-queue pause -hard -repository here|DIR|all` is a HARD STOP: it pauses
  the queue and also interrupts the agent turn of every merge stopped at a
  fixing attempt or a conflict resolution. A turn at any other step (a deploy-stage prompt)
  is left to finish. A queue already paused is not refused. On resume, each
  interrupted step is prompted again without spending an attempt.
  - CRITICAL: hard-stop ONLY when the user asks to stop the queue's work now.
- `merge-queue pause -to-land -repository here|DIR|all` marks a pause made to land a change: the only
  pause the queue bypass holder's turn end lets through. A pause without it,
  such as one the user asked for, stands until it is resumed explicitly.
- A queue the HOST paused (`by the host` in its hover) stands for a merge
  test gate whose runner could not be built or started: nothing of the branch
  was judged and no fixing attempt was spent. Resume it once the cause named
  is fixed; the merge's gate then runs again from its start.
  - A runner the compiler rejected at the branch's own source is not such a
    fault: it is the branch's failed gate, and goes to a fixing attempt.
- Each queue has two exclusive slots, each held by at most one merge: the
  HEAD (the one merge running the test gate and landing) and FIXING TESTS (one
  merge fixing its failing tests out of line).
- ONLY THE HEAD REBASES: a waiting merge keeps its base until it heads the
  queue, and a head whose rebase conflicts resolves them in its session while
  it holds the head, so the merges behind it wait for that turn.
- A head whose WHOLE test suite finished with any failure STEPS ASIDE for its
  session to fix them.
  - It takes the fixing-tests slot, or waits for it out of line, in order, when
    another merge holds it. The next merge in line takes the head at once.
  - A merge waiting for the fixing-tests slot has its brief delivered once it
    holds the slot, not before; nothing is handed its session until the
    holder's return grants it the slot.
  - `merge-queue status` lists it at stage `fixing_tests` or
    `awaiting_repair` (the fixing-tests slot awaited, and its 1-based place).
    The sidebar draws "fixing tests", and "waiting", in grey, for each merge
    awaiting the fixing-tests slot, under the head.
  - Once its turn ends it goes back in line at the first waiting place, next
    after the merge being worked on, never evicting it. It then rebases onto
    the tip and reruns its whole suite when it heads the queue.
  - A test step aside spends one of its fixing attempts: a failing suite
    after its last one fails it out. Resolving a conflict spends none.
  - A merge with nobody in line behind it repairs in place, holding the head.
  - It survives a daemon restart.
- `merge-queue subscribe [-repository here|DIR]` has this workspace told, in
  one short line naming the queue, when the queue AS A WHOLE depletes, is
  paused, or is resumed, instead of polling it. It is never told what one
  merge does (put in line, started, stepped, landed, failed, taken off,
  deployed). It ends on `merge-queue unsubscribe`, on the workspace's finish,
  and on its own when a queue in scope depletes, that notice being its last
  (subscribe again to follow the next work).
- To watch ONE workspace's merge land, deploy or be evicted, subscribe to that
  workspace, not the queue: `workspace subscribe WS` (`/zettel-workspaces`)
  holds `-events lifecycle` by default, which tells deployed (the change is
  done: in Zettel's own repository once the build carrying it runs, and
  elsewhere when its merge lands; a rollout that stopped short is told as
  failed, and means the change is NOT known to be running), evicted (with the reason),
  finished (its notice says how the work ended: landed, delivered or abandoned) and cold_gated. WS need not have a merge
  in line yet, and each workspace watched takes its own subscription, which
  ends by itself once WS has finished and nothing more of it is left to tell
  (its last notice says so), or on `workspace unsubscribe WS`
  (`/zettel-workspaces`, `subscribe`). Waiting for 'after X lands' is this,
  never a queue subscription.
- A repository whose `.zettel/lifecycle.yaml` sets `deploy_checks` holds
  its queue's head after every deploy until the deploy is checked.
  - A queue that lands in batches gets its next batch ready meanwhile: chosen,
    rebased, its conflicts resolved, and tested. Only its landing waits.
  - Deploys in a row form a chain. The repository keeps ONE standing merge
    queue lead across every deploy, on Opus at low effort: it checks each
    deploy, fixes what it dispatches to itself in the same turn (finishing on
    its own), and settles an escalation with the user (finishing once they
    agree). It leads the merge queue's space and is named `merge queue` by
    every `zettel` verb (its stored name, `deploy-mediator`, no longer
    resolves, and no create or rename may take it). It stays open, warm and in
    sight for good, and the queue's purple label opens it too;
    its conversation is compacted by Haiku the moment three quiet checks
    follow a dispatch or an escalation, never cleared.
  - The merge queue's header says what the last deploy is at ("deploying",
    "checking deploy", "fixing deploy", "testing deploy fix"). It holds back the
    next merge only: a landed merge leaves the queue at its landing.
  - The sidebar labels the repository in purple: "HOT-LOADING LEARN" while
    a build rolls out (a landing's or a landed fix's), "ASSESSING LEARN
    HEALTH" while the lead checks it, "FIXING LEARN" while the
    lead fixes it or what its gate failed on, "TESTING
    LEARN FIXES" while a finished fix runs its gate and lands. A click
    selects the workspace at work.
  - `merge-queue status` answers its advance as `checking`, with its stage
    (`rolling_out`, `assessing` or `fixing`, naming the lead) and
    `remediations_in_a_row`; `paused` wins while the queue
    is also paused.
  - Only the lead decides, from the turn its check's brief started, with
    `merge-queue check approve|escalate -summary TEXT`, or
    `merge-queue check dispatch -summary TEXT` reading the
    problems from standard input as a JSON list of `{"statement", "evidence"}`.
  - The lead also keeps the kinds of log record the checks leave out,
    with `merge-queue check ignore -operation OP [-message TEXT] -why TEXT`
    and `merge-queue check unignore -operation OP [-message TEXT]`; a
    check whose window holds no other warning or error runs no lead turn.
  - The repository's lead, when `production_checks` in
    `.zettel/lifecycle.yaml` is on, reviews what production logged between
    landings: it decides each span with `production-check decide -summary TEXT`
    or `production-check dispatch -summary TEXT` (children as JSON on standard
    input) and folds one child into another with
    `production-check fold -folded WS -surviving WS`; both checking leads'
    duties are the one lead prescription, `harness/metaprompt/lead.md`.
  - Any agent starts an on-demand production run with
    `production-check run -repository here|DIR`, as the `run` row of the
    topbar's production-checks chip does: the repository's lead reviews everything the
    log-site tally keeps, proposes one child per issue, and makes what the user
    approves with `production-check dispatch-approved -summary TEXT`
    (children as JSON on standard input), apart from any span and whatever the
    pause. Refusals: `unknown_repository`, `checks_off`.
  - Any agent pauses a repository's production checks with
    `production-check pause -repository here|DIR` and resumes them with
    `production-check resume -repository here|DIR`, as the `auto` row of
    the topbar's production-checks chip does. A pause interrupts the repository's lead,
    drops every undecided span, and refuses its span decisions and folds with
    `paused`; a resume starts the checks again at the first landing after it.
    Refusals: `already_paused`, `not_paused`, `unknown_repository`,
    `checks_off`.
  - Refusals: `not_merge_queue_lead` (not the workspace the check was told to) and
    `no_deploy_check_owed` (a fix is dispatched already). A dispatch is never
    refused for what the deploy holds.
  - An escalated check holds the queue until the escalation's fix deploys and
    is approved, or the user releases it: the sidebar's "release" beside
    "LEARN NEEDS YOU", or `merge-queue release-escalation -repository
    here|DIR`, refused `no_escalation_held` when no escalation holds the
    queue. The lead stays open.
  - The lead's `workspace finished` answers `landing_directly`:
    it never joins the queue. Its gate, direct landing and deploy run
    unattended; a failed gate comes back to it as a resumed turn.
- Holding or releasing a repository's deploys is `/zettel-runtime`'s.

### Commandeering the running spot

The user wants a merge to run BEFORE the one already running, not merely be
next (owner ruling 2026-10-23). CRITICAL: do this only when the user asked for
it; it discards the running merge's test progress.

1. Put the commandeering merge at the front: a new request uses
   `-placement front`; a waiting one is moved there in one call with
   `merge-queue move MERGE -placement front`.
2. `merge-queue status` and note the running merge's name. Its request is
   kept when it is dequeued; nothing needs recording.
3. `merge-queue dequeue RUNNING`. The commandeering merge starts.
4. Once `merge-queue status` shows the commandeering merge running,
   `merge-queue requeue RUNNING -placement front` puts the displaced merge
   back at the FRONT so it runs right after. Anyone may run it: NEVER prompt
   the workspace, and NEVER re-request the merge.
5. Report which merge was displaced and that it was requeued.

- **CRITICAL: between the dequeue (step 3) and the requeue (step 4), a
  different front placement can slip ahead of the displaced merge.** Nothing
  closes this gap short of a daemon verb that does all of it atomically.

## Notes

- **CRITICAL: Always call the INSTALLED front door,
  `~/.claude/skills/zettel-merge-queue/zettel`, never a worktree's own
  copy.**
- **CRITICAL: NEVER merge, commit, cherry-pick, rebase, reset or push onto
  master by hand, nor change the queue by hand, nor poll it in place of a
  subscription.** The queue is the only path into master.
- **CRITICAL: On a failed or refused merge, report and stop.** Never retry by
  hand or work around the queue.
  - The one refusal answered in place is `no_layout_facts`: the workspace
    records no merge geometry. Restate its landing target with
    `workspace set WS -lands-into main` (or `-lands-into W`), as the refusal
    says, then finish it again. That records the geometry explicitly, and
    nothing is ever inferred (`/zettel-workspaces`, "NO MERGE GEOMETRY").
