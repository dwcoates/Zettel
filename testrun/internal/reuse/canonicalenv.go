package reuse

import (
	"fmt"
	"os"

	"zettel/testrun/internal/suites"
)

// UseCanonicalEnv makes this process's environment the runner's own where what
// it inherited would key a unit by who started the run: PATH
// (UseCanonicalPath) and GOFLAGS (useCallersGoFlags). Every command that
// starts a run or plans one calls it before it starts anything.
func UseCanonicalEnv(module string) error {
	if err := UseCanonicalPath(module); err != nil {
		return err
	}
	return useCallersGoFlags()
}

// useCallersGoFlags takes out of GOFLAGS every flag the runner sets itself
// (suites.CallersGoFlags), and GOFLAGS with them when none is left.
//
// AN AGENT'S SESSION CARRIES THE RUNNER'S OWN FLAGS (.claude/settings.json), and
// a run started by hand from its shell inherits them, where one the daemon
// starts on the tests service inherits none. The two compile the same thing, and
// GOFLAGS is part of every key as it was inherited (confine.KeyedEnv), so each
// would rerun what the other had passed.
func useCallersGoFlags() error {
	const name = "GOFLAGS"
	set := func() error { return os.Unsetenv(name) }
	if flags := suites.CallersGoFlags(os.Getenv(name)); flags != "" {
		set = func() error { return os.Setenv(name, flags) }
	}
	if err := set(); err != nil {
		return fmt.Errorf("reuse: set the runner's %s: %w", name, err)
	}
	return nil
}
