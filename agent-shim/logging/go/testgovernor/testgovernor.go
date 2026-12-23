// Package testgovernor is the switch that turns the test CPU governor
// (testrun's cores.Governor) off and on for every test run on the host.
//
// THE SWITCH IS ONE FILE'S EXISTENCE under Zettel's home: there, the governor
// is off; absent, it is on. A file that exists or does not has no half-written
// state for the governor, which reads it every second, to misread. It is
// durable: it outlives the daemon, every test run and a restart of the host.
//
// THE DAEMON IS ITS ONLY WRITER (UpdateTestGovernor), and only for the user.
package testgovernor

import (
	"errors"
	"fmt"
	"io/fs"
	"os"

	"zettel/logging/zettelhome"
)

// fileName is the switch's file under Zettel's home.
const fileName = "test-governor-off"

// Switch is one Zettel home's switch.
type Switch struct{ path string }

// For answers the switch of home.
func For(home zettelhome.Home) Switch { return Switch{path: home.Path(fileName)} }

// Path is the file whose existence turns the governor off.
func (s Switch) Path() string { return s.path }

// Off answers whether the governor is turned off.
func (s Switch) Off() (bool, error) {
	switch _, err := os.Stat(s.path); {
	case err == nil:
		return true, nil
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	default:
		return false, fmt.Errorf("read the test CPU governor's switch: %w", err)
	}
}

// Set turns the governor off or on. Setting what already stands changes
// nothing.
func (s Switch) Set(off bool) error {
	if off {
		if err := os.WriteFile(s.path, nil, 0o644); err != nil {
			return fmt.Errorf("turn the test CPU governor off: %w", err)
		}
		return nil
	}
	if err := os.Remove(s.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("turn the test CPU governor on: %w", err)
	}
	return nil
}
