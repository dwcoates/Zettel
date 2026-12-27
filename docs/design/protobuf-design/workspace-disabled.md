# Disabling a workspace

The owner wants to keep a workspace from incurring any token cost in an
exceptional situation: disabled, it accepts no prompt of any kind, from a
person, an agent or the daemon's own automation, and its feed says so.

## Core design principles

- Disabling is entirely the daemon's. No client enforces it, and a client that
  knows nothing of it is refused like any other.
  - It implies one durable fact on the workspace, and refusals at the daemon's
    two doors: a prompt's submission and a session's start.
  - It does not claim a new sidebar or topbar state; only the feed shows it.

## Landed changes

- `SetWorkspaceDisabled` (its own endpoint file), a oneof of the state asked
  for, idempotent both ways.
  - Why one rpc: the two commands write one fact and refuse alike.
  - Consequence: disabling ends a running turn and its detached work. Letting
    the turn finish would keep spending, which is what the owner rules out.
- `SubmitPromptError` gains `workspace_disabled`.
  - Consequence: every exhaustive reader of the arms gains a case (the CLI's
    sentences, the composer in `src/webapp/src/composer/composer.ts`, and
    `src/emacs/lisp/wire-verbs.el` with `src/emacs/lisp/input.el`).
- `FeedRow` gains `workspace_disabled`, a row of resolver memory drawn from the
  workspace's record, so a daemon that boots draws it again.
- `WorkspaceStatus` gains `disabled`, so an agent about to prompt a workspace
  can read it.
- `AnswerColdGateError` and `PassColdGateError` gain `workspace_disabled`.
  - Why: a gate's answer re-opens the session and settles the prompts held at
    it, so it is refused before anything of the gate is spent.
