# Creating a workspace: a source branch, landing effects, and a landing child

- `-source-branch BRANCH` cuts the new workspace a NEW branch
  (`git worktree add -b`) at BRANCH's tip as it stands at create time. BRANCH
  is untouched. An unknown branch is refused `unknown_source_branch`.
- One-shot landing effects, each only with `-one-shot`:
  - `-close-after WS` finishes WS once the one-shot lands. Refused
    `unknown_close_after` when WS is not open, is another repository's, or is
    the requester.
  - `-cleanup-source-worktree` removes the worktree that had the source branch
    checked out once the one-shot lands; never the main worktree or a
    registered workspace's. Only with `-source-branch`.
  - `-compact-requester-after` sends the requesting workspace `/compact` right
    after the landing's notice. Needs a workspace requester.
  - `-profile-gate` profiles the one-shot's merge test gate.
- **A LANDING CHILD rescues a branch no workspace can land by finishing**, or
  lands one the user asks for, and is for nothing else (`/zettel-merge-queue`,
  step 0, which also says whose context WS it forks):
  `workspace create -repository here -relationship child -parent here
  -lands-into main -source-branch BRANCH -context fork -fork WS -one-shot
  -prompt TEXT`. Its landing reaches the parent as ONE line. Children are
  never hidden: the parent sees each child as a bubble in its feed (name
  clickable, summary, a status-colored border while open), its open children
  in the footer children panel, and its merged or finished children in the
  topbar summary's click menu.
