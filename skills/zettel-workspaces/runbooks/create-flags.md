# Creating a workspace: the remaining flags

- `-originator emoji-ack|user-or-workspace` states who is creating the
  workspace, which decides the kind of workspace it is (`lifecycle-stages.md`). The default is `user-or-workspace`. `emoji-ack` is only for
  the daemon's Slack reaction initiator (an `announced` binding,
  `slack bind`), and requires `-slack-thread URL`.
  - `-slack-subscribe listen|respond|interact` (only beside `-slack-thread`)
    subscribes the new workspace to that thread at creation; a subscription
    Slack refuses fails the create (`slack-threads.md`).
  - The daemon never infers the kind: `-slack-thread` alone does not make a
    workspace emoji-ack. It records the thread and stores it as a reference
    link labelled "Originating Slack thread".
- **CRITICAL: every create you ask for names exactly one of `-one-shot` and
  `-stays-open REASON`**, whatever it lands into and with or without a prompt.
  Which one the work calls for is the metaprompt's "One task is done and landed
  by the one workspace that does it".
  - `-one-shot -prompt TEXT` makes a workspace that finishes its commission
    unattended and then runs `workspace finished here`, as the daemon's
    completion directive tells it.
  - `-stays-open REASON` makes one that stays open: `-prompt` is then its
    opening prompt, and REASON says what makes the work open-ended or what it
    coordinates. The create's log record keeps it.
  - A create naming neither, or an empty reason, is refused
    `stays_open_unstated` and makes nothing. Both together are a usage error.
  - A create the user asks for (`-as-user`) and an `emoji-ack` one owe no
    reason.
- **CRITICAL: Separate work ALWAYS starts in a created workspace.** Never cut a
  worktree or a branch by hand for it (`git worktree add`, `git checkout -b`,
  `git switch -c`): a hand-cut worktree is one no workspace owns and nothing
  cleans up.
- A create is SYNTHESIS, not investigation. Write what the new workspace must
  do and put the investigation into its prompt: run no tests, crawl no
  threads and read nothing large first. At most one shallow lookup to name
  the work.
- A process-style ask ("one per failing test") is one workspace that stays
  open to coordinate (`-stays-open`), whose prompt does the enumerating and
  creates a one-shot for each piece.
- Omit `-name` and the daemon names the workspace from its prompt, in either
  form (standard or `-one-shot`). A name you
  give follows the naming rule in `harness/prompts/workspace-name-rule.md`, the one
  text every brief that asks for a workspace name splices in: at most four
  words and forty characters, lowercase and hyphenated, naming the SUBJECT,
  with no prefix or suffix of your own.
- Give `-priority`, `-model` or `-effort` only when the user named one (or a
  brief you work under does). `-effort LEVEL` puts the first turn at that
  level; its levels and refusals: `topbar-settings`.
- `-backlogged` creates the workspace BORN BACKLOGGED: its row is inserted in the backlog, so
  no sidebar draws it even for an instant. Use it for a workspace nobody is
  meant to open, such as an intake that works out a request and hands it on.
  `workspace set -backlogged` after the create leaves a window in which the
  workspace is drawn, so a create that wants none uses `-backlogged`.

- `-pre-deploy-prompt TEXT`, `-pre-deploy-script PATH:SECONDS`,
  `-post-deploy-prompt TEXT` and `-post-deploy-script PATH:SECONDS` (each
  repeatable, kept in order) REPLACE the repository's hooks of that stage for
  every deploy of the workspace; a stage given none runs the repository's.
  Give them only when the user asked for that workspace's deploys to differ.
- A dispatched task never carries code: its prompt is a prescription, which the
  new workspace implements. Uncommitted edits are handed over only when the
  work itself moves (`reorganize`) or the user asks. To hand them over, snapshot them with
  `SHA=$(git stash create "<what>")` (which touches neither the working tree
  nor the shared stash stack) and open its prompt with "First, run
  `git stash apply <SHA>`". Always the SHA, never `stash@{N}`, and `apply`,
  never `pop`. Store or tag the SHA if the gap will be long, since `git gc`
  may prune it.
- Afterwards, tell the user each workspace's name and what it was asked to do.
- The workspaces a new one derives from (its parent, and the one it forks) are
  told when it is created, when it lands and when it finishes without landing.
  Nothing needs to be relayed by hand.
- Usage: `zettel workspace create -repository here|DIR -relationship
  child|peer [-parent WS] [-lands-into WS|main] [-origin-master]
  [-source-branch BRANCH] -context fresh|fork|subagent|transcript [-fork WS]
  [-subagent ID] [-transcript PATH] [-one-shot [-close-after WS] [-cleanup-source-worktree]
  [-compact-requester-after] [-profile-gate] | -stays-open REASON] ...`.
- `-context subagent -subagent AGENT_ID` forks the context of the session that
  spawned that subagent. It is REFUSED for now, loudly (the shim cannot yet
  fork a subagent's own transcript); an unknown subagent is refused
  `unknown_subagent`. Use `-context fork -fork WS` or `fresh` instead.
- `-context transcript -transcript PATH` forks a transcript file whose
  workspace is gone (`create-context-fork`).
- `name_reserved` means a name another create in flight is claiming.
- Cutting from an existing branch, and what a one-shot's landing does besides
  landing: `create-landing-effects`.
