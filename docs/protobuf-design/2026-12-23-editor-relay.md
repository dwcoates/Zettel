# The editor relay between daemons

The behavior is `docs/investigations/2026-12-23-editor-across-a-handover.md`.
This records the contract's decisions.

## Assumptions (autonomous design)

- Only one daemon accepts on the shared address at a time, and each has a
  private loopback address other daemons can read. Evidence tier: existing code
  (`internal/daemonaddr`, `internal/sockethold`).
- Emacs's stream moves only from an older daemon to a newer one, since only a
  successor ever takes the address. Evidence tier: existing code
  (`internal/rollout/handover.go`).

## Landed changes

### `zettel.v1.RelayEditor`

- What: a stream one daemon opens on another, standing an Emacs there. The
  request states the editor, its focus, its process and the daemon holding its
  own stream with that daemon's elders. The answer is `attached`, then every
  event for that Emacs, then `ending`.
- Why: a stream's life is the editor's standing, so a holder that dies takes
  the editor with it and nothing has to be cleaned up.
- Why the elders ride the request: which of two streams is current is then read
  from the two requests alone, whatever order they arrive in.
- `EditorHolder.stream` numbers a holder's own streams, so two relays of one
  holder that cross are ordered too, whatever order they arrive in.
- Rejected: reusing `WatchDaemon` with a "relayed" client arm. Most of its arms
  are a daemon's statements about itself, which must never cross. The relay
  names only the arms that do.
- Consequence: a new event for Emacs is added to `WatchDaemonResponse` and to
  `RelayEditorResponse` both.

### `zettel.v1.RelayEditorFocus`

- What: a unary call moving the focus of an editor another daemon relayed here.
  A gain answers the newest banner held here and when the user last chose a
  workspace here.
- Why: one return to Emacs must steer to one banner, the newest of all daemons.
- `no_editor` is an answer, not a fault: the relay that stands the editor there
  carries the focus itself.

### `zettel.v1.ReportRecencyReach`

- What: comments only. The accepting daemon sends each report on to every other
  live daemon by this same call, marked as forwarded, and a marked report is
  sent on to nobody.
- Rejected: a call of its own, or a field on the relay. The report means the
  same wherever it is taken, and a stream's request cannot change once sent.

### `zettel.v1.WatchDaemonResponse.successor_accepting`

- What: an empty arm pushed at the yield.
- Why: `shutdown_announced` comes before the yield, when a dial would still
  reach the outgoing daemon.
- Rejected: an address on it. There is one, and Emacs stands on it.

### `resourcemanager.v1.HostProcessesResponse`

- What: comments only. `emacs_standing` is true of an Emacs relayed there too,
  and `page_processes` holds the pages every live daemon was told of.
