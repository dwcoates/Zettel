package deployapi

import (
	"fmt"
)

// InstallFailed is a staged artifact that could not be installed. Nothing was
// restarted.
type InstallFailed struct {
	Component Component
	Detail    string
}

func (e *InstallFailed) Error() string {
	return fmt.Sprintf("deploy: install the %s build: %s", e.Component, e.Detail)
}
