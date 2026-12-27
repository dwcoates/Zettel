---
name: zettel-extract-service
description: 'Load BEFORE moving any part of the Zettel daemon into an auxiliary service of its own, before choosing which daemon code to extract, and before designing a service''s protos, its database access or its calls back into the daemon. Holds why services are extracted, which code qualifies, the procedure, and points at the codebase contracts every service keeps.'
---

# Extract a service from the daemon (Zettel)

## Why services are extracted

- The daemon is the program that changes, builds and deploys often. An auxiliary service is meant to rebuild and redeploy rarely, because its API and its code rarely change.
- Each extraction makes the daemon smaller, so daemon builds, deploys and test runs get faster, and a deploy restarts less.
- A service keeps running across a daemon restart or deploy (the persistent-wifi failover keeps working while the daemon redeploys), and a fault in the service's code never takes the daemon down.
- The end goal is hot reloads that are fast and that the user does not notice, and test runs that cover only the code that changed.
- So everything below serves one property: a change to the daemon, to a frontend, or to a core proto never makes a service rebuild, retest or redeploy.

## Which code qualifies

- It talks to the rest of the daemon very little: few importers, few daemon imports, no database transaction shared with daemon code.
- Its code and its API rarely change.
- Its work does not depend on shims or agent turns. The merge queue is the counterexample: its merge workspaces and fix rounds are agent turns, so it stays in the daemon as an in-process module with a small API.
- Measure, never guess:
  - Rank packages by importers and imports with `go list` over `daemon`.
  - Read each candidate's package doc.
  - List the tables it reads and writes.
  - `go list -deps ./internal/<pkg> | grep src/proto/` shows which proto packages a candidate already pulls in, which is the work the extraction must undo.
- Group related mechanisms into one service rather than one service each:
  - One Resource Manager for the process collectors, the storage sweep and the worktree reaper.
  - One Watcher for every watcher of an outside system (Slack threads, pull requests, the Slack emoji initiator).

## The contracts every service keeps

Each is stated in an AGENTS.md. This skill names them and points there.

- Frontends (Emacs, the webapp, the launcher) connect only to the daemon, never to a service: `AGENTS.md`, section "Frontends connect only to the daemon; auxiliary services sit behind it".
- Each service has its own isolated proto package, which holds both directions, and never imports a core package: `src/proto/AGENTS.md`, section "An auxiliary service's protos are its own, and import no core package".
- A service's Go dependency closure, its database access, its calls into the daemon, its socket and its recovery: `src/services/AGENTS.md`, section "An auxiliary service is isolated from the daemon".
- Passthrough: for a feature a service owns, the daemon holds no business logic. It exposes the public API in the core protos, translates each message one to one into the service's own respelled messages, and forwards it. The mirrored messages are intentional and are never consolidation candidates for the DRY rule.

## The procedure

1. Inventory: the packages that move, their importers, their daemon imports, the tables they read and write, the API verbs that reach them, and their timeouts.
2. Write the design in `docs/design/protobuf-design/<service>.md`: the service's own API, the host API the daemon serves to it, the public verbs the daemon passes through, the tables it reads or owns, and how it recovers at boot.
3. Land the protos through `/create-or-update-protobufs`, in the service's own package.
4. Move the code into `src/services/<service>/`, a Go module of its own, with its packages under its `internal/`. What it shares with the daemon or another service goes in `src/shared/`. Remove every core proto import from the moved code, rewriting it against the service's own messages. The daemon keeps only the passthrough and its translation.
5. Wire the service the way the persistent-wifi service is wired:
   - its flag contract in `src/services/AGENTS.md`
   - its install requirement in `requirements.json` (through `/zettel-install`'s rule that the manifests change with what a machine needs)
   - its own deploy stamp in `tools/lib/lib-deploy-stamp.sh`
   - its build in `tools/build/build-frontend.sh`
   - the readiness report
   - its logs through the daemon's logging helper
   - its metrics
6. Test: a unit test per translation in the daemon, the service's boot recovery seeded from its own state, and the isolation check passing for the service's closure.
7. Land through `/zettel-merge-queue`, and record anything the first deploy needed in `docs/operations/LEAD-NOTES.md`.
8. Update the daemon refactor plan, `docs/investigations/2026-11-26-daemon-refactor-plan.md`, to say the service landed.

## Worked example

- The persistent-wifi service is the example of the wiring in step 5:
  - `src/services/wifi`
  - `src/services/wifi/internal/persistentwifi`
  - `src/daemon/internal/wifirpc` (the daemon's client) and `src/services/wifi/internal/wifirpc` (the server)
  - the record in `docs/design/protobuf-design/persistent-wifi.md` section 15
  - `src/services/wifi/AGENTS.md`
- Its closure still imports `zettel.v1` through `src/services/wifi/internal/persistentwifi` and `src/services/wifi/internal/wifirpc`, which breaks the proto contract. That is being fixed, so copy its wiring and not that import.
- The chess board service is the example whose closure is clean (it imports only its own `chessboard.v1`), and the example of a service with a change watch: `src/services/chessboard`, `src/services/chessboard/internal/chessboard`, the daemon's passthrough `src/daemon/internal/chessboardrpc`, and the record `docs/design/protobuf-design/chessboard.md`. What every service's command shares is `src/shared/servicemain` (listener, build report, metrics logging) and `src/shared/h2cserver` (the Connect server over h2c with its drain); a harness starts each over a socket it hands over through `startServiceOnSocket` (`src/daemon/integration/harness/serviceonsocket.go`).
