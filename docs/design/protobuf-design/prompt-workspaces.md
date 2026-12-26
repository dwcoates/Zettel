# One prompt to several workspaces is one bubble

An agent that sent one prompt to seven workspaces ran a command for each, and its
feed drew seven identical bubbles. The owner asked (2026-12-26) that one send be
one bubble, headed by every target's name, comma-separated.

## Assumptions (autonomous design)

- The daemon must be told that several submissions are one send. Joining rows
  that happen to hold the same text would guess, and would join two real sends.
- Two refusal rules stay as they are: each recipient refuses on its own, and the
  fan-out cap counts each one.
- A gather is the same act, one prompt to several workspaces, so it draws the
  same one row.

## Landed changes

### `endpoint_prompt_workspaces.proto`: `PromptWorkspaces`

- WHAT: the sender, the recipients, the prompt, `as_user` and one key; the
  answer holds one outcome per recipient (`turn`, `refused`, `failed`).
- WHY an rpc of its own: `SubmitPrompt`'s answer is one outcome for one
  workspace, and its call is routed to the daemon serving that workspace.
- WHY a refused recipient is not an error: the others were still prompted.

### `SubmitPromptRequest.batched`

- WHAT: the submission is one of a send to several workspaces, so it draws no
  sent row.
- WHY on the wire: a recipient may be served by another daemon during a
  handover, and the daemon that takes the prompt is the one that would draw it.

### `SubmitPromptTurn.held`

- WHAT: the prompt was held rather than delivered.
- WHY: the send draws the row itself, so it must learn what only the submission
  knew.

### `FeedAgentPromptAddressSent.workspaces`

- WHAT: the recipients' names, in order, each with how the send fared there.
- WHY not one composed string in `FeedAgentPromptAddress.name`: each name is a
  link to its workspace, and a client never parses text. `name` is unset on this
  arm.
- A send to one workspace keeps the `peer_session` arm.
