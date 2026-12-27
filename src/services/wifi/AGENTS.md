# The persistent-wifi service (`src/services/wifi`)

The daemon reaches this service over its socket and never links its code. Paths are from the repository root. What every auxiliary service keeps is `src/services/AGENTS.md`, and what the daemon and the services share is `src/shared/`.

## Persistent wifi is its own service (`src/services/wifi`, `src/services/wifi/internal/persistentwifi`, `src/services/wifi/internal/wifirpc`, `src/daemon/internal/wifirpc`)

- THE DAEMON DOES NOT RUN PERSISTENT WIFI. The lid and power-source watchers, the
  `pmset` settings, the display sleep, the application freeze
  (`src/services/wifi/internal/appfreeze`, with its thaw guard) and the Wi-Fi failover run in the
  persistent-wifi service, `com.zettel.persistent-wifi` (`src/services/AGENTS.md`),
  a Go module of its own, so a daemon restart or deploy never stops the
  failover and a fault in the Wi-Fi code never takes the daemon down.
  `docs/design/protobuf-design/persistent-wifi.md`, section 15, is the record.
- THE SERVICE KEEPS THE ISOLATION CONTRACT: `persistentwifi.v1` holds both
  directions in its own messages (`UpdatePersistentWifiMode*`, `PersistentWifi*`,
  respelled one to one) and imports no core proto package, so the Go closure of
  `src/services/wifi` reaches none. The daemon translates `zettel.v1` to them in
  `src/daemon/internal/networkapi` (`RequestToService`) and from them in
  `src/daemon/internal/wifitranslate` (a unit test per translation, and a
  descriptor test that both packages keep one shape); `wifirpc` and
  `persistentwifi` speak only `persistentwifi.v1`.
  `TestNoServiceImportsACoreProtoPackage` (`src/daemon/reposcans/daemonrules`) refuses a core
  proto package in the closure of every command under `cmd` but `zettel`.
- THE DAEMON KEEPS THE API SURFACE AND ITS OWN REACTION. `UpdatePersistentWifiMode`
  is validated by `wifiapi.ValidateUpdate` (the one validator, whose
  `ValidUpdate` is the only request `persistentwifi.Controller.Update` takes) and
  passed through `wifitranslate.Client.Update`; the standing the topbar and the Emacs
  streams show is the one `wifirpc.Client` follows (`persistentwifi.v1.WatchStanding`)
  on a socket a socket holder owns, so a connect queues until the service
  accepts. The standing watch dials only once the boot's standalone step, which
  ensures that holder, has returned (`afterGate` in `src/daemon/cmd/zettel`). The daemon moves its own view gate (`viewquiet`) from the quiet state
  the standing carries (`wifiStandingReceiver`): its views stop and its page
  views freeze while the lid is closed, as before.
- A STANDING THE SERVICE DID NOT SERVE IS NEVER SHOWN. The client publishes
  `zettel.v1.PersistentWifiState.service_unreachable` from daemon start until
  the first connection serves, and the moment a serving connection ends, before
  it reopens; that standing carries no quiet state, so the gate lifts. The boot
  never waits on the service, and a service that is down is recorded, never
  covered by a fallback.
- THE SERVICE PROTECTS EVERY CONNECTED DAEMON'S TREE from its freeze: it reads each
  connection's peer pid from the kernel (`LOCAL_PEERPID`, `SO_PEERCRED`) and
  `appfreeze.Protection.Selves` names those pids with its own, so the daemon,
  its shims and its agent sessions are never frozen while connected, and no
  checkout path is configured.
- THE QUIET STATE'S ORDER IS A CONTRACT: the standing carrying the quiet state is
  published before the freeze and the display sleep, and the standing without
  it before the display wakes, so the daemon's views stop first and lift first.
- Every timeout in these packages is five times its measured expected time, with
  the measurement and its date at the site (`servicewatch.FirstBound`,
  `readHeaderTimeout`, `src/services/wifi`'s `shutdownGrace`, `probeTimeout`
  and `stopGrace`).
