package deploystate

import (
	"slices"
	"time"
)

// LogSiteLevels are the levels a tally row is kept at, lowest first.
var LogSiteLevels = []string{"debug", "info", "warn", "error"}

// LogSiteCheckLevel is the lowest level a check reads the tally at: every
// window the merge queue and the production checks read names it, and an open
// production check keeps the rows from it up, however old
// (wsm.DB.PruneLogSiteDeploys). THE TWO ARE ONE CONSTANT, so no check can read
// a level its rows were pruned at.
const LogSiteCheckLevel = "warn"

// LogSiteLevelsBelowChecks are the levels no check reads, lowest first.
func LogSiteLevelsBelowChecks() []string {
	return LogSiteLevels[:slices.Index(LogSiteLevels, LogSiteCheckLevel)]
}

// LogSiteCount is what one chunk adds to one (deploy, site, level, hour) row.
type LogSiteCount struct {
	Deploy time.Time
	Site   string
	Level  string
	// Bucket is the start of the row's bucket: the later of its records'
	// hour and the latest mark at or before them.
	Bucket   time.Time
	Runtime  string
	Template string
	// Operation and the Sample fields are the chunk's latest record's.
	Operation string
	Count     int64
	FirstSeen time.Time
	LastSeen  time.Time
	// SampleMessage is the latest record's rendered message.
	SampleMessage string
	// SampleWorkspace is the latest record's workspace id, empty for a central
	// record.
	SampleWorkspace string
	// SampleContext is the latest record's context, as JSON.
	SampleContext string
}

// LogSiteChunk is one read of one file: the bytes [From, To) and what they
// tallied.
type LogSiteChunk struct {
	// File is the file's identity, its cursor's key.
	File string
	// Path is where the file was read, recorded for a reader of the table.
	Path   string
	From   int64
	To     int64
	Counts []LogSiteCount
	At     time.Time
}

// LogSiteRow is one kept tally row, as LogSiteRows answers it.
type LogSiteRow struct {
	LogSiteCount
}

// LogSiteBoundaries are the instants a pass splits its rows at besides
// their hours: every kept deploy's start and every kept mark, each oldest
// first.
type LogSiteBoundaries struct {
	Deploys []time.Time
	Marks   []time.Time
}

// LogSiteEdge is what a window's edge is to the tally: what its rows are
// split at there.
type LogSiteEdge int

const (
	// LogSiteEdgeNone splits no row: a row's records may lie on both sides.
	LogSiteEdgeNone LogSiteEdge = iota
	// LogSiteEdgeMark splits every row at its bucket's start.
	LogSiteEdgeMark
	// LogSiteEdgeDeploy splits every row at its deploy.
	LogSiteEdgeDeploy
)
