// Package hostcpu reads the time every processor of the host has spent in
// each CPU state since boot: the one reader of the host's CPU load for every
// Zettel program that needs it (the daemon's runtime metrics, testrun's
// CPU governor).
//
// The counters are cumulative. What a reader wants is almost always the share
// of the host that was busy between two reads, which Busy answers.
package hostcpu

import (
	"errors"
	"fmt"
)

// ErrStill is two reads between which no counter moved: they were taken within
// one of the kernel's ticks, which answers nothing about the host and is no
// failure to read it.
var ErrStill = errors.New("hostcpu: no CPU counter moved between two reads")

// Times is the time, in seconds summed over every processor, the host has
// spent in each state since boot.
type Times struct {
	User   float64
	System float64
	Idle   float64
	Nice   float64
}

// Total is every state's time together.
func (t Times) Total() float64 { return t.User + t.System + t.Idle + t.Nice }

// busy is the time spent doing anything but idling.
func (t Times) busy() float64 { return t.User + t.System + t.Nice }

// Busy answers the share of the host, from 0 to 1, that was busy between
// prev and t. Counters that all stand where prev left them answer ErrStill.
// Counters that ran backwards are refused: the reads were taken out of order
// or the counters were reset, never that the host was idle.
//
// The whole is the busy time and the idle time added AFTER each is
// differenced, so a host with no idle time at all reads exactly 1: differencing
// the two totals instead rounded the busy time one bit above the whole, and a
// saturated host's good read was refused (2026-12-24).
func (t Times) Busy(prev Times) (float64, error) {
	busy := t.busy() - prev.busy()
	idle := t.Idle - prev.Idle
	switch {
	case busy < 0 || idle < 0:
		return 0, fmt.Errorf("hostcpu: the CPU counters ran backwards between two reads (busy %.2fs, idle %.2fs)", busy, idle)
	case busy == 0 && idle == 0:
		return 0, ErrStill
	}
	return busy / (busy + idle), nil
}
