package main

import (
	"errors"
	"net"
	"strings"

	"zettel/services/watcher/internal/watcherrpc"
)

// callEnd is what a failed host call says about the daemon.
type callEnd int

const (
	// daemonFault is a failure for a reason of its own.
	daemonFault callEnd = iota
	// daemonAbsent is no daemon being up (watcherrpc.DaemonAbsent).
	daemonAbsent
	// daemonLeft is one connection ended before an answer
	// (watcherrpc.DaemonLeft), which a daemon exiting leaves. A second in a row
	// is a daemonFault: a faulty daemon that stays up ends them too.
	daemonLeft
)

// callOutage is one stretch of failed host calls, up to the next one a daemon
// takes. It tells what is new in the stretch from what was seen in it before,
// so each cause is recorded once however the causes alternate. The zero value
// is a stretch with no failure yet.
type callOutage struct {
	// absent and left are whether the stretch held a daemonAbsent and a
	// daemonLeft, and causes the faults it held (causeOf).
	absent, left bool
	causes       map[string]bool
	// reset is whether the stretch's last call was reset.
	reset bool
}

// judge takes ERR, the stretch's next failed call, and answers what it says
// and whether the stretch held nothing like it before.
func (o *callOutage) judge(err error) (end callEnd, news bool) {
	wasReset := o.reset
	o.reset = watcherrpc.DaemonLeft(err)
	switch {
	case watcherrpc.DaemonAbsent(err):
		news, o.absent = !o.absent, true
		return daemonAbsent, news
	case o.reset && !wasReset:
		news, o.left = !o.left, true
		return daemonLeft, news
	}
	cause := causeOf(err)
	if o.causes[cause] {
		return daemonFault, false
	}
	if o.causes == nil {
		o.causes = map[string]bool{}
	}
	o.causes[cause] = true
	return daemonFault, true
}

// causeOf is ERR's text without the addresses of the connection it failed on:
// every dial has a local port of its own, so the text alone would make each
// attempt's failure a cause never seen before.
func causeOf(err error) string {
	var conn *net.OpError
	if !errors.As(err, &conn) {
		return err.Error()
	}
	return strings.ReplaceAll(err.Error(), conn.Error(), conn.Op+": "+conn.Err.Error())
}
