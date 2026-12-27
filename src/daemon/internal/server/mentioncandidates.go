package server

import (
	"sync"

	frontendv1 "zettel/proto/frontend/v1"
	workspacev1 "zettel/proto/workspace/v1"
	"zettel/protohelpers/rosterwalk"

	"zettel/daemon/internal/sidebarapi"
)

// mentionCandidates is every workspace a mention may name in one state of the
// roster, held ONCE FOR ALL VIEWERS. What differs by viewer, its own workspace,
// its repository and the clock, is settled when a viewer's targets are resolved
// from it (targets). Nothing in it changes once it is made.
type mentionCandidates struct {
	// push and merged are what the candidates were made from.
	push   *frontendRoster
	merged *sidebarapi.MergedMentions

	// live is the workspaces stream's, and closed the closed ones that carry a
	// close record, both in the order targets states. Each by-name map groups
	// its list's named candidates, in the list's order.
	live, closed             []*mentionCandidate
	liveByName, closedByName map[string][]*mentionCandidate
	// made is every target of live and closed, by what it states, so the next
	// state of the roster keeps the target of a workspace that did not change
	// (candidatesOf).
	made map[mentionFacts]*frontendv1.WorkspaceMentionTarget
}

// mentionFacts is everything one target states.
type mentionFacts struct {
	id, dir, name, repository string
	closed                    bool
}

// mentionCandidate is one workspace a mention may name.
type mentionCandidate struct {
	// target is the message every viewer this candidate is a target of is
	// sent.
	target *frontendv1.WorkspaceMentionTarget
	// closed is whether the workspace is closed, and closedAtMs then when.
	closed     bool
	closedAtMs int64
}

func (c *mentionCandidate) id() string         { return c.target.GetWorkspace().GetId() }
func (c *mentionCandidate) name() string       { return c.target.GetName().GetText() }
func (c *mentionCandidate) repository() string { return c.target.GetRepository().GetName() }

// mentionBoard holds the candidates of the roster last asked about, for every
// viewer: seven open pages told of one roster make its candidates once
// (2026-12-26: each held a rendering of every merged row for itself, 27 MB of
// 110 MB of live heap).
type mentionBoard struct {
	// merged answers the roster's merged mentions
	// (sidebar.Resolver.MergedMentions).
	merged func() *sidebarapi.MergedMentions

	// mu is held while candidates are made, and ONLY A VIEWER'S MENTIONS WAIT
	// ON IT, each for the very candidates being made. Making them reads the
	// push and the merged mentions, both already in memory, and nothing else.
	mu   sync.Mutex
	held *mentionCandidates
}

// candidates answers PUSH's candidates, made at the first ask for it and at
// the first after the merged mentions changed.
func (b *mentionBoard) candidates(push *frontendRoster) *mentionCandidates {
	merged := b.merged()
	if merged == nil {
		// The roster topic delivered PUSH, so the resolver holds a registry.
		panic("mention candidates: the roster topic delivered a push the resolver says it holds no registry for")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.held == nil || b.held.push != push || b.held.merged != merged {
		b.held = candidatesOf(push, merged, b.held)
	}
	return b.held
}

// candidatesOf makes the candidates of PUSH, a whole roster push, beside
// MERGED, the merged workspaces no stream of it carries. A workspace BEFORE
// (nil for none) states just the same way keeps BEFORE's target, so a viewer
// still holding an older set shares its messages with this one.
func candidatesOf(push *frontendRoster, merged *sidebarapi.MergedMentions, before *mentionCandidates) *mentionCandidates {
	c := &mentionCandidates{push: push, merged: merged, made: map[mentionFacts]*frontendv1.WorkspaceMentionTarget{}}
	roster := push.GetWorkspaces()
	for _, open := range rosterwalk.OpenRows(roster) {
		c.live = append(c.live, c.candidate(rowFacts(open.GetRow(), false), 0, before))
	}
	for _, row := range rosterwalk.BacklogRows(roster) {
		c.live = append(c.live, c.candidate(rowFacts(row, false), 0, before))
	}
	for _, m := range merged.Mentions {
		facts := mentionFacts{id: string(m.ID), dir: m.Dir, name: m.Name, repository: m.Repository, closed: true}
		c.closed = append(c.closed, c.candidate(facts, m.ClosedAtMs, before))
	}
	for _, row := range rosterwalk.ClosedRows(push.GetFinished()) {
		if row.Finish != nil {
			c.closed = append(c.closed, c.candidate(rowFacts(row, true), row.GetFinish().GetAtMs(), before))
		}
	}
	c.liveByName, c.closedByName = candidatesByName(c.live), candidatesByName(c.closed)
	return c
}

// rowFacts reads the facts of ROW's target.
func rowFacts(row *frontendv1.RosterRow, closed bool) mentionFacts {
	ref := row.GetWorkspace().GetWorkspace()
	return mentionFacts{id: ref.GetId(), dir: ref.GetDir(), name: row.GetName().GetText(),
		repository: row.GetRepository().GetName(), closed: closed}
}

// candidate answers the candidate FACTS describe, closed at CLOSEDATMS when it
// is closed, with BEFORE's target when BEFORE made one of the same facts.
func (c *mentionCandidates) candidate(facts mentionFacts, closedAtMs int64, before *mentionCandidates) *mentionCandidate {
	var target *frontendv1.WorkspaceMentionTarget
	if before != nil {
		target = before.made[facts]
	}
	if target == nil {
		target = facts.target()
	}
	c.made[facts] = target
	return &mentionCandidate{target: target, closed: facts.closed, closedAtMs: closedAtMs}
}

// target is the message F describes.
func (f mentionFacts) target() *frontendv1.WorkspaceMentionTarget {
	target := &frontendv1.WorkspaceMentionTarget{
		Name:      &frontendv1.WorkspaceMentionName{Text: f.name},
		Workspace: &workspacev1.WorkspaceRef{Id: f.id, Dir: f.dir},
	}
	if f.repository != "" {
		target.Repository = &frontendv1.WorkspaceMentionRepository{Name: f.repository}
	}
	if f.closed {
		target.Standing = &frontendv1.WorkspaceMentionTarget_Finished{Finished: &frontendv1.WorkspaceMentionTargetFinished{}}
	} else {
		target.Standing = &frontendv1.WorkspaceMentionTarget_Open{Open: &frontendv1.WorkspaceMentionTargetOpen{}}
	}
	return target
}

// candidatesByName groups the named ones of CANDIDATES by name, each group in
// their order.
func candidatesByName(candidates []*mentionCandidate) map[string][]*mentionCandidate {
	byName := make(map[string][]*mentionCandidate, len(candidates))
	for _, candidate := range candidates {
		if name := candidate.name(); name != "" {
			byName[name] = append(byName[name], candidate)
		}
	}
	return byName
}
