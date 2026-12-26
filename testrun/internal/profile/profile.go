// Package profile is a profiling run's (testrun.v1.TestRunRequest.profile)
// instrumentation of its units: every unit gets its own directory under the
// run's profiles directory, beside the run's log, named by its unit id
// (testenv.ProfileName); a Go test binary writes its CPU profile there
// (`-test.cpuprofile`), node and every node process it starts write theirs
// (`--cpu-prof`), and every unit is told the directory (testenv.ProfileDir),
// so the harnesses point the production processes their tests start at it
// too.
//
// A RUN THAT DOES NOT PROFILE IS UNTOUCHED: Apply is called only for a run
// that asked, and nothing else in the runner reads a unit's Profiler.
package profile

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"zettel/testrun/internal/confine"
	"zettel/testrun/internal/run"
	"zettel/testrun/testenv"
)

// GoProfile is the file a Go test binary writes its CPU profile to, in its
// unit's directory.
const GoProfile = "test.cpu.pprof"

// Dir is the profiles directory of the run whose log is RUNLOG: <log
// dir>/profiles, beside the log as the run's failure artifacts are
// (cli.RunArtifactsEnv), so they live and are pruned with the run's log. A
// run with no log (testrun started directly) has nowhere a reader would look,
// so it cannot profile.
func Dir(runLog string) (string, error) {
	if runLog == "" {
		return "", fmt.Errorf("profile: a profiling run puts its profiles beside its log, and this run has none (testrun was started directly)")
	}
	return filepath.Join(filepath.Dir(runLog), "profiles"), nil
}

// Apply answers SPECS each made to write its profiles into its own directory
// under DIR, which it creates: the directory named in the unit's environment
// (testenv.ProfileDir), and the unit's own process profiled as its Profiler
// says. GETENV reads the runner's environment, whose NODE_OPTIONS a node
// unit's profiling flags are added to rather than replace.
func Apply(specs []run.Spec, dir string, getenv func(string) string) ([]run.Spec, error) {
	out := make([]run.Spec, len(specs))
	for i, s := range specs {
		unitDir := filepath.Join(dir, testenv.ProfileName(s.ID))
		if strings.ContainsRune(unitDir, '"') {
			return nil, fmt.Errorf("profile: the profiles directory %q holds a double quote, which NODE_OPTIONS cannot carry", unitDir)
		}
		if err := os.MkdirAll(unitDir, 0o755); err != nil {
			return nil, fmt.Errorf("profile: create the profiles directory of unit %s: %w", s.ID, err)
		}
		s.Argv = append([]string(nil), s.Argv...)
		s.Env = append(append([]string(nil), s.Env...), testenv.ProfileDir+"="+unitDir)
		set := []string{testenv.ProfileDir}
		switch s.Profiler {
		case run.NoProfiler:
		case run.GoTestProfiler:
			s.Argv = append(s.Argv, "-test.cpuprofile="+filepath.Join(unitDir, GoProfile))
		case run.NodeProfiler:
			s.Env = append(s.Env, "NODE_OPTIONS="+nodeOptions(s.Env, getenv, unitDir))
			set = append(set, "NODE_OPTIONS")
		default:
			panic(fmt.Sprintf("profile: unit %s has a Profiler the runner does not define: %d", s.ID, s.Profiler))
		}
		// A confined unit is scrubbed of every variable its confine line does
		// not name, and that line was written before this: a profiled run's
		// daemons, shims and services left no profile at all (2026-12-26).
		s.Argv = confine.Keeping(s.Argv, set...)
		out[i] = s
	}
	return out, nil
}

// nodeOptions is the unit's NODE_OPTIONS with node's CPU profiler turned on
// into dir: the unit's own binding when it has one (the last wins, as in the
// process it starts), else the runner's.
func nodeOptions(env []string, getenv func(string) string, dir string) string {
	base := getenv("NODE_OPTIONS")
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, "NODE_OPTIONS="); ok {
			base = v
		}
	}
	// Quoted, as node's NODE_OPTIONS parser reads a quoted argument, so a
	// directory with a space stays one argument.
	return strings.TrimSpace(base + ` --cpu-prof --cpu-prof-dir="` + dir + `" --import=` + exitOnTerm)
}

// exitOnTerm is a module every profiled node process loads first, which exits
// a process of vitest's own on SIGTERM. NODE WRITES ITS PROFILE ONLY AS IT EXITS, never when a signal
// ends it, and vitest stops each worker, the process that runs the tests, with
// SIGTERM: without this a vitest unit's profiles held npm and vitest's main
// process alone (2026-12-23). 143 is the status a shell gives a process
// SIGTERM ended. ONLY VITEST'S OWN PROCESSES, told by the program they run: a
// process a test starts inherits NODE_OPTIONS, and answers SIGTERM as itself. Written inline, so a confined unit reads no further file, and
// without a space, which would end the NODE_OPTIONS argument.
const exitOnTerm = `data:text/javascript,if(String(process.argv[1]).includes('/node_modules/vitest/'))process.once('SIGTERM',()=>process.exit(143))`
