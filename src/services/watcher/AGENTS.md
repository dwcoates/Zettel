# The Watcher service (`src/services/watcher`)

The daemon reaches this service over its socket and never links its code. Paths are from the repository root. What every auxiliary service keeps is `src/services/AGENTS.md`, and what the daemon and the services share is `src/shared/`.

## The Watcher is its own service (`src/services/watcher`, `src/daemon/internal/watcherpass`, `src/daemon/internal/watcherrpc`)

- THE DAEMON WATCHES NO OUTSIDE SYSTEM. Pull requests, GitHub merge queues and
  workflow runs (`src/services/watcher/internal/prwatch`) and Slack threads with the reaction
  initiator (`src/services/watcher/internal/slackwatch`) run in the Watcher service,
  `com.zettel.watcher` (`src/services/AGENTS.md`), a Go module of its own
  that this binary does not link. `docs/design/protobuf-design/watcher.md` is the
  record.
- THE DAEMON IS THE PASSTHROUGH. Each agent API verb the Watcher owns is
  validated and resolved here (a workspace's id and life, a `#<number>`, a
  repository's origin), refused here when only the daemon can judge it, and
  passed to the Watcher through `watcherpass.Client`; the answer is the
  Watcher's, translated one to one (`watcherapi.Translate`, held field for
  field by its descriptor-parity test) with every ref given its dir. A
  Watcher that does not answer is recorded once at ERROR there and answered
  `Unavailable`, never covered.
- THE WATCHER REACHES WORKSPACES ONLY THROUGH THE HOST SERVICE
  (`watcher.v1.WatcherHost`, `watcherpass.Host`, mounted on this daemon's own
  listener): notices, supersedes, ended pull requests, intakes, link
  redraws, deployments, comment banners and gate-check parsing. Every
  state-changing call carries the Watcher's request id, which the daemon
  stores in the same transaction as what it made (`service_requests`), so a
  repeated request answers what the first made.
- WHAT IS ABOUT THE DAEMON'S OWN WORKSPACES STAYS IN `wsm`: a workspace's life
  (`workspaces.life`, raised at reopen), a pull request's owner
  (`pull_request_owners`, written in the link's transaction), and the views
  that read the Watcher's file through a read-only attach of each
  connection (`wsm/watcherservice.go`). A link's store wakes the Watcher
  (`ReconcileFollows`), which derives the owned and followed-workspace
  follows from those tables; a lost wake delays a follow by one tick.
