# The login service (`src/services/login`)

The daemon reaches this service over its socket and never links its code. Paths are from the repository root. What every auxiliary service keeps is `src/services/AGENTS.md`, and what the daemon and the services share is `src/shared/`.

## The login terminal is its own service (`src/services/login`, `src/services/login/internal/loginpty`, `src/services/login/internal/loginrpc`, `src/daemon/internal/loginroute`, `src/daemon/internal/loginrpc`)

- THE DAEMON DOES NOT RUN THE LOGIN PTY. The vendor's login terminal per account
  root (the pty, its scrollback and its viewers) runs in the Login service,
  `com.zettel.login` (`src/services/AGENTS.md`), a Go module of its own, so a
  daemon restart or deploy never ends a login in progress and a change to the
  daemon never rebuilds the service. `docs/design/protobuf-design/login.md` is the
  record.
- THE DAEMON IS A PASSTHROUGH. `loginroute.Router` routes a workspace to its
  account root (the account resolver), and `src/daemon/internal/server/login.go`
  translates `OpenLogin`, `SendLoginInput`, `CloseLogin` and `WatchLoginTerminal`
  one to one into `login.v1` calls (`loginrpc.Client`). It holds no login logic,
  and the mirrored messages are never a consolidation candidate.
- THE SERVICE'S CLOSURE REACHES NO CORE PROTO: `go list -deps ./cmd/zettel-login | grep src/proto/`
  shows `login.v1` alone. `src/services/login/internal/loginpty`, `src/services/login/internal/loginrpc` and every
  package they import stay free of core protos; a core proto in that closure
  rebuilds the service with every daemon change.
- THE DAEMON FOLLOWS THE FLOWS; THE SERVICE NEVER CALLS IT. `loginrpc.Client.FollowFlows`
  (the `login_flows` background loop, after the boot's standalone step) tells
  `zettelsession.LoginWatch` each account root's opening and ending, from a
  standing the service begins every connection with, so a flow lost with a
  restarted service is told as ended. No event id or journal exists because no
  event is lost.
- A SERVICE THAT IS DOWN IS RECORDED, NEVER COVERED. `loginrpc.Client` records a
  call it could not complete once, at ERROR, and answers it unavailable.
