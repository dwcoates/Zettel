package merge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/logsites"
	"zettel/daemon/internal/state/deploystate"
	"zettel/daemon/internal/state/mergestate"
)

// THE WINDOW'S GROUPS. Every warning and error since the repository's last
// check is grouped by its operation and message, and each group is stood
// against the span before the window and the problems the lead took on.
// The groups are what a decision is judged against (DecideDeployCheck); the
// brief states none of them (intakeBrief): the lead reads the logs
// itself.

// LogRecord is one warning or error a system logged, as the log reader read
// it.
type LogRecord struct {
	Level     string
	Operation string
	Message   string
	// Site is the key of the log call that wrote it, empty for a record of a
	// sink that keys none (raw stderr, an Emacs message).
	Site string
	// Raw is the record's line, verbatim: the evidence the intake quotes.
	Raw string
}

// LogReader reads every warning and error every system logged from SINCE
// through UNTIL (bin/logs.sh --all --level warn), for the repository at
// REPODIR, whose reader it runs. EXPECTED is how many records the log-site
// tally counts in the span, which the read's bound is sized by.
type LogReader func(ctx context.Context, repoDir string, since, until time.Time, expected int64) ([]LogRecord, error)

// ParseLogLines reads the JSONL the log reader prints into records, keeping
// each line verbatim. The reader's own account of its sinks shares its
// output and is no record: only a line opening a JSON object is one, and one
// that does not decode is an error naming it.
//
// A RECORD MARKED TRANSIENT (dlog.TransientKey) is left out: a passing
// outage of something outside Zettel is no problem a deploy caused or a
// fixer could fix (owner ruling, 2026-11-17).
func ParseLogLines(text string) ([]LogRecord, error) {
	var out []LogRecord
	for i, line := range strings.Split(text, "\n") {
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var rec struct {
			Level     string         `json:"level"`
			Operation string         `json:"operation"`
			Message   string         `json:"message"`
			Site      string         `json:"site"`
			Context   map[string]any `json:"context"`
		}
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			return nil, fmt.Errorf("merge: log line %d is no record: %w", i+1, err)
		}
		if transient, _ := rec.Context[dlog.TransientKey].(bool); transient {
			continue
		}
		out = append(out, LogRecord{Level: rec.Level, Operation: rec.Operation, Message: rec.Message, Site: rec.Site, Raw: line})
	}
	return out, nil
}

// FindingGroup is the window's records of one operation and message.
type FindingGroup struct {
	Operation string
	Message   string
	// Level is the most severe level among them.
	Level string
	// Count is how many the window holds, and Before how many records the
	// log sites that wrote them logged in the span before the deploy: 0 is a
	// NEW group.
	Count  int
	Before int64
	// Sample is the group's first record, verbatim.
	Sample string
	// Class is how the group stands against the problems the repository's
	// deploy checks keep (classifyFindings); Findings is what the lead
	// stated of the problem, for an owned or recurred one.
	Class    deploystate.WindowClass
	Findings string
	// Fixes is how many fixes of the group's problem deployed.
	Fixes int
}

// Key is the group's problem key.
func (g FindingGroup) Key() deploystate.ProblemKey {
	return deploystate.ProblemKey{Operation: g.Operation, Message: g.Message}
}

// classifyFindings stands each of GROUPS against PROBLEMS, the problems the
// lead took on: a group a problem names is TAKEN ON while the lead is
// at work on it and RECURRED once its fix deployed; any other is NEW or SEEN
// BEFORE by the span before.
func classifyFindings(groups []FindingGroup, problems []deploystate.DeployProblem) []FindingGroup {
	byKey := make(map[deploystate.ProblemKey]deploystate.DeployProblem, len(problems))
	for _, p := range problems {
		byKey[p.Key] = p
	}
	out := make([]FindingGroup, len(groups))
	for i, g := range groups {
		p, kept := byKey[g.Key()]
		switch {
		case kept && p.FixedAt != nil:
			g.Class = deploystate.WindowRecurred
		case kept:
			g.Class = deploystate.WindowOwned
		case g.New():
			g.Class = deploystate.WindowNew
		default:
			g.Class = deploystate.WindowSeenBefore
		}
		if kept {
			g.Findings, g.Fixes = p.Findings, p.Fixes
		}
		out[i] = g
	}
	return out
}

// windowGroups is GROUPS as a check's window records them.
func windowGroups(groups []FindingGroup) []deploystate.WindowGroup {
	out := make([]deploystate.WindowGroup, 0, len(groups))
	for _, g := range groups {
		out = append(out, deploystate.WindowGroup{Operation: g.Operation, Message: g.Message, Class: g.Class, Fixes: g.Fixes})
	}
	return out
}

// New reports whether the group was not seen in the span before the deploy.
func (g FindingGroup) New() bool { return g.Before == 0 }

// SortFindings groups WINDOW's records by operation and message against
// BEFORE, the log sites that fired in the span before the deploy: NEW groups
// first, then the most severe and the most frequent. A group was seen before
// when a site that wrote one of its records was, whatever values that site's
// messages carried then. A record of no site was never seen before.
func SortFindings(window []LogRecord, before []logsites.Site) []FindingGroup {
	type key struct{ op, msg string }
	fired := map[string]int64{}
	for _, site := range before {
		fired[site.Key] += site.Count
	}
	groups := map[key]*FindingGroup{}
	credited := map[key]map[string]bool{}
	var order []key
	for _, r := range window {
		k := key{r.Operation, r.Message}
		g, ok := groups[k]
		if !ok {
			g = &FindingGroup{Operation: r.Operation, Message: r.Message, Level: r.Level, Sample: r.Raw}
			groups[k] = g
			credited[k] = map[string]bool{}
			order = append(order, k)
		}
		g.Count++
		if r.Site != "" && !credited[k][r.Site] {
			credited[k][r.Site] = true
			g.Before += fired[r.Site]
		}
		if severity(r.Level) > severity(g.Level) {
			g.Level = r.Level
		}
	}
	out := make([]FindingGroup, 0, len(order))
	for _, k := range order {
		out = append(out, *groups[k])
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.New() != b.New() {
			return a.New()
		}
		if severity(a.Level) != severity(b.Level) {
			return severity(a.Level) > severity(b.Level)
		}
		return a.Count > b.Count
	})
	return out
}

// severity orders the levels a finding carries.
func severity(level string) int {
	switch strings.ToLower(level) {
	case "error":
		return 2
	case "warn", "warning":
		return 1
	}
	return 0
}

// LeftOut is one kind of record a window's read left out, and how many of
// the window's records were of it.
type LeftOut struct {
	Kind  deploystate.IgnoredRecordKind
	Count int
}

// leaveOut drops from RECORDS every record of one of KINDS, answering what
// is left and, per kind that matched, how many it dropped, in KINDS' order.
func leaveOut(records []LogRecord, kinds []deploystate.IgnoredRecordKind) ([]LogRecord, []LeftOut) {
	counts := make([]int, len(kinds))
	kept := make([]LogRecord, 0, len(records))
	for _, r := range records {
		dropped := false
		for i, k := range kinds {
			if k.Matches(r.Operation, r.Message) {
				counts[i]++
				dropped = true
				break
			}
		}
		if !dropped {
			kept = append(kept, r)
		}
	}
	var left []LeftOut
	for i, k := range kinds {
		if counts[i] > 0 {
			left = append(left, LeftOut{Kind: k, Count: counts[i]})
		}
	}
	return kept, left
}

// IgnoreRecords implements Orchestrator.
func (o *orchestrator) IgnoreRecords(ctx context.Context, ws ids.WorkspaceID, kind deploystate.IgnoredRecordKind) error {
	fields := dlog.Context{dlog.KeyWorkspaceID: string(ws), "operation": kind.Operation, "message_contains": kind.MessageContains, "why": kind.Why}
	if err := o.leadOnly(ctx, ws, fields); err != nil {
		return err
	}
	kind.AddedAt = o.deps.Now()
	if err := o.deps.DB.IgnoreRecordKind(ctx, kind); err != nil {
		o.deps.Log.Global().Error(opDeployCheck, "the kind of record to leave out of the deploy checks could not be recorded", withField(fields, "error", err.Error()))
		return err
	}
	o.deps.Log.Global().Info(opDeployCheck, "the merge queue lead recorded a kind of record the deploy checks leave out", fields)
	return nil
}

// UnignoreRecords implements Orchestrator.
func (o *orchestrator) UnignoreRecords(ctx context.Context, ws ids.WorkspaceID, operation, messageContains string) error {
	fields := dlog.Context{dlog.KeyWorkspaceID: string(ws), "operation": operation, "message_contains": messageContains}
	if err := o.leadOnly(ctx, ws, fields); err != nil {
		return err
	}
	removed, err := o.deps.DB.UnignoreRecordKind(ctx, operation, messageContains)
	if err != nil {
		o.deps.Log.Global().Error(opDeployCheck, "the kind of record the deploy checks leave out could not be withdrawn", withField(fields, "error", err.Error()))
		return err
	}
	o.deps.Log.Global().Info(opDeployCheck, "the merge queue lead withdrew a kind of record the deploy checks leave out", withField(fields, "was_recorded", removed))
	return nil
}

// leadOnly refuses WS unless it is a repository's merge queue lead.
func (o *orchestrator) leadOnly(ctx context.Context, ws ids.WorkspaceID, fields dlog.Context) error {
	// THE TWO MEDIATORS SHARE THE IGNORED KINDS (owner ruling, 2026-11-23):
	// either may record or withdraw one.
	for _, r := range []leadRole{deployRole, productionRole} {
		_, isLead, err := o.queueOfLead(ctx, r.role, ws)
		if err != nil {
			o.deps.Log.Global().Error(opDeployCheck, "could not read whether the workspace changing the ignored records is a lead", withField(r.roleFields(fields), "error", err.Error()))
			return err
		}
		if isLead {
			return nil
		}
	}
	o.deps.Log.Global().Warn(opDeployCheck, "refused a change to the ignored records from a workspace that is no repository's lead", fields)
	return refuse(ArmNotMergeQueueLead, ws, "this workspace is no repository's deploy or repository lead")
}

// DigestSite is one logging site's records in a window: every record one
// operation logged at one level.
type DigestSite struct {
	Level     string
	Operation string
	Count     int
	// Sample is the first of its records, verbatim.
	Sample string
}

// DigestSites groups WINDOW by the site that logged each record: its
// operation and level. A record's MESSAGE is left out of the key on purpose:
// messages carry workspace names, page ids and paths, so one site logging
// about thirty workspaces is one line here, not thirty. The sites are sorted
// errors first, then by count.
func DigestSites(window []LogRecord) []DigestSite {
	type key struct{ level, operation string }
	sites := map[key]*DigestSite{}
	var order []key
	for _, r := range window {
		k := key{strings.ToLower(r.Level), r.Operation}
		site, ok := sites[k]
		if !ok {
			site = &DigestSite{Level: k.level, Operation: r.Operation, Sample: r.Raw}
			sites[k] = site
			order = append(order, k)
		}
		site.Count++
	}
	out := make([]DigestSite, 0, len(order))
	for _, k := range order {
		out = append(out, *sites[k])
	}
	sort.SliceStable(out, func(i, j int) bool {
		if severity(out[i].Level) != severity(out[j].Level) {
			return severity(out[i].Level) > severity(out[j].Level)
		}
		return out[i].Count > out[j].Count
	})
	return out
}

// RenderDigest is the digest file's text: a table of every logging site with
// its count, then one verbatim sample record per site, in the same order.
func RenderDigest(sites []DigestSite, left []LeftOut, since, through time.Time) string {
	var b strings.Builder
	b.WriteString(fmt.Sprintf("Warnings and errors from %s through %s, one line per logging site (level and operation).\n\n",
		since.UTC().Format(time.RFC3339), through.UTC().Format(time.RFC3339)))
	b.WriteString("COUNT  LEVEL  OPERATION\n")
	for _, site := range sites {
		b.WriteString(fmt.Sprintf("%5d  %-5s  %s\n", site.Count, site.Level, site.Operation))
	}
	b.WriteString("\nOne sample record per site, verbatim, in the same order:\n\n")
	for _, site := range sites {
		b.WriteString(site.Sample + "\n")
	}
	if len(left) > 0 {
		b.WriteString("\nLeft out, as kinds of record known to be transient or ignorable (count, operation, message text, why):\n\n")
		for _, l := range left {
			b.WriteString(fmt.Sprintf("%5d  %s  %q  %s\n", l.Count, l.Kind.Operation, l.Kind.MessageContains, l.Kind.Why))
		}
	}
	return b.String()
}

// DigestPath is where the digest of the check REPO's queue owed at OWED is
// written (checkLogPath).
func DigestPath(dir string, repo mergestate.RepoKey, owed time.Time) string {
	return checkLogPath(dir, "deploy_check", repo, owed)
}

// writeDigest writes WINDOW's digest for the check REPO's queue owed at OWED
// and answers its path.
func (o *orchestrator) writeDigest(repo mergestate.RepoKey, window []LogRecord, left []LeftOut, owed, since, through time.Time) (string, error) {
	path := DigestPath(LogsDir(o.deps.StateDir), repo, owed)
	if err := writeLog(path, RenderDigest(DigestSites(window), left, since, through)); err != nil {
		return "", fmt.Errorf("merge: write the check's digest: %w", err)
	}
	return path, nil
}

// sitesBefore is every warning and error site that fired in the span as long
// as SINCE to THROUGH that ended at SINCE, from the log-site tally.
//
// IT IS NEVER READ FROM THE RAW LOGS: the span holds however many records a
// fault that is long over logged in it, and the check of a deploy that did
// nothing wrong failed on 620,000 of them (2026-12-25). The tally keeps one
// row per site and hour. A span older than the tally's oldest row answers no
// site, recorded at INFO: every group then stands as new.
func (o *orchestrator) sitesBefore(ctx context.Context, since, through time.Time) ([]logsites.Site, error) {
	from := since.Add(-through.Sub(since))
	answer, err := o.deps.LogSites.Window(ctx, from, since, deploystate.LogSiteCheckLevel)
	if unrecorded := (*logsites.UnrecordedWindowError)(nil); errors.As(err, &unrecorded) {
		o.deps.Log.Global().Info(opDeployCheck, "the log-site tally keeps no row of the span before the window; every group of the window stands as new",
			dlog.Context{"since": from.UTC().Format(time.RFC3339Nano), "until": since.UTC().Format(time.RFC3339Nano), "oldest_kept": unrecorded.Oldest.UTC().Format(time.RFC3339Nano)})
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("merge: read the log sites of the span before the window: %w", err)
	}
	return answer.Sites, nil
}

// readWindow reads the deploy's window, SINCE through THROUGH, from the raw
// logs, sized by how many records the log-site tally counts in it.
func (o *orchestrator) readWindow(ctx context.Context, repoDir string, since, through time.Time) ([]LogRecord, error) {
	tallied, err := o.deps.LogSites.Window(ctx, since, through, deploystate.LogSiteCheckLevel)
	if err != nil {
		return nil, fmt.Errorf("merge: count the deploy's window: %w", err)
	}
	var expected int64
	for _, site := range tallied.Sites {
		expected += site.Count
	}
	window, err := o.deps.ReadLogs(ctx, repoDir, since, through, expected)
	if err != nil {
		return nil, fmt.Errorf("merge: read the deploy's window: %w", err)
	}
	return window, nil
}

// intakeBrief composes the intake's brief of check M on queue Q, and answers
// the window the check covers.
//
// THE BRIEF STATES THE DEPLOY AND WHAT THE MEDIATOR HAS TO INVESTIGATE IT
// WITH, AND NOTHING IT FOUND (owner ruling, 2026-11-19). The lead reads
// the logs, the metrics and the doctor itself and decides what matters; the
// brief names where they are and what each decision does. The window's
// records are still read and sorted here, for the window the store keeps
// (CheckWindow.Groups), which a decision is judged against.
//
// THE WINDOW IS THE LANDING (windowStart): from when its merge began, never
// from the deploy's start (owner ruling, 2026-11-16: a landing logs between
// its merge and its deploy, and a window from the deploy's start left those
// records unread by every check), to now. The span between landings is the
// production checks' (owner ruling, 2026-11-23). An intake told before,
// whose turn is reattached, is told the window it was told then.
//
// THE WINDOW'S END IS A LOG SITE MARK (wsm.DB.RecordLogSiteMark): the next
// production span starts where this check read to, and the tally reads a
// span from a mark exactly.
func (o *orchestrator) intakeBrief(ctx context.Context, q checkedQueue, m deploystate.DeployCheck) (string, deploystate.CheckWindow, bool, error) {
	now, err := o.deps.DB.RecordLogSiteMark(ctx, o.deps.Now)
	if err != nil {
		return "", deploystate.CheckWindow{}, false, fmt.Errorf("merge: mark where the deploy's window ends: %w", err)
	}
	since, err := o.windowStart(ctx, q.key, m)
	if err != nil {
		return "", deploystate.CheckWindow{}, false, err
	}
	window, err := o.readWindow(ctx, q.repository.Dir, since, now)
	if err != nil {
		return "", deploystate.CheckWindow{}, false, err
	}
	before, err := o.sitesBefore(ctx, since, now)
	if err != nil {
		return "", deploystate.CheckWindow{}, false, err
	}
	// THE KINDS OF RECORD KNOWN TO BE TRANSIENT OR IGNORABLE ARE LEFT OUT
	// (wsm ignoredrecords.go): a window holding only such records holds nothing for the lead.
	kinds, err := o.deps.DB.IgnoredRecordKinds(ctx)
	if err != nil {
		return "", deploystate.CheckWindow{}, false, fmt.Errorf("merge: read the kinds of record the checks leave out: %w", err)
	}
	window, left := leaveOut(window, kinds)
	problems, err := o.deps.DB.DeployProblems(ctx, q.key)
	if err != nil {
		return "", deploystate.CheckWindow{}, false, fmt.Errorf("merge: read the repository's deploy problems: %w", err)
	}
	groups := classifyFindings(SortFindings(window, before), problems)
	gate, gated, err := lastGateReuseBefore(LogsDir(o.deps.StateDir), m.OwedAt)
	if err != nil {
		return "", deploystate.CheckWindow{}, false, err
	}
	gateLog := "none logged one"
	if gated {
		gateLog = "`" + gate.Path + "`"
	}
	// THE DIGEST IS WRITTEN BEFORE THE MEDIATOR IS TOLD, so its first read is
	// one small file rather than every record: each logging site once, with
	// its count and one sample.
	digest, err := o.writeDigest(q.key, window, left, m.OwedAt, since, now)
	if err != nil {
		return "", deploystate.CheckWindow{}, false, err
	}
	// THE QUEUE'S RACE FINDINGS ARE THE CHECK'S INPUT BESIDE ITS WINDOW
	// (owner ruling, 2026-11-25): every open one is the lead's to
	// dispatch, as a problem the deploy caused is.
	races, err := o.deps.DB.RaceFindings(ctx, q.key)
	if err != nil {
		return "", deploystate.CheckWindow{}, false, fmt.Errorf("merge: read the repository's race findings: %w", err)
	}
	brief, err := o.deps.Briefs(BriefDeployIntake, map[string]string{
		"occasion":       RenderOccasion(m.DeployEnding, q.repository.Dir, m.OwedAt, deployCheckVersion(m)),
		"ending":         RenderEnding(m.DeployEnding),
		"window_started": since.UTC().Format(time.RFC3339),
		"gate_log":       gateLog,
		"digest":         digest,
		"race_findings":  RenderRaceFindings(races),
	})
	if err != nil {
		return "", deploystate.CheckWindow{}, false, err
	}
	return brief, deploystate.CheckWindow{Start: since, Through: now, Groups: windowGroups(groups)}, anyOpenRace(races), nil
}

// windowStart is where check M's window starts: the start of the window its
// intake was told, when it was told one. Otherwise the merge queue lead reads
// its LANDING (owner ruling, 2026-11-23): from when the landing began
// (deploystate.DeployCheck.LandingStartedAt), so its merge's own records are read
// (owner ruling, 2026-11-16), and the production checks read the span
// between landings. A window never starts before where REPO's last check
// read to, so two landings that overlap are never read twice. A check of a
// crash has no landing, and reads from where the last check read to, which
// holds the death; its deploy's start when the repository was never checked.
func (o *orchestrator) windowStart(ctx context.Context, repo mergestate.RepoKey, m deploystate.DeployCheck) (time.Time, error) {
	if m.Prompted() {
		told, found, err := o.deps.DB.DeployCheckWindowOf(ctx, repo)
		if err != nil {
			return time.Time{}, fmt.Errorf("merge: read the window the intake was told: %w", err)
		}
		if found {
			return told.Start, nil
		}
		return m.OwedAt, nil
	}
	through, read, err := o.deps.DB.CheckedThrough(ctx, repo)
	if err != nil {
		return time.Time{}, fmt.Errorf("merge: read where the last check read to: %w", err)
	}
	if m.DeployEnding == deploystate.DaemonCrashed {
		if read {
			return through, nil
		}
		return m.OwedAt, nil
	}
	if read && through.After(m.LandingStartedAt) {
		return through, nil
	}
	return m.LandingStartedAt, nil
}

// raceFailureBytes bounds how much of a race finding's failure the brief
// quotes: its end, which names the failing assertion; the artifacts hold all
// of it.
const raceFailureBytes = 1500

// anyOpenRace reports whether one of FINDINGS waits for a dispatch.
func anyOpenRace(findings []deploystate.RaceFinding) bool {
	for _, f := range findings {
		if f.Open() {
			return true
		}
	}
	return false
}

// RenderRaceFindings is the brief's account of the repository's race
// findings: each open one with the merges it failed in, its latest failure
// and its artifacts, then each a dispatch took on and is still at work on.
// A finding whose fix deployed is not listed until it recurs. Each names its
// suite and its test apart, because a test name may itself hold a slash (a Go
// subtest), so `suite/test` cannot be split back into the two names a
// dispatch must give.
func RenderRaceFindings(findings []deploystate.RaceFinding) string {
	var open, atWork []string
	for _, f := range findings {
		switch {
		case f.Open():
			failure := strings.TrimSpace(f.Failure)
			if len(failure) > raceFailureBytes {
				failure = "..." + failure[len(failure)-raceFailureBytes:]
			}
			var b strings.Builder
			b.WriteString(fmt.Sprintf("- %s: failed in %d merge gate(s), last at %s, in %s", renderRaceRef(f.Ref), f.Recurrences, f.LastSeen.UTC().Format(time.RFC3339), strings.Join(f.Merges, ", ")))
			if f.Fixes > 0 {
				b.WriteString(fmt.Sprintf("; it came back after %d deployed fix(es)", f.Fixes))
			}
			b.WriteString(fmt.Sprintf(". Artifacts: `%s`.", f.Artifacts))
			for _, line := range strings.Split(failure, "\n") {
				b.WriteString("\n  > " + line)
			}
			open = append(open, b.String())
		case f.FixedAt == nil:
			atWork = append(atWork, fmt.Sprintf("- %s: taken on at %s, failed in %d merge gate(s)", renderRaceRef(f.Ref), f.TakenOnAt.UTC().Format(time.RFC3339), f.Recurrences))
		}
	}
	if len(open) == 0 && len(atWork) == 0 {
		return "None: no test that failed in a merge gate has passed on the same inputs since the last fix."
	}
	var b strings.Builder
	if len(open) > 0 {
		b.WriteString("Open, each yours to dispatch, or to close on an approval when this deploy fixed it:\n" + strings.Join(open, "\n"))
	}
	if len(atWork) > 0 {
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		b.WriteString("At work, taken on by your earlier dispatch; never dispatch one again:\n" + strings.Join(atWork, "\n"))
	}
	return b.String()
}

// renderRaceRef names a race finding's suite and test apart, each verbatim, as
// a dispatch's race_findings entry gives them.
func renderRaceRef(ref deploystate.RaceFindingRef) string {
	return fmt.Sprintf("suite `%s`, test `%s`", ref.Suite, ref.Test)
}

// RenderOccasion is the brief's first sentence: what the check owed at OWED
// in REPO checks. A check of a deploy names the deploy and the build it
// installed (VERSION); a check of a crash names no deploy, since none ran:
// the daemon restarted because the one before it died without its orderly
// exit.
func RenderOccasion(ending deploystate.DeployEnding, repo string, owed time.Time, version string) string {
	at := owed.UTC().Format(time.RFC3339)
	if ending == deploystate.DaemonCrashed {
		return fmt.Sprintf("No deploy ran: the daemon serving `%s` restarted at %s (%s) because the one before it died without its orderly exit.", repo, at, version)
	}
	return fmt.Sprintf("A deploy of `%s` began at %s (%s).", repo, at, version)
}

// RenderEnding is how the checked deploy ended, as the intake's brief says
// it: a deploy that stopped short is a problem of the deploy itself, its
// records in the window like any other's.
func RenderEnding(ending deploystate.DeployEnding) string {
	switch ending {
	case deploystate.DaemonCrashed:
		return "Find what killed it and fix it: `daemon.boot.predecessor_died` in the digest names the panic and the site it died at."
	case deploystate.DeployFinished:
		return "It finished: every component built and rolled out."
	case deploystate.DeployUnchanged:
		return "It finished, changing nothing."
	case deploystate.DeployStoppedShort:
		return "It STOPPED SHORT of finishing: a build, a restart or a rollout failed or could not finish."
	case "":
		return "How it ended was not recorded."
	}
	panic(fmt.Sprintf("merge: a deploy ending the store never records: %q", ending))
}
