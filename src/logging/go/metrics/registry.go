package metrics

import (
	"fmt"
	"regexp"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
)

// The programs that expose a metrics surface. The set is closed: a target
// file is named for its program and carries it as its `instance` label, so an
// unknown name would mint a target nothing queries for.
const (
	ProgramDaemon  = "daemon"
	ProgramStore   = "store"
	ProgramSidecar = "sidecar"
	// ProgramPersistentWifi is the persistent-wifi service, which owns the
	// lid-closed quiet state and the Wi-Fi failover.
	ProgramPersistentWifi = "persistent-wifi"
	// ProgramWatcher is the Watcher service, which follows GitHub and Slack
	// for workspaces.
	ProgramWatcher = "watcher"
	// ProgramLogin is the Login service, which owns the vendor's login
	// terminal per account root.
	ProgramLogin = "login"
	// ProgramChessboard is the chess board service, which resolves the feed's
	// chess boards.
	ProgramChessboard = "chessboard"
	// ProgramNewsDigest is the news digest service, which makes and stands
	// the daily Claude news digest.
	ProgramNewsDigest = "news-digest"
	// ProgramResources is the Resource Manager service, which owns the
	// process and host series and the restart windows.
	ProgramResources = "resources"
)

// Programs lists every program in the closed set, in a stable order.
var Programs = []string{ProgramDaemon, ProgramStore, ProgramSidecar, ProgramPersistentWifi, ProgramWatcher, ProgramLogin, ProgramChessboard, ProgramNewsDigest, ProgramResources}

// BuildInfoName is the series every runtime exposes with value 1, labeled by
// its program and the content hash of the binary it runs. Grouping any other
// series by build joins on it.
const BuildInfoName = "zettel_build_info"

// ValidProgram reports whether program is in the closed set.
func ValidProgram(program string) bool {
	for _, p := range Programs {
		if p == program {
			return true
		}
	}
	return false
}

// gcCPUClasses matches the runtime's own figures for the processor time garbage
// collection takes: the total, and the parts it is the sum of. The collector's
// MetricsGC rule leaves them out. Each class is named, so a class a later Go
// adds is exported only once it is named here and in the metrics catalog.
var gcCPUClasses = collectors.GoRuntimeMetricsRule{
	Matcher: regexp.MustCompile(`^/cpu/classes/gc/(total|mark/(assist|dedicated|idle)|pause):cpu-seconds$`),
}

// NewRegistry answers a registry carrying the Go runtime collector, with the
// processor time of garbage collection (gcCPUClasses), and the program's build
// info series. build is the binary's content hash
// (buildid); an empty build or an unknown program is a caller bug.
func NewRegistry(program, build string) (*prometheus.Registry, error) {
	if !ValidProgram(program) {
		return nil, fmt.Errorf("metrics: unknown program %q (want one of %v)", program, Programs)
	}
	if build == "" {
		return nil, fmt.Errorf("metrics: program %q has no build hash", program)
	}
	reg := prometheus.NewRegistry()
	info := prometheus.NewGauge(prometheus.GaugeOpts{
		Name:        BuildInfoName,
		Help:        "Always 1. Labels name the program and the content hash of the binary it runs.",
		ConstLabels: prometheus.Labels{"program": program, "build": build},
	})
	info.Set(1)
	goRuntime := collectors.NewGoCollector(collectors.WithGoCollectorRuntimeMetrics(gcCPUClasses))
	for _, c := range []prometheus.Collector{goRuntime, info} {
		if err := reg.Register(c); err != nil {
			return nil, fmt.Errorf("metrics: register a collector for %q: %w", program, err)
		}
	}
	return reg, nil
}
