package realtest

import (
	"regexp"
	"strconv"
	"time"
)

// THE STARTUP'S PHASES ARE THE PRODUCT'S OWN MILESTONES.
//
// lisp/startup.el times each one from the kernel's start of the Emacs process,
// which is the time the user waited, and reports them in
// `elisp.startup.report queued milestones=":init=1.588 :daemon-linked=9.750"`.
// A milestone reached after the first report (the landed page's paint) comes in
// a second one, so the milestones are gathered across every report.

// PhaseName names a measured startup phase.
type PhaseName string

// The phases, spelled as the startup report spells its milestones.
var (
	PhaseInit         = PhaseName(reliedMilestone("milestone-init"))
	PhaseDaemonLinked = PhaseName(reliedMilestone("milestone-daemon-linked"))
	PhaseFirstTab     = PhaseName(reliedMilestone("milestone-first-tab"))
	PhaseAllTabs      = PhaseName(reliedMilestone("milestone-all-tabs"))
	PhaseFirstPage    = PhaseName(reliedMilestone("milestone-first-page"))
)

// startupPhases is every phase a cold launch must reach, in the order it does.
var startupPhases = []PhaseName{PhaseInit, PhaseDaemonLinked, PhaseFirstTab, PhaseAllTabs, PhaseFirstPage}

// Measurement is one phase's time, or why there is none.
type Measurement struct {
	Phase     PhaseName
	Workspace string
	Elapsed   time.Duration
	Note      string
}

var milestoneRe = regexp.MustCompile(`(:[a-z-]+)=([0-9]+\.[0-9]+)`)

// startupMilestones gathers the milestones of every startup report among
// records. The first report of a milestone wins.
func startupMilestones(records []record) map[PhaseName]time.Duration {
	out := map[PhaseName]time.Duration{}
	for _, rec := range records {
		if rec.Template != reliedRecord("startup-report") {
			continue
		}
		for _, match := range milestoneRe.FindAllStringSubmatch(rec.field("milestones"), -1) {
			name := PhaseName(match[1])
			if _, seen := out[name]; seen {
				continue
			}
			seconds, err := strconv.ParseFloat(match[2], 64)
			if err != nil {
				panic("realtest: the milestone pattern matched a number that does not parse: " + err.Error())
			}
			out[name] = time.Duration(seconds * float64(time.Second)).Round(time.Millisecond)
		}
	}
	return out
}

// measureStartup is one measurement a phase, naming every phase no report held.
func measureStartup(milestones map[PhaseName]time.Duration) []Measurement {
	out := make([]Measurement, 0, len(startupPhases))
	for _, phase := range startupPhases {
		elapsed, ok := milestones[phase]
		m := Measurement{Phase: phase, Elapsed: elapsed}
		if !ok {
			m.Note = "no startup report named it"
		}
		out = append(out, m)
	}
	return out
}
