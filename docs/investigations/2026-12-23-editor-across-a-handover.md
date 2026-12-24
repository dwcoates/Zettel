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
- The successor is relayed the editor before the handover is announced
  (`RelayEditors`), so it knows Emacs before the first workspace moves.
- At the yield the outgoing daemon pushes `successor_accepting`
  (`MoveEditorsToSuccessor`). Emacs dials the shared address with its first
  stream still standing. The successor accepts it, becomes the holder, and
  relays the editor back to the outgoing daemon, which ends the first stream.

There is no moment when a live daemon lacks the editor: the relay stands before
the yield, and each later step adds a stream before it ends one.

### Two streams of one Emacs on one daemon

A stream gives way when its holder is one of the standing stream's holder's
elders, and supersedes it otherwise. Emacs's stream moves only from an older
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
| What Emacs reports: recency reach | The accepting daemon, which draws the sidebar |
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

Emacs's promotion closes the old connection while workspaces are still served
there. Each is registered again through the shared address. The successor
admits a workspace a live elder serves without claiming it and forwards its
stream and calls there. When such a workspace is handed over later, its adopt
is answered on the primary, which no promotion will close, so its stream moves
at once (`zettel-workspace-link-handing-over-p`).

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
  call, so Emacs follows as it did before, at that daemon's exit. The successor
  records the refused relay at ERROR.
- No fallback hides a broken relay: a relay that ends unplanned is an ERROR
  (`daemon.server.relay_editor`), and that daemon has no editor until Emacs's
  next stream.
