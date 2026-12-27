package harness

import (
	"path/filepath"
	"sync"
	"testing"
	"time"

	"zettel/daemon/internal/loginrpc"
)

// EVERY DAEMON'S LOGIN VERBS PASS THROUGH TO A REAL LOGIN SERVICE OF ITS TEST,
// over the fake vendor binary, never the owner's
// ($ZETTEL_HOME/sock/login.sock): a test daemon pointed at the owner's
// service would open the owner's real login.
//
// The service is keyed to the STATE ROOT, as the persistent-wifi service is:
// sharing a state root is how this suite spells "the same daemon, restarted",
// and the service outlives each of those daemons.

// loginServiceStopBound bounds the service's exit on SIGTERM: its orderly
// drain and its loops' end (servicemain's bounds) and the process's own exit, at the persistent-wifi service's own 10s bound for the same stop.
const loginServiceStopBound = 2 * 5 * time.Second

// loginServices is the service of each state root this process started one
// for.
var loginServices sync.Map

// LoginSocketFor is the socket of the Login service of the daemons over
// STATEDIR: a sibling of the state root, named for that root, so two state
// roots under one parent never bind one socket.
func LoginSocketFor(stateDir string) string {
	return filepath.Join(filepath.Dir(stateDir), "login-"+filepath.Base(stateDir), "login.sock")
}

// ensureLoginService starts the Login service of the daemons over d's state
// root the first time one starts, running vendorBin (the fake claude) as its
// login child, and answers its socket. The service ends with the test that
// started it.
func ensureLoginService(t testing.TB, d *Daemon, vendorBin string) string {
	t.Helper()
	if v, started := loginServices.Load(d.StateDir); started {
		return v.(string)
	}
	socket := LoginSocketFor(d.StateDir)
	startServiceOnSocket(t, serviceOnSocket{
		label:  "the login service",
		binary: LoginServiceBinary(t),
		socket: socket,
		args:   []string{"--state-dir", d.StateDir, "--vendor-bin", vendorBin},
		// Its build report goes to the daemons' lock directory, never the
		// owner's $ZETTEL_HOME/run.
		env: []string{
			"ZETTEL_LOCK_DIR=" + d.LockDir,
			"ZETTEL_STATE_DIR=" + d.StateDir,
			"ZETTEL_FORBID_VENDOR_CALLS=1",
			loginrpc.EnvSocket + "=" + socket,
			"ZETTEL_LOG_LEVEL=debug",
		},
		stopBound: loginServiceStopBound,
	}, func() { loginServices.Delete(d.StateDir) })
	loginServices.Store(d.StateDir, socket)
	return socket
}
