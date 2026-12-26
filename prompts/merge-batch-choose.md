<!-- used by: daemon internal/merge/batchround.go (batchBrief); placeholders: {{new}}, {{left}}, {{waiting}}, {{passed}}, {{must}}, {{ended}} -->
Merges wait in the queue that no waiting batch can take, and there is room for another batch: at most three exist at a time, in whatever state. Choose which waiting merges land together, and in what order. ANSWER NOW, in this turn, with this one command:

`zettel merge-queue batch NAME NAME ... -name <batch-name> -why "<why these land together>"`

An answer is required, and it must be quick: choose from what this message says and what you already know. Do not read code, run tests or ask anyone. Zettel chooses no merge itself: until you answer, the queue has nothing more to get ready.

FOR ONE MERGE ALONE, LEAVE OUT `-name`: the batch goes by the merge's name, and the merge's own workspace fixes its failing tests.

For several merges, Zettel makes a workspace called `<batch-name>`, the batch's mediator: every failing test in the batch goes to it, not to you and not to the merges' own workspaces, which resolve only their own conflicts. Name it for what the batch lands, in a few lowercase words joined by hyphens, as a branch is named. It closes by itself once you approve the batch's deploy.

What a good batch is:

- Prefer merges that touch the same subsystem or feature: its mediator repairs them from one understanding of the code.
- Prefer merges with the same parent: they are parts of one piece of work.
- Aim for 4 to 8 merges, 8 being the most a batch holds: one test run and one deploy then serve them all. Take fewer only when fewer wait, or when the rest would not go well together. Never hold a merge back to fill a batch.
- Landing order puts a merge others build on first.

What the batch must hold:

{{must}}

Batches that ended without landing since you last chose, their merges back in line: {{ended}}

New in the queue since you were last told, each with its parent, its size, where it changes, the merges it shares files with, and what it does:

{{new}}

Gone from the queue since then: {{left}}

Still waiting, told to you earlier: {{waiting}}

In line, but no batch can take them now: {{passed}}

While the batch waits behind the one at work, you are asked to add the merges that arrive to it, and no new batch is made meanwhile. A merge you leave out now waits until this batch goes to work or ends.

If the command refuses, it says why, with the closest names for a merge it does not know: correct it and send the whole command again. The batch's merges are rebased as soon as the command is taken, and its tests begin once it heads the queue.
