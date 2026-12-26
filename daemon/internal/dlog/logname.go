package dlog

import (
	"regexp"
	"strconv"

	"zettel/logging"
)

// A WorkspaceLogName is what a workspace log's file name says: every
// per-workspace target any runtime writes under the state root's logs
// directory, its warnings file, the rotated generations of both, and the file a
// roll of either prepares.
type WorkspaceLogName struct {
	// WorkspaceID is the minted 16-hex workspace id, or the 8-hex directory
	// hash an older instance named its targets by.
	WorkspaceID string
	// Runtime is the runtime that writes the file: one of SinkNames, or emacs.
	Runtime string
	// Warnings says the file is a warnings file (logging.WarningsPath).
	Warnings bool
	// Generation is the rotated generation, 0 for the current file.
	Generation int
	// Replacement says the file is the one a roll is about to put in place
	// (logging.ReplacementPath), or was when a crash cut the roll off. It is of
	// the log's family, and holds no record.
	Replacement bool
}

// WrittenByDaemon answers whether the daemon created the file and holds the
// shared lock on it while it is in use, so that a pass which finds it unlocked
// may remove it. Emacs opens its own files per write and holds no lock.
func (n WorkspaceLogName) WrittenByDaemon() bool { return n.Runtime != emacsLogRuntime }

// emacsLogRuntime is the runtime in the name of a target Emacs minted.
const emacsLogRuntime = "emacs"

// formerLogPrefix begins the name of every workspace log minted before the
// product was called Zettel. Those files are still written wherever a canonical
// link names one (standingTarget), and are aged, tallied and counted as the
// rest are. This line is the only place the former name may be spelled
// (reposcans oldNameExemptLine); it goes once no such file is left.
const formerLogPrefix = "agent-repl-"

// The tail every workspace log's name ends in: the warnings infix, and a
// generation written as splitGeneration (zettel/logging) reads one, or the
// suffix of a roll's replacement (logging.ReplacementPath).
var logNameTail = `(\.warn)?\.log(?:\.([1-9][0-9]*)|(` + regexp.QuoteMeta(logging.ReplacementPath("")) + `))?$`

// workspaceLogNames are the shapes a workspace log's name has had. Each is
// written out whole, so a name of any other shape is no workspace log and is
// left alone by everything that asks. The groups are the workspace id, the
// runtime, the warnings infix, the generation and the replacement's suffix.
//
// THE GENERATION HAS NO UPPER BOUND, though no writer keeps more than
// logging.DefaultBackups. The pruner removes a family by its base, whatever
// its generations' numbers, so a name refused here for its number would still
// be removed, and without its records having been tallied.
var workspaceLogNames = []*regexp.Regexp{
	regexp.MustCompile(`^zettel-([0-9a-f]{16}|[0-9a-f]{8})-(daemon|shim|webapp|sidecar|emacs)-[A-Za-z0-9]+` + logNameTail),
	regexp.MustCompile(`^` + formerLogPrefix + `([0-9a-f]{16})-(daemon|shim|webapp|sidecar)-[0-9]+` + logNameTail),
	regexp.MustCompile(`^` + formerLogPrefix + `([0-9a-f]{16})-(emacs)-[A-Za-z0-9]+` + logNameTail),
}

// ParseWorkspaceLogName reads a workspace log's file name, and answers false
// for every other name. It is the one reader of these names in the daemon: the
// retention pass, a workspace's discard, the storage sweep, the log site tally
// and the log size metric all ask it, so none of them can know a shape another
// does not.
func ParseWorkspaceLogName(name string) (WorkspaceLogName, bool) {
	for _, shape := range workspaceLogNames {
		m := shape.FindStringSubmatch(name)
		if m == nil {
			continue
		}
		parsed := WorkspaceLogName{WorkspaceID: m[1], Runtime: m[2], Warnings: m[3] != "", Replacement: m[5] != ""}
		if m[4] != "" {
			generation, err := strconv.Atoi(m[4])
			if err != nil {
				// More digits than an int holds is no generation, to the
				// pruner either (zettel/logging splitGeneration).
				return WorkspaceLogName{}, false
			}
			parsed.Generation = generation
		}
		return parsed, true
	}
	return WorkspaceLogName{}, false
}

// isDaemonWorkspaceLog answers whether base is the current file of a workspace
// log family the daemon writes, which is what a pruner asks about a family.
func isDaemonWorkspaceLog(base string) (WorkspaceLogName, bool) {
	name, ok := ParseWorkspaceLogName(base)
	return name, ok && name.WrittenByDaemon() && name.Generation == 0 && !name.Replacement
}
