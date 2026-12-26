package deploystate

import (
	"strconv"
)

// ScheduleID is a schedule's stable identity, derived from the instant it was
// put in force. The holds tray stamps it onto every prompt held for the drain,
// so a hold names the schedule it is waiting on rather than merely "a drain";
// deriving it from SetAt means the id survives a restart without a column.
func ScheduleID(s DrainSchedule) string {
	return "drain-" + strconv.FormatInt(s.SetAt.UnixNano(), 10)
}
