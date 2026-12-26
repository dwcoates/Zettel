package footer

import (
	"slices"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
)

// THE PUBLISHED ACTIVITY LINE IS RECORDED WHENEVER IT CHANGES (set, replaced or
// cleared) and only then. A line that stands longer than its act is diagnosable
// from the log alone only if the log says when it began standing, what put it
// there, and when (and by what) it went.
//
// A CHANGE MADE TO EVERY WORKSPACE AT ONCE IS ONE RECORD IN THE CENTRAL LOG for
// all the workspaces that log there: those that made the same change are named
// together. A workspace with a log of its own keeps a record in it. Written a
// record each, a deploy's every step wrote one for every workspace whose
// directory is gone, all to the one file: 10,388 records and 8.3 MB in two
// hours (2026-12-26).

// opLineChanged is the operation a line's change is recorded under, one
// workspace's and many's alike.
const opLineChanged = "daemon.footer.activity_line_changed"

// lineChange is one change of a published activity line.
type lineChange struct {
	arm            string
	line, previous activityLine
}

// lineChange is the change P's line made.
func (p publication) lineChange() lineChange {
	return lineChange{arm: p.arm, line: p.line, previous: p.previousLine}
}

// context is the change's record fields.
func (c lineChange) context() dlog.Context {
	return dlog.Context{
		"arm":           c.arm,
		"kind":          c.line.name(),
		"text":          c.line.text,
		"previous_kind": c.previous.name(),
		"previous_text": c.previous.text,
	}
}

// record records the change OPERATION made, on the workspace's own LOG.
func (c lineChange) record(log dlog.Logger, operation string) {
	log.Info(opLineChanged, "the footer published a new activity line",
		dlog.Merge(c.context(), dlog.Context{"cause": operation}))
}

// recordCentralLines records on GLOBAL the line changes OPERATION made to the
// workspaces of OUT that log centrally: one record, naming under each distinct
// change the workspaces that made it.
func recordCentralLines(global dlog.Logger, operation string, out []publication) {
	made := map[lineChange][]ids.WorkspaceID{}
	count := 0
	for _, p := range out {
		if !p.central || !p.lineChanged {
			continue
		}
		made[p.lineChange()] = append(made[p.lineChange()], p.ws)
		count++
	}
	if count == 0 {
		return
	}
	changes := make([]dlog.Context, 0, len(made))
	for change, workspaces := range made {
		slices.Sort(workspaces)
		changes = append(changes, dlog.Merge(change.context(), dlog.Context{"workspaces": ids.Strings(workspaces)}))
	}
	// Ordered by the first workspace of each, which no two share, so one change
	// of the same workspaces always reads the same.
	slices.SortFunc(changes, func(a, b dlog.Context) int {
		return slices.Compare(a["workspaces"].([]string), b["workspaces"].([]string))
	})
	global.Info(opLineChanged, "the footer published a new activity line on {count} workspaces that log centrally",
		dlog.Context{"count": count, "changes": changes, "cause": operation})
}
