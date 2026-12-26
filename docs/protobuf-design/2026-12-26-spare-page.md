# The spare page, and a footer panel the daemon keeps

Emacs keeps one workspace page loaded ahead and tied to no workspace, for the
next first switch to take (`docs/optimization/SPARE-PAGE.md`). Such a page
stands at a host name of its own, so what a workspace's page kept in its own
storage had to move to the daemon first.

Designed autonomously, on the owner's instruction (2026-12-26). Everything here
is additive.

## Landed changes

### `frontend.v1.FooterPanel`

- What changed: a message whose arm names one panel of the footer's expanded
  section: tokens, agents, tasks, shells, monitors, crons, children or
  subscriptions.
- Why: the page tells the choice and is told it back, so both sides need one
  name for a panel.
- Consequences: a new panel is a new arm, and the page's own list of panels is
  held to the arms by its types.
- Rejected: a string, which the daemon would store unread, and an arm of
  `frontend.v1.FooterExpandedFocus`, which says what a launch brought into view
  and carries that thing's identity.

### `zettel.v1.WebWorkspacePageAgent.footer_panel`

- What changed: a page adopting its workspace is told what stands: `never_told`,
  `closed` or `open`. Unset is a daemon from before the field.
- Why it comes with the adoption: the page mounts its footer after it, so the
  footer's first drawing is already right and nothing is redrawn.
- Why `never_told` is an arm: without it the first load after the deploy would
  draw a section closed that the reader had left open. A page at its
  workspace's own address then goes on with the choice in its storage, and
  tells it once.
- Rejected: a field of the footer's own push. A push already on its way could
  undo a click, or the page would have to ignore every push but the first.

### `zettel.v1.SetFooterPanel`

- What changed: a call that tells the workspace's choice, `closed` or `open`.
- Why: the page draws a click at once, and the daemon only remembers it.
- Consequences: the page sends one call at a time and, after it, the newest
  choice, so the daemon ends on the reader's last word. The choice is stored on
  the workspace's record and outlives a restart.

### `zettel.v1.HostWorkspace.spare_page_allowed`

- What changed: Emacs is told which workspaces a spare page may become. It is
  set once the workspace's panel was told.
- Why: only the page at the workspace's own address can read what an earlier
  build stored there. Until it has told that, the workspace's page is loaded
  there, and no spare can draw a choice it does not know.
- Consequences: no case is left in which a footer opens closed for a choice that
  was never told. A thread's page has no footer, tells none, and always loads
  its own page. A daemon without the field allows none, so a new Emacs makes no
  spare for it.
- Rejected: letting a spare draw a never-told footer closed, which the reader
  would see.

### `zettel.v1.AdmitSparePage`

- What changed: Emacs asks right before it makes a spare: `admitted`, or
  `memory_short` with the kernel's pressure level.
- Why: the daemon already reads the host's memory pressure, and Emacs has no way
  to.
- Rejected: a pushed standing fact. Emacs needs it at one moment, and a push
  would be read for nothing at every other.

### `zettel.v1.WatchPageRequest.spare_page`

- What changed: a waiting spare holds a page stream that says so and subscribes
  nothing.
- Why: the daemon counts it (`zettel_spare_pages`) apart from the workspaces'
  pages, whose counts keep their meaning, and the spare learns from its end that
  its daemon is gone. Its first frame names the served build, so a spare of
  another build is never used.

### `REPORTED_LATENCY_KIND_SWITCH_FIRST_SPARE`

- What changed: a first switch that took the spare is reported under this kind
  as well as `SWITCH_FIRST`.
- Why: `switch_first` goes on meaning every first switch, and the two together
  say what the spare is worth.

## Old and new parts side by side

- An old page and a new daemon: the page ignores `footer_panel`, keeps its choice
  in its storage and never tells it, so its workspace is allowed no spare.
- A new page and an old daemon: `footer_panel` is unset, so the page keeps its
  choice in its storage as before, and calls nothing the daemon lacks.
- An old Emacs and a new daemon: Emacs takes no push of a daemon whose elisp is
  newer than its own (`WatchDaemon.elisp_current`), so it reloads first and never
  meets the field.
- A new Emacs and an old daemon: `spare_page_allowed` is never set, so
  `AdmitSparePage` is never called and every page loads as before.
