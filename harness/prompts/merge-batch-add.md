<!-- used by: daemon internal/merge/batchround.go (batchBrief); placeholders: {{places}}, {{new}}, {{left}}, {{waiting}}, {{passed}}, {{must}}, {{ended}} -->
Merges wait in the queue, and a batch that waits can take more. Say which join it. ANSWER NOW, in this turn. Where the merges can go, each place with its command:

{{places}}

An answer is required, and it must be quick: choose from what this message says and what you already know. Do not read code, run tests or ask anyone. Zettel adds no merge itself.

- Add every merge that lands well with the batch: the same subsystem or feature, or the same parent. One command adds several, in landing order, behind the merges the batch holds.
- Each is rebased onto the batch's last merge at once, and the merges already there are left as they are. Its conflicts go to its own workspace.
- No new batch is made of a merge that a waiting batch can take. One you leave out waits until that batch goes to work or ends, and you are not asked about it for this batch again.
- A batch of one merge has no mediator, so its command carries `-name <batch-name>`: Zettel makes that workspace with your answer, and the batch goes by its name from then on. Name it for what the batch lands, in a few lowercase words joined by hyphens.

What the answer must hold:

{{must}}

Batches that ended without landing since you last chose, their merges back in line: {{ended}}

New in the queue since you were last told, each with its parent, its size, where it changes, the merges it shares files with, and what it does:

{{new}}

Gone from the queue since then: {{left}}

Still waiting, told to you earlier: {{waiting}}

In line, but no batch can take them now: {{passed}}

A batch may go to work before your answer comes. The command then refuses with the reason, and you are asked again with what stands. For any other refusal, correct what it names and send the whole command again.
