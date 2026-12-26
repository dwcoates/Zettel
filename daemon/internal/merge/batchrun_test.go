package merge

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/promptapi"
	"zettel/daemon/internal/state/mergestate"
	"zettel/daemon/internal/state/promptstate"
	"zettel/daemon/internal/state/workspacestate"
)

// batched is a chain whose repository's queue lands its merges in batches: the
// lead is "ws-fixer", the mediator of a batch of several is "mediator-batch-N", N
// counting the mediators made, and each merge waiting is of workspace "ws-NAME" on branch
// NAME, which carries patch "NAME1".
type batched struct {
	*chain
	// repairs is the branch the repairs of failing tests are committed on.
	repairs string
	// acts is what the lead and the mediators do in the turns they are given, by their
	// brief's name,
	// each once and then the last again.
	acts map[string][]func()
	// leadRepairs is whether a batch stands that the lead repairs itself.
	leadRepairs bool
}

// batching is a batched queue with the merges NAMES waiting, front first.
func batching(t *testing.T, names ...string) *batched {
	t.Helper()
	b := &batched{chain: newChain(t), acts: map[string][]func(){}}
	h := b.h
	h.repoRoot = h.targetD
	h.db.repos[0].Dir = h.targetD
	h.ownCheckout()
	h.git.tagsMerged = []string{"0.4.7"}
	checksDeploys(h)
	h.briefs[BriefBatchChoose] = []string{"new", "left", "waiting", "passed", "must", "ended"}
	h.briefs[BriefBatchAdd] = []string{"places", "new", "left", "waiting", "passed", "must", "ended"}
	h.briefs[BriefBatchChooseAgain] = []string{"places"}
	h.briefs[BriefBatchRepair] = []string{"merge", "worktree_dir", "merges", "repair"}
	withLead(t, h)
	h.registerOther("ws-fixer", workspacestate.MergeQueueLeadName, "merge-queue")
	b.git.branch("merge-queue")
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
	for _, name := range names {
		b.waits(t, name)
	}
	h.queue.fixing = func(sub promptapi.Submission) {
		if !b.repairer(sub.WS) {
			t.Errorf("%s was handed failing tests, want the batch's own repairer alone", sub.WS)
		}
		b.git.commitOn(b.repairs, "fix")
	}
	h.queue.onSubmit = func(sub promptapi.Submission) {
		// A MERGE'S OWN WORKSPACE answers its conflicts, and nothing else here.
		if sub.WS != "ws-fixer" && !b.repairer(sub.WS) && sub.Origin.String() != conflictRepairOrigin {
			return
		}
		h.db.mu.Lock()
		h.db.turns[sub.WS] = []promptstate.Turn{{ID: sub.Turn, Workspace: sub.WS, Origin: sub.Origin.String()}}
		h.db.mu.Unlock()
		brief := strings.Fields(submittedText(sub))[0]
		if queue := b.acts[brief]; len(queue) > 0 {
			if len(queue) > 1 {
				b.acts[brief] = queue[1:]
			}
			queue[0]()
		}
		h.db.mu.Lock()
		delete(h.db.turns, sub.WS)
		h.db.mu.Unlock()
	}
	b.setMode(t, func(m *mergestate.QueueBatching) { m.Enabled = true })
	return b
}

// repairer reports whether WS repairs batches: their mediator, the merge of a batch of
// one, or, for several with no mediator, the lead (leadRepairs).
func (b *batched) repairer(ws ids.WorkspaceID) bool {
	if strings.HasPrefix(string(ws), "mediator-") || b.leadRepairs && ws == "ws-fixer" {
		return true
	}
	mode, err := b.h.db.QueueBatchingOf(context.Background(), scopedKey(b.h))
	batch := mode.BatchOf(ws)
	return err == nil && batch != nil && batch.Mediator == "" && len(batch.Members) == 1
}

// waits puts the merge of a new workspace "ws-NAME" at the back of the line.
func (b *batched) waits(t *testing.T, name string) {
	t.Helper()
	ws := ids.WorkspaceID("ws-" + name)
	b.branches[ws] = name
	b.git.branch(name, name+"1")
	b.dirs[ws] = b.h.registerOther(ws, name, name)
	if err := b.h.o.Enqueue(context.Background(), Request{Workspace: ws, Source: ownBranch, By: RequestedByUser}); err != nil {
		t.Fatalf("Enqueue %s: %v", name, err)
	}
	b.entry(name, func(e *mergestate.MergeQueueEntry) {
		e.Source.Version = &mergestate.VersionIncrement{ChangelogLine: "adds " + name + "."}
	})
}

// entry changes the queue entry of merge NAME.
func (b *batched) entry(name string, change func(*mergestate.MergeQueueEntry)) {
	b.h.db.mu.Lock()
	defer b.h.db.mu.Unlock()
	line := b.h.db.queues[scopedKey(b.h)]
	for i := range line {
		if line[i].Workspace == ids.WorkspaceID("ws-"+name) {
			change(&line[i])
		}
	}
}

// entries reads the queue's stored entries.
func (b *batched) entries(t *testing.T) []mergestate.MergeQueueEntry {
	t.Helper()
	entries, err := b.h.db.MergeQueue(context.Background(), scopedKey(b.h))
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

// mode reads the queue's batching mode.
func (b *batched) mode(t *testing.T) mergestate.QueueBatching {
	t.Helper()
	mode, err := b.h.db.QueueBatchingOf(context.Background(), scopedKey(b.h))
	if err != nil {
		t.Fatal(err)
	}
	return mode
}

// setMode changes the queue's batching mode.
func (b *batched) setMode(t *testing.T, change func(*mergestate.QueueBatching)) {
	t.Helper()
	if _, err := b.h.db.UpdateQueueBatching(context.Background(), scopedKey(b.h), b.h.clock(), func(m *mergestate.QueueBatching) error { change(m); return nil }); err != nil {
		t.Fatal(err)
	}
}

// asked has a request to the lead stand, which it may answer.
func (b *batched) asked(t *testing.T) {
	t.Helper()
	b.setMode(t, func(m *mergestate.QueueBatching) {
		m.Request = &mergestate.BatchRequest{Turn: "t", AskedAt: b.h.clock()}
	})
}

// chooses has the lead answer its next requests for a batch, each with one of
// BATCHES, a batch's names separated by spaces.
func (b *batched) chooses(t *testing.T, batches ...string) {
	for _, names := range batches {
		b.acts[BriefBatchChoose] = append(b.acts[BriefBatchChoose], b.choose(t, names))
	}
	b.acts[BriefBatchChoose] = append(b.acts[BriefBatchChoose], func() {})
}

func (b *batched) choose(t *testing.T, names string) func() {
	return func() {
		merges, name := strings.Fields(names), ""
		if len(merges) > 1 {
			name = b.nextMediator()
		}
		if err := b.h.o.ChooseBatch(context.Background(), "ws-fixer", merges, name, "they belong together"); err != nil {
			t.Errorf("ChooseBatch %s: %v", names, err)
		}
	}
}

// nextMediator is the name of the next mediator made.
func (b *batched) nextMediator() string {
	return fmt.Sprintf("batch-%d", len(b.h.mediators.made)+1)
}

// add has the lead add the merges NAMES to BATCH, naming its mediator NAME.
func (b *batched) add(batch, names, name string) error {
	return b.h.o.AddToBatch(context.Background(), "ws-fixer", batch, strings.Fields(names), name, "they belong with it")
}

// round runs one round of the queue.
func (b *batched) round() { b.h.o.startBatchRound(scopedKey(b.h)) }

// settle has the queue run until nothing changes any more: every repair stays out
// of line until fixed returns it.
func (b *batched) settle(t *testing.T) {
	t.Helper()
	for range 50 {
		before := b.state(t)
		b.round()
		b.promote(t)
		b.chain.settle(t, "the queue's own work settling")
		if b.state(t) == before {
			return
		}
	}
	t.Fatalf("the queue never settled: %s", b.state(t))
}

// state is everything the queue records.
func (b *batched) state(t *testing.T) string {
	t.Helper()
	queue, err := b.h.db.MergeQueue(context.Background(), scopedKey(b.h))
	if err != nil {
		t.Fatal(err)
	}
	said, err := json.Marshal([]any{queue, b.mode(t)})
	if err != nil {
		t.Fatal(err)
	}
	return string(said)
}

// fixed runs the turn merge NAME is repaired in, and returns its merge to the
// line, as the repair's own wait does.
func (b *batched) fixed(t *testing.T, name string) {
	t.Helper()
	ws := ids.WorkspaceID("ws-" + name)
	b.h.o.mu.Lock()
	rem := b.h.o.remediating[ws]
	b.h.o.mu.Unlock()
	if rem == nil {
		t.Fatalf("%s is not out of line for a repair", name)
	}
	b.h.o.waitThenReturn(context.Background(), ws, scopedKey(b.h), rem.doc)
}

// briefs names the briefs the lead and the mediators were given, in order.
func (b *batched) briefs() []string {
	var out []string
	for _, sub := range b.h.queue.submissions {
		if sub.WS == "ws-fixer" || b.repairer(sub.WS) {
			out = append(out, strings.Fields(submittedText(sub))[0])
		}
	}
	return out
}

// lastBrief is the values of the last brief NAME composed.
func (b *batched) lastBrief(t *testing.T, name string) map[string]string {
	t.Helper()
	b.h.mu.Lock()
	defer b.h.mu.Unlock()
	for i := len(b.h.briefNames) - 1; i >= 0; i-- {
		if b.h.briefNames[i] == name {
			return b.h.briefValues[i]
		}
	}
	t.Fatalf("no brief %s was composed", name)
	return nil
}

// landed names the merges recorded as landed through the queue, sorted.
func (b *batched) landed(t *testing.T) []string {
	t.Helper()
	window, err := b.h.o.Landings(context.Background(), RepositoryScope{ID: theRepository}, time.Unix(0, 0), deployStarted.AddDate(1, 0, 0))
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

// line names the merges on the queue, front first, those out of line included.
func (b *batched) line() []string {
	b.h.db.mu.Lock()
	defer b.h.db.mu.Unlock()
	var out []string
	for _, e := range b.h.db.queues[scopedKey(b.h)] {
		out = append(out, strings.TrimPrefix(string(e.Workspace), "ws-"))
	}
	return out
}

// gates is how many times the tests ran.
func (b *batched) gates() int {
	b.runner.mu.Lock()
	defer b.runner.mu.Unlock()
	n := 0
	for _, ran := range b.runner.calls {
		n += ran
	}
	return n
}

// promptedOwn fails when a merge's own workspace was handed a repair.
func (b *batched) promptedOwn(t *testing.T) {
	t.Helper()
	for ws := range b.dirs {
		if n := b.prompts(ws, fixOrigin); n != 0 {
			t.Errorf("%s was handed %d repairs of its batch", ws, n)
		}
	}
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

func TestAMergeTheLeadDropsLeavesTheQueueAndTheRestLands(t *testing.T) {
	tests := []struct {
		name string
		drop string
		want []string
	}{
		{name: "the last merge", drop: "beta", want: []string{"alpha", "gamma"}},
		{name: "one brought in already", drop: "alpha", want: []string{"beta", "gamma"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: beta conflicts with alpha.
			b := batching(t, "alpha", "beta", "gamma")
			b.git.conflict("beta1", "alpha1", "x.go")
			b.chooses(t, "alpha beta gamma")
			b.round()
			b.promote(t)
			gate, started := make(chan struct{}), make(chan ids.TurnID, 4)
			b.h.mu.Lock()
			b.h.awaitGate, b.h.awaitStarted = gate, started
			b.h.mu.Unlock()
			done := admitAsync(b.h, context.Background())
			receiveWithin(t, started, "the mediator's turn resolving beta's conflict")

			// Act: the lead drops it from inside that turn, which still runs.
			err := b.h.o.DropFromBatch(context.Background(), "ws-fixer", tt.drop, "it undoes the other")
			close(gate)
			if err := receiveWithin(t, done, "beta ending its pass"); err != nil {
				t.Fatal(err)
			}
			b.settle(t)

			// Assert
			if err != nil {
				t.Fatalf("DropFromBatch: %v", err)
			}
			if got := b.landed(t); !slices.Equal(got, tt.want) || b.gates() != 1 {
				t.Fatalf("landed %v after %d test runs, want %v after one", got, b.gates(), tt.want)
			}
			if got := b.line(); slices.Contains(got, tt.drop) {
				t.Fatalf("queue %v, want the dropped merge off it", got)
			}
		})
	}
}

func TestADropOfAMergeNoBatchHoldsIsRefused(t *testing.T) {
	// Arrange
	b := batching(t, "alpha", "beta")
	b.chooses(t, "beta")
	b.round()

	// Act
	err := b.h.o.DropFromBatch(context.Background(), "ws-fixer", "betta", "why")

	// Assert
	wantBatchRefusal(t, err, BatchRefusal{Merges: []RefusedBatchMerge{{Name: "betta", Why: "no batch holds a merge under this name", Closest: []string{"beta"}}}})
	if got := b.line(); len(got) != 2 {
		t.Fatalf("queue %v, want nothing taken off it", got)
	}
}

func TestEachMergeOfABatchTakesTheIncrementOfItsOwnChanges(t *testing.T) {
	// Arrange: beta alone brings a proto.
	b := batching(t, "alpha", "beta")
	b.git.branch("beta", "beta.proto")
	b.chooses(t, "alpha beta")
	b.round()
	b.promote(t)

	// Act
	err := receiveWithin(t, admitAsync(b.h, context.Background()), "the batch's pass")
	b.settle(t)

	// Assert
	head := b.git.ref("master")
	first := b.git.commits[head].parents[0]
	want := []string{"0.4.8@" + first + ": adds alpha.", "0.5.0@" + head + ": adds beta."}
	if err != nil || !slices.Equal(b.git.createdTags, want) {
		t.Fatalf("tags %v (%v), want %v", b.git.createdTags, err, want)
	}
}
