package sessionstate

import (
	"zettel/daemon/internal/state/promptstate"
)

// OwedField is OWED as a record field: "none", "compact" or
// "summary_of:<id>". It is the one spelling every package's records use.
func OwedField(owed *promptstate.OwedStartWork) string {
	switch {
	case owed == nil:
		return "none"
	case owed.Compact:
		return "compact"
	}
	return "summary_of:" + owed.SummaryOf
}
