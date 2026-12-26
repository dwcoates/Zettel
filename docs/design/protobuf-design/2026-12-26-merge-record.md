# One record of a merge, sent whole

The sidebar, footer and merge bubble each stated a merge's status from fields
of their own, and they disagreed. The design is
`docs/design/merge-bubble/README.md`.

Designed autonomously (create-or-update-protobufs, autonomous mode).

## Assumptions

- ASSUMPTION (systems): proto, daemon (merge, footer, sidebar, the durable
  feed rows), webapp. Emacs lisp draws none of the retired fields.
- ASSUMPTION (non-additive): the surfaces' own merge status fields are retired;
  a page on another build is told to reload.

## Landed changes

- `frontend/v1/merge_record.proto`: `MergeRef`, `MergeRecord` (revision,
  members, mediator, tabs of steps, word, standing, what history is missing).
  A step carries its id, its only word, its kind as a oneof arm, its span and,
  when it is one workspace's alone, that workspace.
- `FooterStatus.merge`, `RosterRow.merge` (a single merge or a batch's
  mediator alone), `FeedMergeHead.record`.
- Retired: the merge words, stages, held and paused fields those three carried
  beside them.

No new stream: each surface's own stream carries the record.
