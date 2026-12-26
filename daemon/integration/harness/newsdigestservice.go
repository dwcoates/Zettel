package harness

import (
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"zettel/daemon/internal/newsdigestfront"
)

// EVERY DAEMON'S NEWS DIGEST RUNS ON A REAL NEWS DIGEST SERVICE OF ITS TEST,
// never the owner's ($ZETTEL_HOME/sock/news-digest.sock): a test
// daemon pointed at the owner's service would stand the owner's digest and
// dismiss it. The service reads a test's own sources (a sources file named
// through Opts.ExtraEnv or Opts.NewsDigestEnv) and calls the test's fake claude.
//
// The service is keyed to the STATE ROOT, as the persistent-wifi and test
// services are: sharing a state root is how this suite spells "the same daemon,
// restarted", and the service outlives each of those daemons, standing the
// digest across them as the production service does. Its environment is the
// first daemon's ExtraEnv and NewsDigestEnv, which name its sources and its
// fake claude.

// newsDigestServiceStopBound bounds the service's exit on SIGTERM: its orderly
// drain and its loops' end (servicemain's bounds) and the process's own exit, at the persistent-wifi service's bound for the same stop
// (wifiServiceStopBound).
const newsDigestServiceStopBound = wifiServiceStopBound

// newsDigestServices is the service of each state root this process started
// one for.
var newsDigestServices sync.Map

// NewsDigestSocketFor is the socket of the news digest service of the daemons
// over STATEDIR: a sibling of the state root, named for that root, so two
// state roots under one parent never bind one socket.
func NewsDigestSocketFor(stateDir string) string {
	return filepath.Join(filepath.Dir(stateDir), "news-digest-"+filepath.Base(stateDir), "news-digest.sock")
}

// ensureNewsDigestService starts the news digest service of the daemons over
// d's state root the first time one starts, with extraEnv in its environment,
// and answers the service's socket. The service ends with the test that
// started it.
func ensureNewsDigestService(t testing.TB, d *Daemon, extraEnv []string) string {
	t.Helper()
	if v, started := newsDigestServices.Load(d.StateDir); started {
		return v.(string)
	}
	socket := NewsDigestSocketFor(d.StateDir)
	startServiceOnSocket(t, serviceOnSocket{
		label:  "the news digest service",
		binary: NewsDigestServiceBinary(t),
		socket: socket,
		args:   []string{"--state-dir", d.StateDir, "--prompts-dir", d.PromptsDir},
		// Its build report goes to the daemons' lock directory, never the
		// owner's $ZETTEL_HOME/run.
		env: slices.Concat([]string{
			"ZETTEL_LOCK_DIR=" + d.LockDir,
			"ZETTEL_STATE_DIR=" + d.StateDir,
			newsdigestfront.EnvSocket + "=" + socket,
			"ZETTEL_FORBID_VENDOR_CALLS=1",
			"ZETTEL_LOG_LEVEL=debug",
		}, HostNeutralNewsDigestEnv(), extraEnv),
		stopBound: newsDigestServiceStopBound,
	}, func() { newsDigestServices.Delete(d.StateDir) })
	newsDigestServices.Store(d.StateDir, socket)
	return socket
}
