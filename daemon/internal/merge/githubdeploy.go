package merge

import (
	"cmp"
	"context"
	"slices"

	"zettel/daemon/internal/mergeapi"
	"zettel/daemon/internal/mergefacts"
	frontendv1 "zettel/proto/frontend/v1"
	"zettel/shared/dlog"
	"zettel/shared/ids"
)

// githubFacts are the merge facts a GitHub standing draws.
func githubFacts(d GithubDeployment) MergeFacts {
	return MergeFacts{State: StateMerging, Step: mergefacts.StepGithubMergeQueue, QueuedAt: d.QueuedAt, GithubPlace: d.Place, GithubTotal: d.Total}
}

// byWorkspace keys DEPLOYMENTS by their owner, each owner at the pull request
// of its nearest to merging: a workspace owning two queued pull requests
// stands once, where it lands first.
func byWorkspace(deployments []GithubDeployment) map[ids.WorkspaceID]GithubDeployment {
	out := make(map[ids.WorkspaceID]GithubDeployment, len(deployments))
	for _, d := range deployments {
		if held, ok := out[d.Workspace]; ok && held.Place <= d.Place {
			continue
		}
		out[d.Workspace] = d
	}
	return out
}

// SetGithubDeployments installs DEPLOYMENTS, WHOLE: every workspace standing
// in a GitHub merge queue. A workspace no longer among them leaves the
// GitHub share. Each workspace whose standing changed is restated on the
// surfaces, and the roster's GitHub share is restated when any did.
func (o *orchestrator) SetGithubDeployments(ctx context.Context, deployments []GithubDeployment) {
	const op = "daemon.merge.github_deployments"
	next := byWorkspace(deployments)
	o.mu.Lock()
	prev := o.github
	o.github = next
	o.mu.Unlock()
	var changed []ids.WorkspaceID
	for ws, d := range next {
		if held, ok := prev[ws]; !ok || held != d {
			changed = append(changed, ws)
		}
	}
	for ws := range prev {
		if _, ok := next[ws]; !ok {
			changed = append(changed, ws)
		}
	}
	if len(changed) == 0 {
		return
	}
	slices.Sort(changed)
	for _, ws := range changed {
		// A WORKSPACE THAT LEFT GITHUB'S QUEUE with no merge of its own here
		// has no merge any more.
		if _, still := next[ws]; !still {
			if facts, ok := o.Facts(ws); !ok || (facts.State != StateQueued && facts.State != StateMerging) {
				o.recordForgotten(ctx, ws)
			}
		}
		o.surface(ws)
	}
	o.deps.Sidebar.SetGithubQueue(githubQueue(next))
	o.deps.Log.Global().Info(op, "the workspaces standing in GitHub merge queues changed; their statuses and the merge queue were restated",
		dlog.Context{"changed": ids.Strings(changed), "standing": len(next)})
}

// githubQueue is the roster's GitHub share of STANDING, in queue order.
func githubQueue(standing map[ids.WorkspaceID]GithubDeployment) []mergeapi.GithubQueueEntry {
	out := make([]mergeapi.GithubQueueEntry, 0, len(standing))
	for _, d := range standing {
		out = append(out, mergeapi.GithubQueueEntry{Workspace: d.Workspace, Place: d.Place, Total: d.Total})
	}
	slices.SortFunc(out, func(a, b mergeapi.GithubQueueEntry) int {
		if a.Place != b.Place {
			return a.Place - b.Place
		}
		return cmp.Compare(a.Workspace, b.Workspace)
	})
	return out
}

// surfaceFacts is THE ONE COMPOSITION of what the surfaces draw for WS: the
// merge the orchestrator runs for it, while one is in line or running;
// otherwise the merge queue lead's direct finish under way; otherwise its
// GitHub standing, which is newer than any merge that already failed or
// landed; otherwise the orchestrator's last facts, or no merge.
func (o *orchestrator) surfaceFacts(ws ids.WorkspaceID) MergeFacts {
	o.mu.Lock()
	defer o.mu.Unlock()
	facts, ok := o.facts[ws]
	if ok && (facts.State == StateQueued || facts.State == StateMerging) {
		return facts
	}
	if f, finishing := o.finishing[ws]; finishing {
		return MergeFacts{State: StateMerging, Step: f.step}
	}
	if d, standing := o.github[ws]; standing {
		return githubFacts(d)
	}
	if ok {
		return facts
	}
	return MergeFacts{State: "none"}
}

// surface installs WS's composed facts on every surface that draws them. The
// footer and the roster read the SAME value, so they can never disagree. One
// composition of WS is handed over at a time, so the last one handed over is
// the last one composed.
//
// A BATCH'S MEDIATOR HAS NO MERGE FACTS OF ITS OWN and its row alone draws the
// batch's status, so a change of a batch member's record surfaces it too.
func (o *orchestrator) surface(ws ids.WorkspaceID) {
	record := o.surfaceOne(ws)
	if mediator := ids.WorkspaceID(record.GetMediator().GetRef().GetId()); mediator != "" && mediator != ws {
		o.surfaceOne(mediator)
	}
}

// surfaceOne surfaces WS alone and answers the record it was drawn with.
func (o *orchestrator) surfaceOne(ws ids.WorkspaceID) *frontendv1.MergeRecord {
	defer o.surfacing.Lock(ws)()
	facts := o.surfaceFacts(ws)
	// RECORDED BEFORE ANY SURFACE IS TOLD (record.go).
	facts.Record = o.recordFacts(context.Background(), ws, facts)
	o.footerSetMerge(ws, facts)
	o.deps.Sidebar.SetMerge(ws, facts)
	// THE BUBBLE'S HEAD DRAWS THE RECORD TOO, so it is restated with it; a
	// head drawn exactly as it stands writes nothing.
	if facts.Record != nil && !o.restateHead(ws, headRecord) {
		o.restateStoredHead(context.Background(), ws, facts.Record)
	}
	return facts.Record
}
