<!-- used by: daemon internal/merge/batchround.go (batchBrief); placeholders: {{new}}, {{left}}, {{waiting}}, {{must}}, {{ended}} -->
The merge queue is ready for its next batch. Choose which waiting merges land together, and in what order. ANSWER NOW, in this turn, with this one command:

`zettel merge-queue batch NAME NAME ... -why "<why these land together>"`

An answer is required, and it must be quick: choose from what this message says and what you already know. Do not read code, run tests or ask anyone. Nothing lands until you answer: Zettel chooses no merge itself.

What a good batch is:

- Prefer merges that touch the same subsystem or feature: you repair them from one understanding of the code.
- Prefer merges with the same parent: they are parts of one piece of work.
- Aim for 4 to 8 merges: one test run and one deploy then serve them all. Take fewer only when fewer wait, or when the rest would not go well together. Every conflict and failing test in the batch comes to you, not to the merges' own workspaces.
- Landing order puts a merge others build on first.

What the batch must hold:

{{must}}

Batches that ended without landing since you last chose, their merges back in line: {{ended}}

New in the queue since you were last told, each with its parent, its size, where it changes, the merges it shares files with, and what it does:

{{new}}

Gone from the queue since then: {{left}}

Still waiting, told to you earlier: {{waiting}}

If the command refuses a name, it says why and gives the closest names: correct it and send the whole command again. The batch starts as soon as the command is taken.
