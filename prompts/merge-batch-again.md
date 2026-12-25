<!-- used by: daemon internal/merge/batchrun.go (settleBatchFix); placeholders: {{merges}}, {{stands}} -->
Your last turn ended while the merge queue's batch ({{merges}}) is still with you: {{stands}}. The queue waits for it.

Finish the repair and commit it, then run `zettel merge-queue batch -repaired`. If one merge is what cannot be repaired, take it out with `zettel merge-queue batch -drop NAME -why "<why>"`.

If this turn ends without either, the batch is taken apart and its merges land one at a time.
