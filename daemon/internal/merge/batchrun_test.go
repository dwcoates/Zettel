package merge

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	conversationv1 "zettel/proto/conversation/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/gitclient"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/promptqueue"
	"zettel/daemon/internal/semver"
	"zettel/daemon/internal/wsm"
)

// batchTree models the history a batch is made in: the main branch and the
// lead's worktree, each at a commit that contains others. Its fields are read
// and written under the fake git's lock.
type batchTree struct {
	leadDir, leadBranch string
	main, lead          string
	// contains is what each commit holds beside itself.
	contains map[string][]string
	// conflicts has the merge of a commit conflict over these files, once.
	conflicts map[string][]string
	// standing is the commit whose conflicted merge is not concluded.
	standing string
	merged   []string
	kept     []string
	made     int
}

func (t *batchTree) head(dir, ref string) (string, bool) {
	if ref == t.leadBranch {
		return t.lead, true
	}
	if ref != "HEAD" {
		return "", false
	}
	if dir == t.leadDir {
		return t.lead, true
	}
	return t.main, true
}

func (t *batchTree) holds(dir, ancestor, descendant string) bool {
	if sha, ok := t.head(dir, descendant); ok {
		descendant = sha
	}
	return ancestor == descendant || slices.Contains(t.contains[descendant], ancestor)
}

// commit makes the commit holding PARENTS and all they hold.
func (t *batchTree) commit(parents ...string) string {
	t.made++
	sha := fmt.Sprintf("made-%d", t.made)
	for _, p := range parents {
		t.contains[sha] = append(append(t.contains[sha], p), t.contains[p]...)
	}
	return sha
}

func (t *batchTree) merge(commit string) gitclient.MergeOutcome {
	t.merged = append(t.merged, commit)
	if files := t.conflicts[commit]; len(files) > 0 {
		delete(t.conflicts, commit)
		t.standing = commit
		return gitclient.MergeOutcome{Conflicted: files}
	}
	t.lead = t.commit(t.lead, commit)
	return gitclient.MergeOutcome{Landed: &gitclient.Commit{SHA: t.lead}}
}

// conclude is the lead committing its repair, the conflicted merge included.
func (t *batchTree) conclude() {
	if t.standing != "" {
		t.lead = t.commit(t.lead, t.standing)
		t.standing = ""
		return
	}
	t.lead = t.commit(t.lead)
}

// batching is a harness whose repository's queue lands its merges in batches: the
// lead is "ws-fixer", and each of NAMES a waiting merge of workspace "ws-NAME" on
// branch NAME, at commit "NAME-1", front first.
func batching(t *testing.T, names ...string) *harness {
	t.Helper()
	h := checked(t)
	checks := h.config.DeployChecks
	h.config = localMergeConfig()
	h.config.DeployChecks = checks
	h.briefs[BriefBatchChoose] = []string{"new", "left", "waiting", "must"}
	h.briefs[BriefBatchChooseAgain] = []string{"waiting"}
	h.briefs[BriefBatchConflict] = []string{"attempt", "max_attempts", "kept", "with", "files", "held"}
	h.briefs[BriefBatchTestsFailed] = []string{"attempt", "max_attempts", "kept", "merges", "failing_tests", "archive_path"}
	h.briefs[BriefBatchFailed] = []string{"attempt", "max_attempts", "kept", "merges", "step", "why"}
	h.briefs[BriefBatchAgain] = []string{"merges", "stands"}
	withLead(t, h)
	h.register("ws-fixer", "merge-queue")
	asMergeQueueLead(h, "ws-fixer")
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		for _, r := range h.logs.Records() {
			if r.Level != "debug" {
				t.Logf("%s %s: %s %v", r.Level, r.Operation, r.Message, r.Context)
			}
		}
	})
	key := scopedKey(h)
	h.git.mu.Lock()
	h.git.mainWorktrees = map[string]string{h.sourceD: h.targetD, h.repoRoot: h.targetD}
	h.git.tree = &batchTree{leadDir: h.sourceD, leadBranch: h.db.workspaces["ws-fixer"].Branch, main: "main-0", lead: "main-0", contains: map[string][]string{}, conflicts: map[string][]string{}}
	h.git.mu.Unlock()
	for _, name := range names {
		waits(t, h, name)
	}
	h.hooks.onRun = func(argv []string) {
		if !strings.HasSuffix(argv[1], landDirectScript) && !strings.HasSuffix(argv[0], landDirectScript) || h.hooks.exits["feature"] != 0 {
			return
		}
		h.git.mu.Lock()
		h.git.tree.main = h.git.tree.commit(h.git.tree.main, argv[3])
		h.git.mu.Unlock()
	}
	if _, err := h.db.UpdateQueueBatching(context.Background(), key, h.clock(), func(m *wsm.QueueBatching) error { m.Enabled = true; return nil }); err != nil {
		t.Fatal(err)
	}
	return h
}

// waits puts the merge of a new workspace "ws-NAME" at the back of the line.
func waits(t *testing.T, h *harness, name string) {
	t.Helper()
	ws := ids.WorkspaceID("ws-" + name)
	h.registerOther(ws, name, name)
	h.git.mu.Lock()
	h.git.refs["refs/heads/"+name] = name + "-1"
	h.git.refs[name] = name + "-1"
	h.git.mu.Unlock()
	at := h.clock()
	h.db.mu.Lock()
	defer h.db.mu.Unlock()
	key := scopedKey(h)
	h.db.queues[key] = append(h.db.queues[key], wsm.MergeQueueEntry{Repo: key, Workspace: ws, State: wsm.MergeQueued, EnqueuedAt: at,
		Source: wsm.MergeSource{Kind: wsm.MergeSourceOwnBranch, Branch: name, Version: &wsm.VersionIncrement{Part: semver.Patch, ChangelogLine: "adds " + name + "."}}})
}

// entry changes the queue entry of merge NAME.
func entry(h *harness, name string, change func(*wsm.MergeQueueEntry)) {
	h.db.mu.Lock()
	defer h.db.mu.Unlock()
	line := h.db.queues[scopedKey(h)]
	for i := range line {
		if line[i].Workspace == ids.WorkspaceID("ws-"+name) {
			change(&line[i])
		}
	}
}

// modeOf reads the queue's batching mode.
func batchingOf(t *testing.T, h *harness) wsm.QueueBatching {
	t.Helper()
	mode, err := h.db.QueueBatchingOf(context.Background(), scopedKey(h))
	if err != nil {
		t.Fatal(err)
	}
	return mode
}

// setMode changes the queue's batching mode.
func setMode(t *testing.T, h *harness, change func(*wsm.QueueBatching)) {
	t.Helper()
	if _, err := h.db.UpdateQueueBatching(context.Background(), scopedKey(h), h.clock(), func(m *wsm.QueueBatching) error { change(m); return nil }); err != nil {
		t.Fatal(err)
	}
}

// leadAnswers has the lead act on each brief of a batch in its turn: ACTS by the
// brief's name, each run once and then the last again.
func leadAnswers(h *harness, acts map[string][]func()) {
	h.queue.onSubmit = func(sub promptqueue.Submission) {
		if sub.WS != "ws-fixer" {
			return
		}
		brief := strings.Fields(submittedText(sub))[0]
		queue := acts[brief]
		if len(queue) == 0 {
			return
		}
		if len(queue) > 1 {
			acts[brief] = queue[1:]
		}
		queue[0]()
	}
}

// chooses answers a request for a batch with NAMES.
func chooses(t *testing.T, h *harness, names ...string) func() {
	return func() {
		if err := h.o.ChooseBatch(context.Background(), "ws-fixer", names, "they belong together"); err != nil {
			t.Errorf("ChooseBatch: %v", err)
		}
	}
}

// repairs commits the lead's repair and hands the batch back.
func repairs(t *testing.T, h *harness) func() {
	return func() {
		h.git.mu.Lock()
		h.git.tree.conclude()
		h.git.mu.Unlock()
		if err := h.o.RepairBatch(context.Background(), "ws-fixer"); err != nil {
			t.Errorf("RepairBatch: %v", err)
		}
	}
}

// briefsTo names the briefs the lead was given, in order.
func briefsTo(h *harness) []string {
	var out []string
	for _, sub := range submissionsTo(h, "ws-fixer", "") {
		out = append(out, strings.Fields(submittedText(sub))[0])
	}
	return out
}

// landedMerges names the merges recorded as landed through the queue.
func landedMerges(t *testing.T, h *harness) []string {
	t.Helper()
	window, err := h.o.Landings(context.Background(), RepositoryScope{ID: theRepository}, time.Unix(0, 0), deployStarted.AddDate(1, 0, 0))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, l := range window.ThroughQueue {
		out = append(out, l.WorkspaceName)
	}
	slices.Sort(out)
	return out
}

// queuedNames are the workspaces in the harness's line.
func queuedNames(h *harness) []string {
	h.db.mu.Lock()
	defer h.db.mu.Unlock()
	var out []string
	for _, e := range h.db.queues[scopedKey(h)] {
		out = append(out, strings.TrimPrefix(string(e.Workspace), "ws-"))
	}
	return out
}

func round(h *harness) { h.o.startBatchRound(scopedKey(h)) }

func TestABatchIsTestedOnceLandsOnceAndDeploysOnce(t *testing.T) {
	// Arrange
	h := batching(t, "alpha", "beta", "gamma")
	leadAnswers(h, map[string][]func(){BriefBatchChoose: {chooses(t, h, "beta", "alpha")}})

	// Act
	round(h)

	// Assert
	if got := h.git.tree.merged; !slices.Equal(got, []string{"beta-1", "alpha-1"}) {
		t.Fatalf("merged %v, want the batch in the lead's order", got)
	}
	if len(h.runner.argv) != 1 || len(h.hooks.runs) != 1 || h.rollout.fired != 1 {
		t.Fatalf("gates %d, landings %d, rollouts %d; want one of each", len(h.runner.argv), len(h.hooks.runs), h.rollout.fired)
	}
	if argv := h.hooks.runs[0].argv; argv[5] != "patch" || argv[6] != "adds beta; adds alpha" {
		t.Fatalf("landed with %v, want one patch naming both changes", argv)
	}
	if got := landedMerges(t, h); !slices.Equal(got, []string{"alpha", "beta"}) {
		t.Fatalf("recorded landings %v, want each merge of the batch through the queue", got)
	}
	if mode := batchingOf(t, h); !mode.Batch.Landed() || mode.PassedOver["ws-alpha"] != 0 {
		t.Fatalf("mode %+v, want the batch landed", mode)
	}
	if got := queuedNames(h); !slices.Equal(got, []string{"alpha", "beta", "gamma"}) {
		t.Fatalf("queue %v, want its merges in line until each concludes", got)
	}
}

func TestALandedBatchsMergesConcludeWhileItsDeployHoldsTheQueue(t *testing.T) {
	// Arrange
	h := batching(t, "alpha", "beta", "gamma")
	leadAnswers(h, map[string][]func(){BriefBatchChoose: {chooses(t, h, "beta", "alpha")}})
	kicked := 0
	h.o.onKick = func(wsm.RepoKey) { kicked++ }
	round(h)
	if held, err := h.o.queueHeld(context.Background(), scopedKey(h)); err != nil || !held || kicked == 0 {
		t.Fatalf("held %v (%v), kicked %d times; want the batch's deploy holding the queue, and its landing offering its merges", held, err, kicked)
	}

	// Act
	for range 3 {
		if _, err := h.o.pumpOnce(context.Background(), scopedKey(h)); err != nil {
			t.Fatal(err)
		}
	}

	// Assert
	if got := queuedNames(h); !slices.Equal(got, []string{"gamma"}) {
		t.Fatalf("queue %v, want only the merge the batch did not carry", got)
	}
	if len(h.runner.argv) != 1 || len(h.hooks.runs) != 1 {
		t.Fatalf("gates %d, landings %d; want the batch's own alone", len(h.runner.argv), len(h.hooks.runs))
	}
}

func TestTheRosterIsToldABatchsMergesLandedAsItLands(t *testing.T) {
	// Arrange
	h := batching(t, "alpha", "beta", "gamma")
	leadAnswers(h, map[string][]func(){BriefBatchChoose: {chooses(t, h, "beta", "alpha")}})

	// Act
	round(h)

	// Assert
	told := h.sidebar.lastQueueTold()
	if !slices.Equal(told.Landed, []ids.WorkspaceID{"ws-beta", "ws-alpha"}) || told.LandedAt.IsZero() {
		t.Fatalf("the roster was told %v landed at %v, want the batch's merges from its landing", told.Landed, told.LandedAt)
	}
	if mode := batchingOf(t, h); !mode.Batch.LandedAt.Equal(told.LandedAt) {
		t.Fatalf("the batch landed at %v, the roster was told %v", mode.Batch.LandedAt, told.LandedAt)
	}
}

func TestAConflictInABatchIsTheLeadsToResolve(t *testing.T) {
	// Arrange
	h := batching(t, "alpha", "beta")
	h.git.tree.conflicts["beta-1"] = []string{"lisp/a.el", "lisp/b.el"}
	leadAnswers(h, map[string][]func(){BriefBatchChoose: {chooses(t, h, "alpha", "beta")}, BriefBatchConflict: {repairs(t, h)}})

	// Act
	round(h)

	// Assert
	if got := briefsTo(h); !slices.Equal(got, []string{BriefBatchChoose, BriefBatchConflict}) {
		t.Fatalf("briefs %v, want the conflict handed to the lead", got)
	}
	if len(submissionsTo(h, "ws-beta", "")) != 0 {
		t.Fatal("the conflicting merge's own workspace was prompted")
	}
	values := h.briefValues[len(h.briefValues)-1]
	if values["with"] != "beta" || values["held"] != "alpha" || values["files"] != "- lisp/a.el\n- lisp/b.el" || values["attempt"] != "1" {
		t.Fatalf("brief values %v, want the merge, its files and what the worktree holds", values)
	}
	if sub := submissionsTo(h, "ws-fixer", BriefBatchConflict)[0]; sub.Origin != conversationv1.PromptOrigin_PROMPT_ORIGIN_MERGE_CONFLICT_REPAIR {
		t.Fatalf("origin %v, want a conflict repair", sub.Origin)
	}
	if got := landedMerges(t, h); !slices.Equal(got, []string{"alpha", "beta"}) {
		t.Fatalf("landed %v, want both after the repair", got)
	}
}

func TestABatchsFailingTestsAreTheLeadsToFix(t *testing.T) {
	// Arrange
	h := batching(t, "alpha", "beta")
	h.runner.runs = []scriptedRun{{Output: "FAIL", Code: 1}, {}}
	leadAnswers(h, map[string][]func(){BriefBatchChoose: {chooses(t, h, "alpha", "beta")}, BriefBatchTestsFailed: {repairs(t, h)}})

	// Act
	round(h)

	// Assert
	if got := briefsTo(h); !slices.Equal(got, []string{BriefBatchChoose, BriefBatchTestsFailed}) {
		t.Fatalf("briefs %v, want the failing suite handed to the lead", got)
	}
	if got := h.briefValues[len(h.briefValues)-1]["merges"]; got != "alpha, beta" {
		t.Fatalf("merges %q, want the whole batch named", got)
	}
	if len(submissionsTo(h, "ws-alpha", ""))+len(submissionsTo(h, "ws-beta", "")) != 0 {
		t.Fatal("a merge's own workspace was prompted")
	}
	if got := landedMerges(t, h); len(got) != 2 || len(h.runner.argv) != 2 {
		t.Fatalf("landed %v after %d gates, want both after a second gate", got, len(h.runner.argv))
	}
}

func TestAMergeTheLeadDropsLeavesTheQueueAndTheRestLands(t *testing.T) {
	// Arrange
	h := batching(t, "alpha", "beta")
	h.git.tree.conflicts["beta-1"] = []string{"a.go"}
	leadAnswers(h, map[string][]func(){BriefBatchChoose: {chooses(t, h, "alpha", "beta")}, BriefBatchConflict: {func() {
		if err := h.o.DropFromBatch(context.Background(), "ws-fixer", "beta", "it undoes alpha"); err != nil {
			t.Errorf("DropFromBatch: %v", err)
		}
	}}})

	// Act
	round(h)

	// Assert
	if got := landedMerges(t, h); !slices.Equal(got, []string{"alpha"}) {
		t.Fatalf("landed %v, want the rest of the batch", got)
	}
	if got := queuedNames(h); !slices.Equal(got, []string{"alpha"}) {
		t.Fatalf("queue %v, want the dropped merge off it", got)
	}
	if h.git.tree.standing != "" {
		t.Fatal("the dropped merge's conflict still stands in the worktree")
	}
}

func TestABatchNobodyRepairsIsTakenApart(t *testing.T) {
	// Arrange: the lead ends both turns with no answer.
	h := batching(t, "alpha", "beta")
	h.runner.runs = []scriptedRun{{Output: "FAIL", Code: 1}}
	leadAnswers(h, map[string][]func(){BriefBatchChoose: {chooses(t, h, "alpha", "beta")}})
	round(h)
	stops := func() {
		if f := finishOf(t, h); f != nil {
			h.o.settleStoppedFix(context.Background(), scopedKey(h), "ws-fixer", dlog.Context{})
		}
	}

	// Act
	stops()

	// Assert
	if got := briefsTo(h); got[len(got)-1] != BriefBatchAgain || finishOf(t, h) == nil {
		t.Fatalf("briefs %v, want the lead asked once more with the batch standing", got)
	}

	// Act
	stops()

	// Assert
	mode := batchingOf(t, h)
	if mode.Batch != nil || !slices.Equal(mode.Alone, []ids.WorkspaceID{"ws-alpha", "ws-beta"}) || finishOf(t, h) != nil {
		t.Fatalf("mode %+v, finish %+v; want the batch gone and each merge to land alone", mode, finishOf(t, h))
	}
	if h.git.tree.lead != h.git.tree.main || len(h.git.tree.kept) != 1 {
		t.Fatalf("worktree at %s, kept %v; want it back on main with the work kept", h.git.tree.lead, h.git.tree.kept)
	}
	if got := queuedNames(h); len(got) != 2 {
		t.Fatalf("queue %v, want both merges still in line", got)
	}
}

func TestABatchRepairedTooOftenIsTakenApart(t *testing.T) {
	// Arrange: every gate fails.
	h := batching(t, "alpha", "beta")
	h.runner.runs = slices.Repeat([]scriptedRun{{Output: "FAIL", Code: 1}}, 2*MaxFixAttempts)
	leadAnswers(h, map[string][]func(){BriefBatchChoose: {chooses(t, h, "alpha", "beta")}, BriefBatchTestsFailed: {repairs(t, h)}})

	// Act
	round(h)

	// Assert
	failed := 0
	for _, brief := range briefsTo(h) {
		if brief == BriefBatchTestsFailed {
			failed++
		}
	}
	if mode := batchingOf(t, h); failed != MaxFixAttempts || len(mode.Alone) != 2 || mode.Batch != nil {
		t.Fatalf("%d repairs, mode %+v; want %d and the batch taken apart", failed, mode, MaxFixAttempts)
	}
}

func TestAMergeThatFailsAloneLeavesTheQueue(t *testing.T) {
	// Arrange
	h := batching(t, "alpha")
	h.runner.runs = slices.Repeat([]scriptedRun{{Output: "FAIL", Code: 1}}, 2*MaxFixAttempts)
	leadAnswers(h, map[string][]func(){BriefBatchTestsFailed: {repairs(t, h)}})

	// Act
	round(h)

	// Assert
	if got := queuedNames(h); len(got) != 0 {
		t.Fatalf("queue %v, want the failed merge off it", got)
	}
	if mode := batchingOf(t, h); mode.Batch != nil || finishOf(t, h) != nil {
		t.Fatalf("mode %+v, want nothing holding the queue", mode)
	}
}

func TestABatchGateGoesBackWhenWhatItPassedChanged(t *testing.T) {
	tests := []struct {
		name    string
		change  func(t *testing.T, h *harness)
		gates   int
		landed  []string
		rebuilt bool
	}{
		{name: "the main branch moved", gates: 2, landed: []string{"alpha", "beta"},
			change: func(t *testing.T, h *harness) { h.git.tree.main = h.git.tree.commit(h.git.tree.main) }},
		{name: "a merge left the queue", gates: 2, landed: []string{"alpha"}, rebuilt: true,
			change: func(t *testing.T, h *harness) {
				key := scopedKey(h)
				h.db.queues[key] = h.db.queues[key][:1]
			}},
		{name: "a branch got a commit on top", gates: 2, landed: []string{"alpha", "beta"},
			change: func(t *testing.T, h *harness) {
				h.git.refs["beta"] = "beta-2"
				h.git.tree.contains["beta-2"] = []string{"beta-1"}
			}},
		{name: "a branch was rewritten", gates: 2, landed: []string{"alpha", "beta"}, rebuilt: true,
			change: func(t *testing.T, h *harness) { h.git.refs["beta"] = "beta-2" }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: it changes while the first gate runs.
			h := batching(t, "alpha", "beta")
			changed := false
			h.runner.before = func() {
				if changed {
					return
				}
				changed = true
				h.git.mu.Lock()
				h.db.mu.Lock()
				tt.change(t, h)
				h.db.mu.Unlock()
				h.git.mu.Unlock()
			}
			leadAnswers(h, map[string][]func(){BriefBatchChoose: {chooses(t, h, "alpha", "beta")}})

			// Act
			round(h)

			// Assert
			if got := landedMerges(t, h); !slices.Equal(got, tt.landed) || len(h.runner.argv) != tt.gates || len(h.hooks.runs) != 1 {
				t.Fatalf("landed %v after %d gates and %d landings, want %v after %d", got, len(h.runner.argv), len(h.hooks.runs), tt.landed, tt.gates)
			}
			if rebuilt := len(h.git.tree.kept) > 0; rebuilt != tt.rebuilt {
				t.Fatalf("kept %v, want brought together anew: %v", h.git.tree.kept, tt.rebuilt)
			}
		})
	}
}

func TestAPausedQueueHoldsItsBatchAtItsStep(t *testing.T) {
	// Arrange: the queue is paused while the gate runs.
	h := batching(t, "alpha", "beta")
	h.runner.before = func() {
		h.db.mu.Lock()
		h.db.paused[scopedKey(h)] = true
		h.db.mu.Unlock()
	}
	leadAnswers(h, map[string][]func(){BriefBatchChoose: {chooses(t, h, "alpha", "beta")}})
	round(h)
	if f := finishOf(t, h); f == nil || f.Step != wsm.RemediationLanding || len(h.hooks.runs) != 0 {
		t.Fatalf("finish %+v with %d landings, want it waiting at its landing", f, len(h.hooks.runs))
	}

	// Act
	err := h.o.Unpause(context.Background(), &RepositoryScope{ID: theRepository})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if got := landedMerges(t, h); len(got) != 2 || len(h.runner.argv) != 1 {
		t.Fatalf("landed %v after %d gates, want the resume to land it", got, len(h.runner.argv))
	}
}

func TestBatchingTurnedOffTakesTheBatchApart(t *testing.T) {
	// Arrange: with the lead for repair.
	h := batching(t, "alpha", "beta")
	h.runner.runs = []scriptedRun{{Output: "FAIL", Code: 1}}
	leadAnswers(h, map[string][]func(){BriefBatchChoose: {chooses(t, h, "alpha", "beta")}})
	round(h)

	// Act
	err := h.o.SetBatching(context.Background(), RepositoryScope{ID: theRepository}, false)
	h.o.settleStoppedFix(context.Background(), scopedKey(h), "ws-fixer", dlog.Context{})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	mode := batchingOf(t, h)
	if mode.Enabled || mode.Batch != nil || len(mode.Alone) != 0 || finishOf(t, h) != nil || len(queuedNames(h)) != 2 {
		t.Fatalf("mode %+v, finish %+v, queue %v; want both merges in line and nothing else", mode, finishOf(t, h), queuedNames(h))
	}
}

func TestALandingThatFailedAfterItsMergeIsCompleted(t *testing.T) {
	// Arrange: the first run of the script merges and then fails.
	h := batching(t, "alpha", "beta")
	land := h.hooks.onRun
	h.hooks.onRun = func(argv []string) {
		if len(h.hooks.runs) == 1 {
			land(argv)
			h.hooks.err = errors.New("cut")
			return
		}
		h.hooks.err = nil
	}
	leadAnswers(h, map[string][]func(){BriefBatchChoose: {chooses(t, h, "alpha", "beta")}})

	// Act
	round(h)

	// Assert
	if got := landedMerges(t, h); len(got) != 2 || len(h.hooks.runs) != 2 {
		t.Fatalf("landed %v after %d landings, want the second run to complete it", got, len(h.hooks.runs))
	}
	if got := briefsTo(h); len(got) != 1 {
		t.Fatalf("briefs %v, want the lead handed nothing", got)
	}
}

func TestAMergeUnderAnotherIdentityIsLeftToTheOrdinaryPath(t *testing.T) {
	// Arrange
	h := batching(t, "alpha")
	h.git.identities = []gitclient.CommitIdentity{{SHA: "alpha-1", Author: gitclient.Identity{Name: "Another"}, Committer: gitclient.Identity{Name: "Another"}}}

	// Act
	round(h)

	// Assert
	if mode := batchingOf(t, h); !slices.Contains(mode.Direct, "ws-alpha") || mode.Batch != nil || len(h.runner.argv) != 0 {
		t.Fatalf("mode %+v after %d gates, want it left to the ordinary path untested", mode, len(h.runner.argv))
	}
}

func TestTheLeadsWordOnARepairIsRefusedWhileItIsNotDone(t *testing.T) {
	tests := []struct {
		name string
		say  func(h *harness) error
		want BatchRefusal
	}{
		{name: "the conflicting merge is not committed",
			say:  func(h *harness) error { return h.o.RepairBatch(context.Background(), "ws-fixer") },
			want: BatchRefusal{Unfinished: "the conflicting merge is not committed yet: stage every resolved file and commit it"}},
		{name: "the worktree is not clean",
			say: func(h *harness) error {
				h.git.tree.standing, h.git.clean = "", false
				return h.o.RepairBatch(context.Background(), "ws-fixer")
			},
			want: BatchRefusal{Unfinished: "your worktree holds uncommitted changes: commit the repair, and remove what is no part of it"}},
		{name: "a merge dropped over uncommitted changes",
			say: func(h *harness) error {
				h.git.tree.standing, h.git.clean = "", false
				return h.o.DropFromBatch(context.Background(), "ws-fixer", "beta", "why")
			},
			want: BatchRefusal{Unfinished: "your worktree holds uncommitted changes: commit or remove them before a merge is taken out"}},
		{name: "a merge dropped that the batch does not hold",
			say: func(h *harness) error {
				return h.o.DropFromBatch(context.Background(), "ws-fixer", "betta", "why")
			},
			want: BatchRefusal{Merges: []RefusedBatchMerge{{Name: "betta", Why: "the batch holds no merge under this name", Closest: []string{"beta"}}}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := batching(t, "alpha", "beta")
			h.git.tree.conflicts["beta-1"] = []string{"a.go"}
			leadAnswers(h, map[string][]func(){BriefBatchChoose: {chooses(t, h, "alpha", "beta")}})
			round(h)

			// Act
			err := tt.say(h)

			// Assert
			wantBatchRefusal(t, err, tt.want)
			if f := finishOf(t, h); f == nil || f.Step != wsm.RemediationFixing {
				t.Fatalf("finish %+v, want the batch still with the lead", f)
			}
		})
	}
}

func TestARepairOfNoBatchIsRefused(t *testing.T) {
	// Arrange
	h := batching(t, "alpha", "beta")

	// Act
	err := h.o.RepairBatch(context.Background(), "ws-fixer")

	// Assert
	wantBatchRefusal(t, err, BatchRefusal{NotRepairing: true})
}

// wantBatchRefusal fails unless ERR is the batch refusal WANT.
func wantBatchRefusal(t *testing.T, err error, want BatchRefusal) {
	t.Helper()
	refused, ok := Refused(err)
	if !ok || refused.Arm != ArmBatchRefused {
		t.Fatalf("error %v, want a refused batch", err)
	}
	if got := refused.Fields[BatchRefusalField]; fmt.Sprintf("%+v", got) != fmt.Sprintf("%+v", want) {
		t.Fatalf("refusal %+v, want %+v", got, want)
	}
}

func TestAFinishOfTheLeadsOwnIsRefusedWhileItHoldsABatch(t *testing.T) {
	// Arrange
	h := batching(t, "alpha", "beta")
	h.git.tree.conflicts["beta-1"] = []string{"a.go"}
	leadAnswers(h, map[string][]func(){BriefBatchChoose: {chooses(t, h, "alpha", "beta")}})
	round(h)

	// Act
	err := h.o.FinishRemediation(context.Background(), "ws-fixer", aRemediationPatch)

	// Assert
	if refused, ok := Refused(err); !ok || refused.Arm != ArmAlreadyMerging {
		t.Fatalf("FinishRemediation = %v, want it refused", err)
	}
}
