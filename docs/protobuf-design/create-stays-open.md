# A workspace's create says why the new workspace stays open

In a two-day program, 53 workspaces existed only to land a branch another
workspace had written, and the workspaces that wrote the work stayed open to be
closed by hand. The owner ruled (2026-12-25) that a task which lands as one
branch is done and landed by one workspace, a one-shot. A written rule is
missed, so a create a workspace asks for must name its choice: a one-shot, or a
reason to stay open.

## Assumptions (autonomous design)

- The two choices are already the two forms of a create
  (`CreateWorkspaceRequest.form`). Evidence tier: the contract itself.
- Who asked is on the request (`CreateWorkspaceRequest.requester`), and what
  kind of create it is (`originator`), so the exemptions need nothing new.
- The daemon's own creates never pass through the rpc, so they owe no reason by
  construction. Evidence tier: existing code (the intakes, the production and
  deploy checks, and the support command call the create verb).

## Iteration sequence

The reason on the standard form, then the refusal.

## Landed changes

### `CreateWorkspaceStandard.stays_open`

- WHAT: an optional message holding the creator's reason.
- WHERE: on the standard form alone. A create that is both a one-shot and
  staying open cannot be spelled, so the daemon needs no refusal for it. The
  command refuses the two flags together as a usage error.
- WHY a message and not a bare string: presence says the creator made the
  choice, and a later fact about it has a place to go.
- It is optional because the user's creates and the Slack emoji-ack system's
  owe none.
- The reason is recorded in the create's log record and kept with a create held
  for the network. It is no part of a create's identity (`createKey`): two
  asks for the same work that word the reason differently are one create.

### `CreateWorkspaceError.stays_open_unstated`

- WHAT: names the workspace that asked, and carries the sentence its agent
  reads.
- WHY one arm for a missing and a blank reason: the caller does the same thing
  about both.
- WHY not a Connect InvalidArgument: the request is well formed, and whether a
  reason is owed depends on who asks.
- It holds whatever the create lands into and with a prompt or without one, so
  an empty workspace prompted later is no way around it.
