# A merge queue lands its merges in batches

A queue tested and landed one merge at a time, so a hundred waiting merges cost a hundred full gates and as many deploys. With batching on, the merge queue lead chooses which merges go together, and the daemon tests, lands and deploys them once.

## Landed changes

### `UpdateMergeQueueRequest.batching` turns the mode on or off

- **What changed**: a new action naming a repository, with an on arm and an off arm. `no_merge_queue_lead` refuses it for a repository with no lead.
- **Why**: the mode is one repository's, durable, and off until asked for.
- **Consequences**: turning it off takes apart a batch that has not landed. Its merges keep their places.

### `UpdateMergeQueueRequest.batch` is the lead's word on a batch

- **What changed**: one action whose arm is what the lead says: `choose` (the merges in landing order, and why), `repaired`, or `drop` (one merge, and why).
- **Why**: the three are one conversation between the daemon and the lead, refused alike to anyone else.
- **Consequences**: `batch_refused` states its cause as an arm: not asked, the merges that are wrong, not repairing, or unfinished.
  - The merges arm lists every wrong merge with its reason and the closest names, so the lead corrects the whole choice at once.
  - A refused choice changes nothing.
- **Rejected**: taking the good names of a choice with a bad one. The lead chose them to land together, so the rest is not what it chose.

### `MergeQueueStatus.batching` says where the batch stands

- **What changed**: a status message, always set, that is off or on. On holds idle, choosing or the batch, with its merges, why they were chosen, and its stage: testing, resolving conflicts (naming the merge), fixing tests, or landed.
- **Why**: a queue's settings and state are read in its status, never guessed from its merges.
- **Consequences**: a batch's merges stay among the queue's entries until they conclude.

### `MergeQueueStatusOffQueueCause.dropped_from_batch`

- **What changed**: an arm for a merge the lead took out of a batch, or that failed in a batch of its own.
- **Consequences**: it carries no reason, which its workspace was told. The merge keeps its request and can be requeued.

### `UpdateMergeQueueBatchAdd.name` and an optional `UpdateMergeQueueBatchChoose.name`

- **What changed** (2026-12-26): a choice of one merge carries no mediator's name, and an addition carries one exactly when the batch has no mediator yet.
- **Why**: a batch of one is repaired by its merge's own workspace, so its mediator is made only as a second merge joins.
- **Consequences**: the request alone cannot say whether an addition needs a name, since that depends on the batch. The daemon refuses a missing or needless one through the `name` cause, whose reason says which. For a choice the count of merges decides, so a wrong name is an invalid request.
  - `MergeQueueStatusBatch.mediator` stays what a batch goes by: its mediator's name, or its one merge's.
- **Rejected**: a oneof of one merge or several named ones. The merges would be spelled two ways for one word.

### `UpdateMergeQueueBatchRefused.batch_waits` and `.too_many`

- **What changed** (2026-12-26): two causes that refuse a new batch. One names the waiting batch to add to, the merges it can take and its room. The other names the batches that exist.
- **Why**: no batch is made while a waiting one can take the merge, and at most three exist.
- **Consequences**: the lead's next command can be composed from the refusal alone.
- **Rejected**: one cause with a sentence. Each frontend would lose the batch's name as a value.

### `MergeQueueStatusBatch.rebasing`

- **What changed** (2026-12-26): a stage for a batch behind the head whose merges are being rebased. It read as waiting before.
- **Why**: only a batch that waits takes more merges, so the status has to tell the two apart, from the same definition the rule reads.
- **Consequences**: the sidebar's word and the status's stage agree at every instant.
