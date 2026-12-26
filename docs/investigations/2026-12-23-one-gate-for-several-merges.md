# One test gate for several waiting merges

Status: reviewed, and not to be built. The review found the combined test sound
and the landing after it unsound; "What the review changed" replaces every part
of "The design" it contradicts. The queue has since learned to land merges in
batches by another design, in which the merge queue lead chooses each batch
(`merge-queue batching`), so this stays as the measurements and the objections it
holds. Author: the workspace `test-admission` (Zettel Optimization, Admission).
2026-12-23.

## The question

48 merges are waiting, and each takes its own gate, deploy and deploy check.
Can several be tested once, as one combined tip, and land together, each as
its own merge commit with its own version and changelog line?

## What it saves

From the archives of 64 merge gates (`state/merge-logs`, 2026-12-20 to 23) and
the metrics store. 17 of the 64 merges (27%) had at least one failed gate; 14
of the 22 failed rounds were in the rule suites.

The times below are replayed from those archives, in the order the merges ran.
They include the failed gates, finding the merge at fault, and that merge's own
gate afterward. They leave out fixing, which happens out of line, and the
deploy check.

| Merges in a batch | Seconds a landing | Saved |
|---|---|---|
| 1 (today) | 364 | |
| 2 | 351 | 4% |
| 3 | 317 | 13% |
| 4 | 291 | 20% |
| 6 | 274 | 25% |
| 8 | 262 | 28% |

- With no failed gates, four at a time would be 147 seconds against 316, less
  than half. Failures take most of the gain: with a 27% chance each, about 7 in
  10 batches of four hold at least one failing merge.
- The failures that cost the most are in the main suites, not the rule suites.
  With only the rule failures gone, four at a time would be 251 seconds against
  348; with only the main failures gone, 207 against 332. A failed rule round
  holds the head 51 seconds on average, a failed main round 339.
- For 48 merges, 20% is about one hour out of 4.9.
- The model is a replay, not a measurement, and it leans toward the batch. It
  assumes full batches, a search after half of the failed gates of two or more
  merges, a search that finds every merge at fault, no flaky test and no
  restart. At four merges it saves 20% as written; 17% if every failed gate
  needs a search; 13% if a search also takes 120 seconds; 10% if each extra merge also
  takes 15 seconds to conclude. At two merges that last case is 6% slower than
  today.
- About half of the saving is testing (35 seconds a landing). The rest is one
  rebase, commit and deploy in place of several (38 seconds).
- With the deploy checks counted, a landing costs about 642 seconds, so 73
  seconds is 11%: one hour out of 8.6 for 48 merges.

**The deploy checks cost about as much as all the gates.** Of 38 checks, 6 sent
work to the merge queue lead and held the queue 1,020 seconds each on average;
the other 32 were over in seconds. Spread over the 22 landings of that period
it is 278 seconds a landing, which no batch size changes by itself. A batch has
one deploy and so one check, which saves some of it when the cause was not the
merge, and nothing when it was. That share is not known, so it is not counted
above.

## The design

### A batch is the front of the line, tested as one tip

1. The head rebases onto the target's tip, as today.
2. The head reads the merges standing right behind it, in order, and takes each
   one that can ride, up to the batch size. It stops at the first that cannot.
   A batch is therefore always an unbroken piece of the line's front, and no
   merge passes another by being easier to batch.
3. In a scratch tree it makes the merge commits one on another:
   `m1 = merge(tip, head)`, `m2 = merge(m1, second)`, and so on.
4. The gate runs once, on the last of them. Its suites are chosen from
   `tip..mk`, so it selects what each merge alone would have selected, and more.
5. If it passes, the target moves to `mk` in one fast-forward.

**No branch is moved to build a batch.** Every waiting merge is already rebased
onto the target's tip after each landing, so a rider's branch is merged as it
stands. The alternative, rebasing each branch onto the merge ahead, would leave
other merges' unlanded commits in a workspace's branch whenever it left the
batch. Here that cannot happen, because nothing writes a rider's branch.

A merge can ride when all of these hold:

- it waits in line, not behind a named merge, and not back from a repair;
- this daemon serves its workspace;
- its branch stands on the target's tip, and its worktree is clean;
- it lands on the same branch of the same checkout as the head;
- it asked for no hooks of its own before the deploy, and no profile;
- its lifecycle config is readable by this build;
- its merge onto the one ahead has no conflict.

A merge that conflicts with one ahead in the batch ends the batch. Once the
batch lands, the usual background rebase meets the conflict and the merge steps
aside to resolve it, as today.

### A rider is not held while it rides

A rider keeps its place in line, holds no lease, and its workspace can be
prompted. The batch remembers only its workspace and the commit it merged. If
the rider leaves the line, or its branch moves, the gate is cut and starts over
without it; what already passed is reused.

The leases are taken once, after the gate passes and before the target moves.
Under them each rider is checked again: still in line, workspace free, worktree
clean, branch on the commit that was tested. A rider that fails the check is
left out and the batch is tested again.

### Landing is one write and one fast-forward

Before the target moves, one database write records for every member its merge
commit, the commit it was made on, the batch, and which member is last. Then
the target is fast-forwarded to `mk`.

The target's own tip decides what happened. Every member whose recorded merge
commit the target carries has landed. If the target carries none, the rows are
dropped and every merge goes on as an ordinary one. A crash at any instant ends
in one of those two states, because one fast-forward cannot land part of a
batch.

After it, the pump concludes the members one at a time, in order, before it
admits anything else and even while the queue is paused. Each concludes through
today's code: its tag, counted from the merge ahead, its changelog line, its
landing record, its report, its worktree's removal. While a member's row
stands, the store refuses to move it, dequeue it or step it aside. (The code
that takes a merge off the line changes its memory and the queue tab before
the store, so it would have to ask the store first.)

A head whose batch did not land never lands its own merge commit from the
record: its tree was not the one tested. It goes back through the gate.

### A failed batch judges no merge

A failed combined gate is never a verdict on a merge. It only decides who
leaves the batch.

1. A failing suite clears every member whose own changed paths do not select
   that suite.
2. If one member is left, it is the one.
3. Otherwise the failing cases alone run on the tips in between, by halving.
   The first tip where a case fails names its merge. A failure that needs two
   merges together goes to the later one.
4. That merge leaves the batch, keeps its place, and rides no batch until it
   has had a gate of its own. The rest are combined again and tested, reusing
   what passed.
5. When the rest have landed, that merge is next. It is rebased on them and
   gets its own gate, which reuses nearly everything. If it fails there, all of
   today's rules apply unchanged: stepping aside, the brief, the attempts.

If the head itself is at fault, the batch is dissolved and the head runs its
own gate at once.

So a wrong guess costs one mostly reused gate and never a wrong verdict, and
the fixing rules need no change. Every failure takes at least one merge out, so
a batch ends at worst as one merge, which is today's gate.

### The handover check, the deploy and the deploy check

- **Handover check:** once, from the tip to `mk`. That is the handover the
  deploy will make. If it fails, the batch is dissolved and each merge meets
  its own check.
- **Deploy:** one, by necessity. The target stands on `mk`, and `mk` is the
  only tree that was tested, so deploying a commit in between would deploy an
  untested tree. The last member starts it; the others are recorded as waiting
  for it and are told when it is approved.
- **Deploy check:** one, naming every merge of the batch. The cost is that the
  lead has up to four merges to look at when something breaks.

### A restart

A restart during the gate drops the batch and forms it again; what passed is
reused, and no fixing attempt is spent. Watching the running gate across a
restart, as a single merge does today, can come later. A deploy does not
restart the daemon during a gate, because the deploy holds the queue.

## What the review changed

A reviewer who did not write the design read it against the code. These replace
the parts above that they contradict.

1. **Members are not concluded one after another.** The original has each member
   go through the pump after the fast-forward. A crash there loses a landing's
   tag and record; a restart gives a rider's workspace back to its agent and
   the late cleanup would then delete that agent's work; and one member whose
   workspace an older daemon serves stops the queue. Instead, right after the
   fast-forward, one step writes every tag, version and landing record and
   starts the one deploy. The workspaces close afterward, in any order, each on
   the daemon that serves it, and nothing waits for them.
2. **A worktree is removed only if it is clean and its branch is still on the
   tested commit.**
3. **The batch's rows are settled before anything else,** at boot and by the
   pump, by asking whether the target carries each merge commit.
4. **One deploy for several merges needs its own record.** Today a repository
   has one deploying merge, and a second replaces the first and logs an error.
   The row and the deploy check must name every merge of the batch.
5. **Riders count as being worked on,** so a merge back from repair, or moved to
   the front, goes behind them.
6. **The combined run is recorded as the batch's, never as the head's.**
   Otherwise a restart watches it again and takes its verdict as the head's own.
   On a restart it is stopped, and has ended, before the gate tree is reused.
7. **A search that names no merge dissolves the batch,** and the head runs its own
   gate. A flaky failure otherwise loops.
8. **Hooks after the deploy run after the shared deploy.**
9. **A landed member keeps its lease until its workspace is closed,** in a state
   a restart knows. Otherwise its agent could go on working in a workspace whose
   work has landed.
10. **The rider rules gain:** not waiting at the cold gate. The lifecycle config and
   the commits' identities are checked on the combined tip.

Still without an answer, and needed before anything is built:

- **A paused queue.** Concluding members that have landed would start a deploy
  while the owner has the queue paused. That is the owner's to allow.
- What happens when git refuses the fast-forward because the main checkout has
  local changes.
- Whether the other members' leases are held while a smaller batch is tested
  again.
- A rider that keeps committing would restart the gate without end.

These claims above are wrong:

- Not every waiting merge stands on the target's tip. A direct landing starts no
  rebase, and busy, paused, dirty or newly queued merges are skipped. Real
  batches will be smaller than the model's.
- A deploy can restart the daemon during a gate: one run by hand, one released
  from a hold, or a direct landing's. A batch loses its running gate each time;
  a single merge does not.
- A failing suite rarely clears a member when it is `repo-scans`, which nearly
  every change selects.

The review also found a defect in today's code: a merge whose landing was cut
off by a crash or a pause, right after the target moved, lost its tag, its
landing record and its deploy if another landing was made before it resumed.
It was fixed with this document. The version then counts from the later landing,
so the number is free but higher than that landing's.

## Promises kept

| Promise | How |
|---|---|
| Front marks and order | A batch is an unbroken piece of the line's front. A merge placed at the front during a gate goes behind the merges being worked on, as today. |
| Waiting behind a named merge | Such a merge never rides, so it is not admitted until the named one has left. |
| Conflicts step aside | Unchanged; a conflict inside a batch only ends the batch. |
| Attempts and briefs | Unchanged; only a merge's own gate spends one. |
| No coverage lost | The combined gate selects at least the suites each merge would, on the tree that will be on master. |
| No untested tip | Every tip master has had was gated. |
| Each merge its own commit, version and changelog line | Unchanged. |

One promise changes: the commits **between** the tips are not tested. Today
every merge commit on master was a gated tip. In a batch only the last one is.

## What needs the owner

The gate contract in `AGENTS.md` says no rule of it changes without a
conversation with the owner. These parts change one:

1. Merge commits inside a batch are on master without having been tested by
   themselves.
2. Several merges share one deploy and one deploy check, where the rule is one
   deploy for each merge commit.
3. The head's test tab shows the suites of the merges riding with it.
4. Merges of a batch that has landed would conclude, and deploy, while the
   queue is paused.

So the batch size is a setting in `.zettel/lifecycle.yaml`, and leaving it out
means one at a time, exactly as today. The code can land without changing
anything; turning it on is the owner's.

## The other lever: run the next gate during a deploy check

Today nothing is tested while a deploy is checked. The next merge could run its
gate in that time and wait only to land.

- On a quiet check it saves about 40 seconds a landing, the deploy and the check
  itself. On a check that sends work to the lead it could save about 160, after
  a repeated, mostly reused gate.
- The owner has ruled that no work ahead of its turn starts once a fix is
  dispatched, because the fix makes it stale (2026-11-14). The ruling stops new
  work from starting; it does not stop a gate already running. The next gate
  starts with the deploy, before any fix is dispatched, so it may finish during
  the fix. After the fix lands, the merge is rebased and tested again, reusing
  what the fix did not touch.
- So the saving with the ruling kept is between 35 and 60 seconds a landing: 35
  if every check that sends work out saves nothing, 60 if all of them do. Only
  building it shows where it falls.
- It is a medium change. "May run its gate" and "may land" become two answers
  where the code has one (`queueHeld`), a finished gate waits before it commits,
  and the status must draw a merge under test beside one still deploying. It
  adds no new way to land. A gate already survives a replaced daemon, and a moved
  target already sends the merge back to rebase and test again.
- The lead's own gate and the next merge's can run at once.

The reviewer advises building this first, measuring it, and only then deciding
on the combined gate. I agree.

## Considered: the rule suites on merges still waiting

A waiting merge has time to spare, so its rule suites could run before it takes
the head, and a failure would step it aside early.

- It saves 10 to 16 seconds a landing alone, 3 to 4%: a failed rule round is
  short. Of the 17 merges that failed, 6 failed only there; the other 11 would
  still have failed at the head. With batches of four it saves 40 seconds.
- `repo-scans` reads the whole tree, so every landing makes it stale. Run again
  for each of 48 waiting merges after each landing, it would cost about 2,200
  unit-seconds a landing, three times the gate itself. Run once for each
  branch, it costs about 45.
- The owner has ruled that a waiting merge never runs tests (2026-10-12 and
  2026-11-11, `rebasewaiting.go`, `daemon/AGENTS.md`), so it is a question for
  the owner, not something to build now.

## What to build

1. Setting: `repoconfig.v1.DeployLocalMerge.batch`, with the most merges in a
   batch. Refused below 2 and with `untested`.
2. `daemon/internal/merge/batch.go`: choosing riders, building the chain of
   merge commits, and the reasons a merge cannot ride.
3. `batchgate.go`: the combined gate, the search for the merge at fault, and
   the reduced batch.
4. `batchland.go`: leases, the last check, the one write, the fast-forward.
5. `internal/wsm`: the batch landings table, additive, and the refusals for a
   member that has landed.
6. The one step that writes every member's tag, version and landing record and
   starts the deploy, and the closing of workspaces after it.
7. A standing gate tree for each repository, detached, so its caches stay warm.
8. Metrics: batch size, failed batches, search runs, merges put out of a batch.
