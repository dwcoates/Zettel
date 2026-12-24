# Disabling and enabling a workspace

- **CRITICAL: `workspace disable` and `workspace enable` run ONLY when the user
  asked for them.** Disabling ends the running turn and its detached work, and
  enabling lets the workspace spend tokens again.
- `workspace disable WS...` keeps each named workspace from spending any token.
  - It accepts no prompt from a person, an agent or the daemon's own automation
    (compactions, merge handbacks, notices), refused `workspace_disabled`.
  - It runs no session: the running one is ended, and there are no keep-alives.
  - Prompts already held stay held. Its feed says it is disabled.
  - Its merge keeps its place in line and is skipped until it is enabled; one
    being worked on goes back to its place and runs again from its start.
  - It survives restarts, and stands until it is enabled.
- `workspace enable WS...` turns each back on. Held prompts are then delivered;
  a workspace with none starts nothing until its next prompt.
- Every name is resolved before anything is asked, so an unknown one changes
  nothing. Asking again is harmless, and finishes a disable that failed part
  way.
- `workspace status WS` shows `disabled`.
- Never enable a workspace to get a prompt through to it: tell the user it is
  disabled.
