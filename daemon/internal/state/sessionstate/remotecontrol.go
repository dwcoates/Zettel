package sessionstate

import (
	"fmt"
)

// RemoteControl is one workspace's remote-control standing.
type RemoteControl struct {
	// On is the EFFECTIVE mode: the one recorded, else the default (on for a
	// repository's main worktree, IsMainWorktree; off otherwise).
	On bool
	// Recorded reports whether a mode was ever set explicitly, which is what
	// makes On the recorded mode rather than the default.
	Recorded bool
	// BridgeSessionID is the claude.ai session the workspace's last bridge
	// answered, empty when none ever did.
	BridgeSessionID string
	// LiftedByQueueBypass reports that On is on only because the workspace
	// holds its repository's queue bypass mode, whose take found the mode off
	// (queue_bypass_holders.lifted_remote_control). The fact lives on the
	// holder row, so it cannot outlive the hold: a release, by any path,
	// takes it away and On falls back to the recorded mode or the default.
	LiftedByQueueBypass bool
}

// RemoteControlChange is what UpdateRemoteControlMode asks of the mode.
type RemoteControlChange int

const (
	// RemoteControlOn turns the mode on.
	RemoteControlOn RemoteControlChange = iota + 1
	// RemoteControlOff turns the mode off.
	RemoteControlOff
	// RemoteControlToggle turns the mode over from the effective mode read in
	// the same transaction that records the new one.
	RemoteControlToggle
)

// String spells the change for the record.
func (c RemoteControlChange) String() string {
	switch c {
	case RemoteControlOn:
		return "on"
	case RemoteControlOff:
		return "off"
	case RemoteControlToggle:
		return "toggle"
	}
	return fmt.Sprintf("RemoteControlChange(%d)", int(c))
}
