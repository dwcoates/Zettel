# The chess board service (`src/services/chessboard`)

The daemon reaches this service over its socket and never links its code. Paths are from the repository root. What every auxiliary service keeps is `src/services/AGENTS.md`, and what the daemon and the services share is `src/shared/`.

## The chess boards are their own service (`src/services/chessboard`, `src/services/chessboard/internal/chessboard`, `src/daemon/internal/chessboardrpc`)

- THE DAEMON DOES NOT RUN THE CHESS BOARDS. Finding the explanation-engine
  checkout, building the widget and `cee-webapp` from it, starting `cee-webapp`
  through `gns cee debug webapp`, and asking it for a board's widget data and a
  square's answer run in the chess board service, `com.zettel.chessboard`
  (`src/services/AGENTS.md`), a Go module of its own, so a daemon restart or
  deploy never rebuilds the widget or stops `cee-webapp`, and a fault in the
  board code never takes the daemon down. `docs/design/protobuf-design/chessboard.md`
  is the record.
- ITS CLOSURE IS ITS OWN. `go list -deps ./cmd/zettel-chessboard | grep src/proto/`
  names `chessboard/v1` and its Connect package and nothing else; its deploy stamp
  is that closure (`tools/lib/lib-deploy-stamp.sh`). `src/services/chessboard/internal/chessboard` must never
  import `frontend.v1`, `conversation.v1` or any core package.
- THE DAEMON IS A PASSTHROUGH (`src/daemon/internal/chessboardrpc`). It translates each
  `chessboard.v1.BoardState` one to one into `frontend.v1.FeedChessBoard`, composes
  the heading, mints and reads the square token a frontend echoes back, relays
  `InspectChessBoardSquare` to `ChessBoard.InspectSquare`, and serves the widget
  bundle's `/chess-widget/` route by reading each file from the service
  (`ReadBundleFile`), so the daemon shares no directory with it. The translation
  messages mirror the service's on purpose.
- A BOARD THE SERVICE DID NOT SERVE ON THE CONNECTION THE DAEMON HOLDS IS NEVER
  SHOWN. The daemon caches the latest state of each drawn board. When the change
  watch ends, every drawn board is recorded unavailable ("the service is
  unreachable"); when the reopened watch sends `opened`, each is asked for again
  (`GetBoard`). The asks follow `opened`, so no change falls between an ask and the
  watch. A watch that ends before it opened ends the follow with an error, since
  reopening it at once would only spin. The loop dials only once the boot's
  standalone step, which ensures the service's socket holder, has returned
  (`afterGate` in `src/daemon/cmd/zettel`). The boot never waits on the service.
- THE SERVICE'S BOOT RECOVERY is `chessboard.Boards.RecoverBuilt`: it serves the
  widget build the checkout already holds under its current stamp, so a bundle URL
  drawn before a restart resolves before any board does. Boards themselves hold no
  durable state; the daemon's re-ask rebuilds them.
- The bounds on the daemon's asks (`chessboardrpc.DefaultAskBound`, `BundleBound`)
  are not yet measured on a live deploy: each call records its `took_ms`, and the
  bounds are re-sized from those records.
