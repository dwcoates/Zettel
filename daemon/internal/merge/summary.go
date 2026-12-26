package merge

import (
	"context"
	"fmt"

	"zettel/daemon/internal/dirpath"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/semver"
	"zettel/daemon/internal/state/mergestate"
	"zettel/daemon/internal/state/workspacestate"
	"zettel/logging/logsite"
)

// Summary implements Orchestrator: each scoped repository's SummaryFacts.
func (o *orchestrator) Summary(ctx context.Context, scope *RepositoryScope) ([]SummaryFacts, error) {
	const op = "daemon.merge.summary"
	statuses, err := o.Status(ctx, scope)
	if err != nil {
		return nil, err
	}
	out := make([]SummaryFacts, 0, len(statuses))
	for _, status := range statuses {
		facts, err := o.summaryOf(ctx, status)
		if err != nil {
			o.deps.Log.Global().Error(op, "could not read the facts of a repository's merge queue summary", dlog.WithCause(dlog.Context{"repository": string(status.Repository.ID)}, err))
			return nil, fmt.Errorf("merge: reading the summary facts of %s: %w", status.Repository.ID, err)
		}
		out = append(out, facts)
	}
	return out, nil
}

// summaryOf reads one queue's SummaryFacts, STATUS being its status now.
func (o *orchestrator) summaryOf(ctx context.Context, status QueueStatus) (SummaryFacts, error) {
	key := status.Queue.Repo
	facts := SummaryFacts{Status: status}
	var err error
	if facts.Pause, err = o.deps.DB.MergeQueuePause(ctx, key); err != nil {
		return facts, fmt.Errorf("reading the queue's pause: %w", err)
	}
	if facts.DeployHold, err = o.deps.DB.DeployHoldOf(ctx, key); err != nil {
		return facts, fmt.Errorf("reading the deploy hold: %w", err)
	}
	stored, err := o.deps.DB.MergeQueue(ctx, key)
	if err != nil {
		return facts, fmt.Errorf("reading the queue's entries: %w", err)
	}
	byWorkspace := make(map[ids.WorkspaceID]mergestate.MergeQueueEntry, len(stored))
	for _, entry := range stored {
		byWorkspace[entry.Workspace] = entry
	}
	add := func(member QueueMember, out bool) SummaryEntry {
		entry := byWorkspace[member.Workspace]
		e := SummaryEntry{Member: member, Out: out, EnqueuedAt: entry.EnqueuedAt, ColdGated: entry.ColdGated, Disabled: entry.Disabled, Version: entry.Source.Version}
		if entry.HeldBehind() {
			e.WaitsOnName = entry.WaitsOnName
		}
		if entry.Clock.Phase == mergestate.MergeClockActive {
			e.ActiveSince = entry.Clock.Since
		}
		facts.Entries = append(facts.Entries, e)
		return e
	}
	for _, member := range status.Queue.Members {
		e := add(member, false)
		if member.Started && member.Step != "" && facts.Active == nil {
			active, err := o.summaryActive(ctx, status.Repository, e)
			if err != nil {
				return facts, err
			}
			facts.Active = active
		}
	}
	for _, member := range status.Queue.Remediating {
		add(member, true)
	}
	return facts, nil
}

// summaryActive reads the repairs and the version of the merge running in
// ENTRY. A version that cannot be told is the answer's own fact (VersionErr),
// logged at ERROR, and never fails the summary.
func (o *orchestrator) summaryActive(ctx context.Context, repository workspacestate.Repository, entry SummaryEntry) (*SummaryActive, error) {
	active := &SummaryActive{SummaryEntry: entry}
	stored, found, err := o.deps.DB.MergeProgressOf(ctx, entry.Member.Workspace)
	if err != nil {
		return nil, fmt.Errorf("reading the progress of %s: %w", entry.Member.Name, err)
	}
	if !found {
		return active, nil
	}
	doc, err := decodeProgress(stored)
	if err != nil {
		return nil, err
	}
	active.FixAttempts, active.ConflictAttempts = doc.FixAttempt, doc.ConflictAttempts
	active.FailingSuites, active.ConflictFiles = doc.FailingSuites, doc.ConflictFiles
	o.forecastVersion(ctx, repository, doc, active)
	return active, nil
}

// forecastVersion sets the tag the merge of DOC will create on ACTIVE, by the
// rule its landing tags it by (semver.PartFor), over what its branch brings to
// the main branch as it stands now. A merge that will not be tagged, or that
// has landed already, has no forecast.
func (o *orchestrator) forecastVersion(ctx context.Context, repository workspacestate.Repository, doc progressDoc, active *SummaryActive) {
	const op = "daemon.merge.summary_active"
	if doc.Outcome != nil && doc.Outcome.Landed != "" {
		return
	}
	fields := dlog.Context{"repository": string(repository.ID), dlog.KeyWorkspaceID: string(active.Member.Workspace), "dir": repository.Dir, "branch": repository.DefaultBranch}
	fault := func(message logsite.Message, err error) {
		active.VersionErr = err
		o.deps.Log.Global().Log(dlog.LevelError, op, message, dlog.WithCause(fields, err))
	}
	if !dirpath.Same(doc.Subject.TargetDir, repository.Dir) {
		return
	}
	cfg, err := o.deps.DeployConfig.Load(repository.Dir)
	if err != nil {
		fault(logsite.Msg("could not read whether the repository versions its landings, so the active merge's version cannot be told"), err)
		return
	}
	if (deployTarget{cfg: cfg}).localMerge().GetVersionTag() == nil {
		return
	}
	reachable, err := o.deps.Git.TagsMerged(ctx, repository.Dir, repository.DefaultBranch)
	if err != nil {
		fault(logsite.Msg("could not read the version tags the active merge's version counts from"), err)
		return
	}
	previous, ok := semver.Highest(reachable)
	if !ok {
		fault(logsite.Msg("no version tag is reachable, so the active merge's version cannot be told"), fmt.Errorf("no version tag is reachable from %s", repository.DefaultBranch))
		return
	}
	part, err := versionPartOf(ctx, o.deps.Git, repository.Dir, repository.DefaultBranch+"..."+doc.Subject.Branch, active.Version != nil && active.Version.Major)
	if err != nil {
		fault(logsite.Msg("could not read what the active merge's branch changes, so its version cannot be told"), err)
		return
	}
	active.NextVersion = previous.Next(part).String()
}
