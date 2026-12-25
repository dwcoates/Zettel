# The editor across a handover

Written 2026-12-23. Built with this document.

## The gap

Every daemon of a handover serves one shared address, and only the daemon that
holds the boot claim accepts on it. The successor takes the claim when the
transfer pass ends (the yield); the outgoing daemon goes on serving the
workspaces still busy with it, for as long as they are busy.

Emacs's one `WatchDaemon` stream stayed on the outgoing daemon until that
daemon exited, because the stand-down named the address Emacs already stood on
(`elisp.link.successor-is-primary`) and nothing was dialed. Every other call
Emacs made reached the successor, which knew no Emacs:

- it refused 581 of 581 recency reaches between 21:48:28 and 22:28 EST on
  2026-12-23 ("no Emacs WatchDaemon stream stands");
- the Resource Manager asked it for Emacs's process and got none, so every
  `emacs` and `webkit_*` gauge read 0.

## The design

**The invariant: every live daemon that serves workspaces knows the editor,
and Emacs is told each event once.**

- Emacs holds one `WatchDaemon` stream, with the daemon that accepts on the
  shared address. That daemon is the holder.
- The holder stands the editor on every other live daemon by `RelayEditor`: its
  boot elders and its own joining successor (`internal/daemonpeers`). There the
  editor's focus, recency reach and process stand as if Emacs had connected,
  and what that daemon has for Emacs crosses back to the holder.
- The successor is relayed the editor before the handover is announced, so it
  knows Emacs before the first workspace moves. `RelayEditors` waits until each
  daemon has stood the editor or never will, for at most `editorStandBound`
  (five times `daemonpeers.CallBound`, 1.05s). Past the bound it records an
  ERROR and the handover goes on; the relay stays open and stands the editor
  when that daemon answers.
- A daemon that says it has no editor (`no_editor`, `no_emacs_stream`) is stood
  it again, unless a relay to it is already opening.
- What waits for a slow Emacs is queued without a limit, so none of it is
  dropped while its stream stands. What is still queued when a stream breaks is
  lost with it.
- At the yield the outgoing daemon pushes `successor_accepting`
  (`MoveEditorsToSuccessor`). Emacs dials the shared address with its first
  stream still standing. The successor accepts it, becomes the holder, and
  relays the editor back to the outgoing daemon, which ends the first stream.

From the announcement on, no step of the handover takes the editor from a live
daemon: the relay stands before the yield, and each later step adds a stream
before it ends one. A daemon that did not stand the editor within the bound has
none until it answers (Limits).

### Two streams of one Emacs on one daemon

A stream gives way when its holder is one of the standing stream's holder's
elders, and supersedes it otherwise. Two streams of one holder are ordered by
the number it gave them (`EditorHolder.stream`), the higher being current. Emacs's stream moves only from an older
daemon to a newer one, so the newer holder's stream is the current one,
whichever arrived last. A superseded stream takes no new push, writes what it
was owed, ends as planned, and its unanswered evaluations are taken over by the
stream that replaced it.

### Who tells Emacs what during a handover

| On `WatchDaemon` | Told by |
| --- | --- |
| `evaluate`, `select_requested`, `notification_clicked`, `new_thread_requested`, `add_repository_requested`, `project_created`, `mutation_progress` | The daemon it happened on, onto the one stream the editor stands there by: Emacs's own, or the relay to the holder |
| `shutdown_announced`, `drain_scheduled`, `drain_cancelled`, `successor_accepting`, `ending` | Each daemon about itself, on Emacs's own stream only, never across a relay |
| `faults_standing`, `persistent_wifi`, `reload_webhost`, `elisp_current`, `reload_elisp` | The holder. The successor states them when Emacs dials it. A fault is one Emacs echoes once by its id |
| What Emacs reports: focus | The accepting daemon takes it and tells every other live daemon (`RelayEditorFocus`). A gain claims the newest banner any of them holds, unless the user chose a workspace on one of them since |
| What Emacs reports: recency reach | The accepting daemon takes it and tells every other live daemon, so whichever draws the sidebar next has it. A daemon stood the editor later is told the last reach |
| Emacs's process, and its pages' processes | The accepting daemon, asked by the Resource Manager; it merges the pages every live daemon was told of |

### When something dies or starts in the middle

- **The successor dies before the yield.** Its relay breaks. Emacs's stream is
  still the outgoing daemon's, which keeps serving.
- **The successor dies after the yield, before Emacs's dial is accepted.** The
  old link stands. The dial waits in the socket holder's backlog, or is
  refused. The link watches over it (`zettel-workspace-link--successor-tick`):
  while a daemon holds the boot claim it dials that daemon; with the claim free
  no daemon accepts, so the link goes down and the reconnect loop starts one,
  as after any daemon's death.
- **The successor dies after it accepted.** The same watch, or, when the first
  stream had already ended, the ordinary link-down.
- **The daemon started then** reads the outgoing daemon as its elder, and
  relays Emacs to it.
- **Emacs starts or reconnects before the yield.** It reaches the outgoing
  daemon, which relays it to the successor.
- **Emacs starts or reconnects after the yield.** It reaches the successor,
  which relays it to the outgoing daemon. One that reached the outgoing daemon
  just before the yield is told `successor_accepting` as it attaches.
- **Three daemons.** The newest holder's relay supersedes the middle one's on
  the oldest. A successor that yields before Emacs promoted it is dialed over
  once it is promoted.
- **The claim is free for an instant** between the outgoing daemon's yield and
  the successor's take. The watch first looks five seconds after the yield. A
  look that did land there costs one reconnect: the daemon it would start loses
  the claim and exits.

### Workspaces still on the outgoing daemon

A workspace's host stream follows its workspace, not the promotion. Emacs's
planned promotion leaves the streams of workspaces the outgoing daemon still
serves where they stand (`zettel-workspace-link-keep-streams`,
`zettel-workspace-connect-split`), and nothing is registered again. When such a
workspace is handed over, its adopt is answered on the primary, so its stream
moves at once, unless the primary is itself handing over by then: the move then
waits for that promotion (`zettel-workspace-link-handing-over-p`).

- **A stream opened on the old connection after the yield** already stands on
  the successor, since the address is the successor's. The promotion moves it
  onto the successor's own connection and does not keep it as the outgoing
  daemon's (`zettel-workspace-host--rehome-streams`).
- **The link goes down because the successor is gone, and the outgoing daemon
  still serves.** Its workspaces' streams are kept
  (`zettel-workspace-link-down-still-served`).
- **A workspace is handed over while no link is up.** Its adopt is owed, and the
  next link sends it (`zettel-workspace-host--adopt-on-primary`).
- **Every other promotion or loss** keeps no stream. A broken stream does not
  prove its daemon is gone, but nothing says that daemon still serves, so each
  workspace is registered again and the accepting daemon forwards it to
  whichever daemon serves it.

A workspace whose stream did not survive the promotion, and every workspace of
an Emacs that starts after the yield, is registered through the shared address.
The successor admits a workspace a live elder serves without claiming it, and
forwards its stream and calls there. A serving row whose daemon no longer runs
names nobody to forward to: the accepting daemon answers the call itself,
`not_yet_adopted` until it adopts the workspace.

### A call that names a workspace another daemon serves

A call goes to the daemon serving the workspace it acts on
(`servedWorkspaceID`). A workspace a call only names is read from the registry,
which every daemon shares, and is never refused for being served elsewhere. The
rule and the test that holds every request to it are in `daemon/AGENTS.md`,
"A handover transfers only to a successor proven serving".

## Rejected

- **The outgoing daemon hands the stream over at the yield** (it ends it, Emacs
  redials). The editor is gone from both daemons between the end and the new
  accept, and from the outgoing one for good, though it still serves
  workspaces. The gap is short, not impossible.
- **Emacs opens a second daemon-wide stream at the yield.** The successor
  cannot be reached before the yield, since the address is still the outgoing
  daemon's. An Emacs that starts after it cannot reach the outgoing daemon at
  all. Both streams state the same standing facts, which Emacs would have to
  tell apart.

## Limits

- The first deploy onto this build hands over from a daemon that knows neither
  call, so Emacs moves as it did before, at that daemon's exit. An Emacs that
  connects to the successor while that older build still runs stands on the
  successor alone; the successor records at INFO that the older build has no
  relay.
- A daemon that has not stood the editor within the bound has no editor until it
  answers, and the handover does not wait for it.
- A relay that ends unplanned is an ERROR (`daemon.server.relay_editor`). That
  daemon has no editor until the next focus or reach Emacs reports, or Emacs's
  next stream, opens the relay again.
- An evaluation queued for an Emacs that is stopped, not gone, runs when that
  Emacs resumes, though its asker has given up by then.
- A kept workspace is not walked by a link coming up, so its page and stream
  stay as they were until its daemon hands it over or ends.
