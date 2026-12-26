# A re-announced workspace never re-opens: `zettel.v1.RegisterWorkspaceRequest.held`

2026-12-26, branch `deploy-mediator`. Designed autonomously.

## The defect

Registering a directory opens its workspace, a finished one included, because
adding a directory by hand should. Emacs registers for a second reason too: to
follow the workspaces it already holds onto another daemon. During the
2026-12-26 12:24:04 handover Emacs re-announced a batch's mediator while the
daemon was finishing it. The registration waited for the finish, then re-opened
the workspace 0.9 seconds after it closed. The queue had already forgotten the
mediator, so nothing closed it again.

## Assumptions

- Only the host knows which of the two reasons it registers for, so the request
  states it.
- Systems: the daemon and Emacs lisp. Nothing else registers workspaces.
- Additive: an unset `held` keeps the meaning registration had.

## Landed changes

### `RegisterWorkspaceRequest.held` (tag 2)

- WHAT: an optional empty message. Set, the host re-announces what it holds.
- WHY: a re-announcement carries no wish to open anything.
- `RegisterWorkspaces` has no such field: it is only ever a re-announcement.

### `RegisterWorkspaceError.finished` (tag 5)

- WHAT: an empty arm, answered to a re-announcement of a finished workspace.
- WHY: a success would make the host subscribe to a workspace nobody serves, and
  a re-open is the defect.
- Consequences:
  - The daemon refuses before it asks git anything, since the finish removes the
    worktree, and again on the row it registered.
  - Emacs ends the walk at INFO and leaves the workspace detached. The roster
    takes its tab away, and a later open walks it again.

### The merge queue's space, in the sidebar contract's comments only

- WHAT: the space's members are the merges in line and the batches' mediators.
- WHY: owner ruling, 2026-12-26. Any other workspace filed under the queue's
  lead read as a merge that never moves.
- No field changed.

Obviated-declaration sweep: nothing lost its last reference.
