package deployapi

import (
	"fmt"
)

// BuildFailed is a build step that failed. NOTHING WAS DEPLOYED.
type BuildFailed struct {
	// Step names the step: `proto`, or a build-frontend target.
	Step string
	// Detail is the step's own words: the tail of its output.
	Detail string
	// Log is where the whole build output is archived.
	Log string
}

func (e *BuildFailed) Error() string {
	if e.Log == "" {
		return fmt.Sprintf("deploy: the %s build failed: %s", e.Step, e.Detail)
	}
	return fmt.Sprintf("deploy: the %s build failed (output in %s): %s", e.Step, e.Log, e.Detail)
}
