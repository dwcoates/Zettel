package drain

import (
	"fmt"
	"strconv"
	"time"

	"zettel/daemon/internal/state/deploystate"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/dlog"
)

// reasonFields is a drain reason as a record's context: the arm it names and,
// for an operator's reason, the operator's own note. Every record of a
// shutdown or a schedule carries it, so the log says WHY the daemon is going
// down, not only that it is (2026-10-08 19:02:40: an immediate shutdown ended
// a merge mid-wait, and its record carried no context at all).
func reasonFields(reason *zettelv1.DrainReason) dlog.Context {
	fields := dlog.Context{}
	switch arm := reason.GetKind().(type) {
	case *zettelv1.DrainReason_Deploy:
		fields["reason"] = "deploy"
	case *zettelv1.DrainReason_Maintenance:
		fields["reason"] = "maintenance"
	case *zettelv1.DrainReason_Operator:
		fields["reason"] = "operator"
		fields["note"] = arm.Operator.GetNote()
	default:
		panic(fmt.Sprintf("drain: reasonFields of a reason with no known arm: %T", arm))
	}
	return fields
}

// ScheduleID is a schedule's stable identity, derived from the instant it was
// put in force. The holds tray stamps it onto every prompt held for the drain,
// so a hold names the schedule it is waiting on rather than merely "a drain";
// deriving it from SetAt means the id survives a restart without a column.
func ScheduleID(s deploystate.DrainSchedule) string {
	return "drain-" + strconv.FormatInt(s.SetAt.UnixNano(), 10)
}

// milliseconds renders an instant as the epoch milliseconds the contract's
// *_ms fields carry.
func milliseconds(at time.Time) int64 { return at.UnixNano() / int64(time.Millisecond) }
