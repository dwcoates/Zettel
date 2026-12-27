package daemonrules

import (
	"testing"

	"zettel/daemon/reposcans/internal/sourcescan"
)

// TestEveryServiceCommandListensReportsAndRecordsThroughServicemain pins every
// service command to the shared steps (src/shared/servicemain): one that took
// its listener, profiled its life for a test run, wrote its build report, recorded its metrics surface's
// decisions, or ran and stopped its loops and server by hand would drift from
// the others' records and refusals.
func TestEveryServiceCommandListensReportsAndRecordsThroughServicemain(t *testing.T) {
	// Every service under src/services (serviceNames), so a new one is held
	// without being registered here.
	cmds, err := serviceNames(sourcescan.DaemonRoot(t))
	if err != nil || len(cmds) == 0 {
		t.Fatalf("serviceNames = %v, %v; want every service", cmds, err)
	}
	for _, cmd := range cmds {
		dir := serviceDir(cmd)
		t.Run(dir, func(t *testing.T) {
			// Act
			shared := map[string]int{}
			for _, call := range []string{".Listen(servicemain.Listener{", ".ProfileLife(", ".AnnounceBuild(", ".MetricsRecord(", ".Serve(servicemain.Run{"} {
				shared[call] = sourcescan.Count(t, dir, call)
			}
			byHand := map[string]int{}
			for _, call := range []string{"sockethold.TakeTimed(", "singletonsocket.Listen(", "buildreport.Write(", "net.FileListener(", ".Shutdown(", "servicemain.WaitFor(", "go func("} {
				byHand[call] = sourcescan.Count(t, dir, call)
			}

			// Assert
			for call, n := range shared {
				if n == 0 {
					t.Errorf("%s never calls %s", dir, call)
				}
			}
			for call, n := range byHand {
				if n != 0 {
					t.Errorf("%s calls %s %d times by hand, outside src/shared/servicemain", dir, call, n)
				}
			}
		})
	}
}

// ownLoopsGrace are the service commands whose loops' stop has a bound of its
// own, each with why.
var ownLoopsGrace = map[string]string{
	"watcher": "a gns stream in flight ends only with its window",
}

// TestEveryServiceCommandStopsWithinTheSharedBounds pins every service
// command's stop to the shared bounds (src/shared/servicemain, bounds.go), which
// are sized from the steps of a stop on a loaded host: a command with a bound
// of its own fires on the host's stalls once that bound is smaller than one.
func TestEveryServiceCommandStopsWithinTheSharedBounds(t *testing.T) {
	cmds, err := serviceNames(sourcescan.DaemonRoot(t))
	if err != nil || len(cmds) == 0 {
		t.Fatalf("serviceNames = %v, %v; want every service", cmds, err)
	}
	for _, cmd := range cmds {
		t.Run(cmd, func(t *testing.T) {
			// Act
			drain := sourcescan.Count(t, serviceDir(cmd), "ShutdownGrace: servicemain.ShutdownGrace")
			loops := sourcescan.Count(t, serviceDir(cmd), "LoopsGrace: servicemain.LoopsGrace")

			// Assert
			if drain == 0 {
				t.Errorf("%s does not drain within servicemain.ShutdownGrace", cmd)
			}
			if _, own := ownLoopsGrace[cmd]; own == (loops > 0) {
				t.Errorf("%s: loops within servicemain.LoopsGrace = %v, listed with a bound of its own = %v", cmd, loops > 0, own)
			}
		})
	}
}

// serviceServers are the auxiliary services' servers. A new one joins this
// list in the change that adds it.
var serviceServers = []string{"../src/services/wifi/internal/wifirpc", "../src/services/watcher/internal/watcherrpc", "../src/services/login/internal/loginrpc", "../src/services/chessboard/internal/chessboard", "../src/services/news-digest/internal/newsdigestrpc", "../src/services/resources/internal/resourcesrpc"}

// TestEveryServiceServerServesThroughH2cserver pins every service server to
// the one h2c server (src/shared/h2cserver), which tracks the connections it
// accepted and closes each still open at its stop: a server that built its
// own http.Server or wrapped its listener's Accept by hand would drift from
// the others in what it drains and closes at its stop.
func TestEveryServiceServerServesThroughH2cserver(t *testing.T) {
	for _, dir := range serviceServers {
		t.Run(dir, func(t *testing.T) {
			// Act
			shared := sourcescan.Count(t, dir, "h2cserver.New(")
			byHand := map[string]int{}
			for _, call := range []string{"Accept() (net.Conn, error)", "&http.Server{"} {
				byHand[call] = sourcescan.Count(t, dir, call)
			}

			// Assert
			if shared == 0 {
				t.Errorf("%s never serves through h2cserver.New", dir)
			}
			for call, n := range byHand {
				if n != 0 {
					t.Errorf("%s calls %s %d times by hand, outside src/shared/h2cserver", dir, call, n)
				}
			}
		})
	}
}
