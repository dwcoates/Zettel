package merge

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/wsm"
)

// aLine is a waiting line of merges, front first, each named with its workspace
// "ws-NAME".
func aLine(names ...string) waitingLine {
	line := waitingLine{standing: map[ids.WorkspaceID]bool{}}
	for _, name := range names {
		ws := ids.WorkspaceID("ws-" + name)
		line.standing[ws] = true
		line.merges = append(line.merges, waitingMerge{name: name, entry: wsm.MergeQueueEntry{Workspace: ws}})
	}
	return line
}

func TestChooseFrom(t *testing.T) {
	front := func(line waitingLine, at ...int) waitingLine {
		for _, i := range at {
			line.merges[i].entry.Source.Front = true
		}
		return line
	}
	behind := func(line waitingLine, at int, on string) waitingLine {
		line.merges[at].entry.WaitsOn, line.merges[at].entry.WaitsOnName = ids.WorkspaceID("ws-"+on), on
		return line
	}
	tests := []struct {
		name      string
		line      waitingLine
		mode      wsm.QueueBatching
		names     []string
		want      []string
		wantWrong []RefusedBatchMerge
	}{
		{name: "any of the line in the order given", line: aLine("a", "b", "c"), names: []string{"c", "a"}, want: []string{"c", "a"}},
		{name: "a misspelled name with the closest", line: aLine("alpha", "zulu"), names: []string{"alhpa"},
			wantWrong: []RefusedBatchMerge{{Name: "alhpa", Why: "no merge a batch can take waits under this name", Closest: []string{"alpha"}}}},
		{name: "one named twice", line: aLine("a"), names: []string{"a", "a"}, want: []string{"a"},
			wantWrong: []RefusedBatchMerge{{Name: "a", Why: "it is named twice"}}},
		{name: "one placed behind another that is left out", line: behind(aLine("a", "b"), 1, "a"), names: []string{"b"}, want: []string{"b"},
			wantWrong: []RefusedBatchMerge{{Name: "b", Why: "it lands only after a, which must come before it in the batch"}}},
		{name: "one placed behind another that comes first", line: behind(aLine("a", "b"), 1, "a"), names: []string{"a", "b"}, want: []string{"a", "b"}},
		{name: "a subset of the front placed ones", line: front(aLine("a", "b", "c"), 0, 1), names: []string{"b"}, want: []string{"b"}},
		{name: "an ordinary one while a front placed one is left out", line: front(aLine("a", "b"), 0), names: []string{"b"}, want: []string{"b"},
			wantWrong: []RefusedBatchMerge{{Name: "a", Why: "it was placed at the front of the queue, so it comes before b, which was not"}}},
		{name: "one passed over too often left out again", line: aLine("a", "b"), mode: wsm.QueueBatching{PassedOver: map[ids.WorkspaceID]int{"ws-a": batchPassOverLimit}},
			names: []string{"b"}, want: []string{"b"},
			wantWrong: []RefusedBatchMerge{{Name: "a", Why: "it was passed over at the front of the line 3 times, so this batch must take it"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			chosen, wrong := chooseFrom(tt.line, tt.mode, tt.names)

			// Assert
			var got []string
			for _, m := range chosen {
				got = append(got, m.name)
			}
			if !slices.Equal(got, tt.want) || !reflect.DeepEqual(wrong, tt.wantWrong) {
				t.Fatalf("chooseFrom = %v, wrong %+v; want %v, wrong %+v", got, wrong, tt.want, tt.wantWrong)
			}
		})
	}
}

func TestTheLeadIsToldOfWhatIsNewInTheQueue(t *testing.T) {
	// Arrange: alpha was told of before, and delta has left since.
	h := batching(t, "alpha", "beta", "gamma")
	parent := ids.WorkspaceID("ws-parent")
	h.registerOther(parent, "sidebar-work", "sidebar-work")
	h.db.mu.Lock()
	for _, ws := range []ids.WorkspaceID{"ws-alpha", "ws-beta"} {
		record := h.db.workspaces[ws]
		record.Parent = &parent
		h.db.workspaces[ws] = record
	}
	h.db.summaries = map[ids.WorkspaceID]wsm.WorkspaceSummary{"ws-beta": {Long: "Draws the\nrow anew.", Short: "row"}, "ws-gamma": {Short: "Only short"}}
	h.db.mu.Unlock()
	h.git.changedIn["main-0...beta-1"] = [][]string{{"daemon/internal/merge/a.go", "daemon/internal/merge/b.go", "lisp/x.el"}}
	h.git.changedIn["main-0...gamma-1"] = [][]string{{"lisp/x.el"}}
	entry(h, "gamma", func(e *wsm.MergeQueueEntry) { e.Source.Front = true })
	setMode(t, h, func(m *wsm.QueueBatching) {
		m.Told = []wsm.BatchTold{{Workspace: "ws-alpha", Name: "alpha"}, {Workspace: "ws-delta", Name: "delta"}}
	})
	leadAnswers(h, map[string][]func(){BriefBatchChoose: {chooses(t, h, "gamma")}})

	// Act
	round(h)

	// Assert
	want := map[string]string{
		"new": "- `beta` (child of `sidebar-work`; 3 files; in daemon/internal/merge, lisp; shares files with `gamma` (1)): Draws the row anew.\n" +
			"- `gamma` (no parent; 1 files; in lisp; placed at the front; shares files with `beta` (1)): Only short",
		"left":    "delta",
		"waiting": "`alpha` (child of `sidebar-work`)",
		"must":    "- These were placed at the front of the queue, so the batch takes no other merge while one of them is left out: gamma.",
	}
	if got := h.briefValues[0]; !reflect.DeepEqual(got, want) {
		t.Fatalf("brief values\n%v\nwant\n%v", got, want)
	}
	var told []string
	for _, m := range batchingOf(t, h).Told {
		told = append(told, m.Name)
	}
	if !slices.Equal(told, []string{"alpha", "beta", "gamma"}) {
		t.Fatalf("told %v, want every waiting merge", told)
	}
}

func TestALeadThatChoosesNothingIsNotWaitedFor(t *testing.T) {
	tests := []struct {
		name       string
		arrange    func(h *harness)
		wantBriefs []string
		wantWhy    string
	}{
		{name: "two turns without an answer", wantBriefs: []string{BriefBatchChoose, BriefBatchChooseAgain}, wantWhy: "the merge queue lead chose no batch, asked twice"},
		{name: "an interrupted turn", arrange: func(h *harness) { h.turnCloses = []wsm.TurnClose{wsm.CloseKilled} },
			wantBriefs: []string{BriefBatchChoose}, wantWhy: "the turn asking the merge queue lead for a batch was interrupted"},
		{name: "a turn past its bound", arrange: func(h *harness) { h.o.batchChoiceBound = time.Nanosecond; h.awaitGate = make(chan struct{}) },
			wantBriefs: []string{BriefBatchChoose}, wantWhy: "the merge queue lead did not choose a batch in time"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := batching(t, "alpha", "beta")
			if tt.arrange != nil {
				tt.arrange(h)
			}
			h.git.tree.conflicts["alpha-1"] = []string{"a.go"}

			// Act
			round(h)

			// Assert
			if got := briefsTo(h); len(got) < len(tt.wantBriefs) || !slices.Equal(got[:len(tt.wantBriefs)], tt.wantBriefs) {
				t.Fatalf("briefs %v, want %v first", got, tt.wantBriefs)
			}
			batch := batchingOf(t, h).Batch
			if batch == nil || batch.ByLead || !slices.Equal(batchNames(*batch), []string{"alpha"}) || batch.Why != tt.wantWhy {
				t.Fatalf("batch %+v, want the first merge alone because %q", batch, tt.wantWhy)
			}
			if _, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: "warn", Operation: opBatching, Message: "the daemon made a batch of one merge itself"}); !ok {
				t.Fatal("the daemon's own choice was not recorded at WARN")
			}
		})
	}
}

func TestARoundAsksNobodyWhenThereIsNothingToChoose(t *testing.T) {
	tests := []struct {
		name    string
		merges  []string
		arrange func(t *testing.T, h *harness)
		want    []string
	}{
		{name: "one merge waits", merges: []string{"alpha"}, want: []string{"alpha"}},
		{name: "a merge of a batch taken apart lands alone", merges: []string{"alpha", "beta"}, want: []string{"beta"},
			arrange: func(t *testing.T, h *harness) {
				setMode(t, h, func(m *wsm.QueueBatching) { m.Alone = []ids.WorkspaceID{"ws-beta"} })
			}},
		{name: "none waits"},
		{name: "the queue is paused", merges: []string{"alpha", "beta"},
			arrange: func(t *testing.T, h *harness) { h.db.paused[scopedKey(h)] = true }},
		{name: "batching is off", merges: []string{"alpha", "beta"},
			arrange: func(t *testing.T, h *harness) { setMode(t, h, func(m *wsm.QueueBatching) { m.Enabled = false }) }},
		{name: "every merge is parked", merges: []string{"alpha", "beta"},
			arrange: func(t *testing.T, h *harness) {
				for _, name := range []string{"alpha", "beta"} {
					entry(h, name, func(e *wsm.MergeQueueEntry) { e.ColdGated = true })
				}
			}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := batching(t, tt.merges...)
			if tt.arrange != nil {
				tt.arrange(t, h)
			}

			// Act
			round(h)

			// Assert
			if got := landedMerges(t, h); !slices.Equal(got, tt.want) || len(briefsTo(h)) != 0 {
				t.Fatalf("landed %v with briefs %v, want %v and nobody asked", got, briefsTo(h), tt.want)
			}
		})
	}
}

func TestAMergeABatchCannotHoldTakesTheOrdinaryPath(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(h *harness)
	}{
		{name: "its branch is on the main branch already", arrange: func(h *harness) { h.git.tree.contains["main-0"] = []string{"alpha-1"} }},
		{name: "its branch is gone", arrange: func(h *harness) { delete(h.git.refs, "refs/heads/alpha") }},
		{name: "its gate is to be profiled", arrange: func(h *harness) { entry(h, "alpha", func(e *wsm.MergeQueueEntry) { e.Source.ProfileGate = true }) }},
		{name: "its rebase stands resolved", arrange: func(h *harness) {
			entry(h, "alpha", func(e *wsm.MergeQueueEntry) { e.Resolved = &wsm.ResolvedRebase{} })
		}},
		{name: "it lands into another workspace", arrange: func(h *harness) {
			job := h.db.jobs["ws-alpha"]
			job.Layout.TargetDir = "/another"
			h.db.jobs["ws-alpha"] = job
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := batching(t, "alpha", "beta")
			tt.arrange(h)
			var kicked int
			h.o.onKick = func(wsm.RepoKey) { kicked++ }

			// Act
			round(h)

			// Assert
			if mode := batchingOf(t, h); !slices.Equal(mode.Direct, []ids.WorkspaceID{"ws-alpha"}) || mode.Batch != nil || kicked == 0 {
				t.Fatalf("mode %+v, kicked %d; want it left to the ordinary path, which runs", mode, kicked)
			}
		})
	}
}

func TestARoundWaitsForTheOrdinaryPath(t *testing.T) {
	tests := []struct {
		name       string
		change     func(e *wsm.MergeQueueEntry)
		wantBriefs int
	}{
		{name: "a merge it has yet to admit", change: func(e *wsm.MergeQueueEntry) {}},
		{name: "the merge it runs", change: func(e *wsm.MergeQueueEntry) { e.State = wsm.MergeAdmitted }},
		{name: "not for one parked at its cold gate", change: func(e *wsm.MergeQueueEntry) { e.ColdGated = true }, wantBriefs: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: alpha was set aside for the ordinary path by an earlier round.
			h := batching(t, "alpha", "beta", "gamma")
			setMode(t, h, func(m *wsm.QueueBatching) { m.Direct = []ids.WorkspaceID{"ws-alpha"} })
			entry(h, "alpha", tt.change)
			leadAnswers(h, map[string][]func(){BriefBatchChoose: {chooses(t, h, "beta", "gamma")}})
			kicked := 0
			h.o.onKick = func(wsm.RepoKey) { kicked++ }

			// Act
			round(h)

			// Assert
			if got := len(briefsTo(h)); got != tt.wantBriefs || (tt.wantBriefs == 0 && kicked == 0) {
				t.Fatalf("the lead got %d briefs with the queue kicked %d times, want %d briefs and the ordinary path run before any", got, kicked, tt.wantBriefs)
			}
		})
	}
}

func TestABatchIsRefusedFromAnyoneNotAskedForIt(t *testing.T) {
	// Arrange
	h := batching(t, "alpha", "beta")

	t.Run("a workspace that is not the lead", func(t *testing.T) {
		// Act
		err := h.o.ChooseBatch(context.Background(), "ws-alpha", []string{"alpha"}, "mine")

		// Assert
		if refused, ok := Refused(err); !ok || refused.Arm != ArmNotMergeQueueLead {
			t.Fatalf("ChooseBatch = %v, want it refused", err)
		}
	})
	t.Run("the lead with no request standing", func(t *testing.T) {
		// Act
		err := h.o.ChooseBatch(context.Background(), "ws-fixer", []string{"alpha"}, "why")

		// Assert
		wantBatchRefusal(t, err, BatchRefusal{NotAsked: true})
	})
}

func TestAMisspelledChoiceChangesNothingAndCanBeCorrected(t *testing.T) {
	// Arrange
	h := batching(t, "alpha", "beta")
	leadAnswers(h, map[string][]func(){BriefBatchChoose: {func() {
		err := h.o.ChooseBatch(context.Background(), "ws-fixer", []string{"alpha", "betta"}, "why")
		if refused, ok := Refused(err); !ok || !strings.Contains(refused.Reason, "closest: beta") {
			t.Errorf("ChooseBatch = %v, want it refused naming the closest", err)
		}
		if mode := batchingOf(t, h); mode.Batch != nil || mode.Request == nil {
			t.Errorf("mode %+v, want the request still standing", mode)
		}
		chooses(t, h, "alpha", "beta")()
	}}})

	// Act
	round(h)

	// Assert
	if got := landedMerges(t, h); len(got) != 2 {
		t.Fatalf("landed %v, want the corrected batch", got)
	}
}

func TestAMergeLeftOutAtTheFrontIsCounted(t *testing.T) {
	// Arrange
	h := batching(t, "alpha", "beta")
	leadAnswers(h, map[string][]func(){BriefBatchChoose: {chooses(t, h, "beta")}})

	// Act
	round(h)

	// Assert
	if got := batchingOf(t, h).PassedOver["ws-alpha"]; got != 1 {
		t.Fatalf("passed over %d times, want 1", got)
	}
}

func TestACompactedLeadIsToldOfEveryMergeAgain(t *testing.T) {
	// Arrange
	h := batching(t, "alpha")
	setMode(t, h, func(m *wsm.QueueBatching) { m.Told = []wsm.BatchTold{{Workspace: "ws-alpha", Name: "alpha"}} })

	// Act
	h.o.forgetTold(context.Background(), scopedKey(h), dlog.Context{})

	// Assert
	if told := batchingOf(t, h).Told; len(told) != 0 {
		t.Fatalf("told %v, want nothing remembered", told)
	}
}

func TestAreasOf(t *testing.T) {
	tests := []struct {
		name  string
		paths []string
		want  []string
	}{
		{name: "none"},
		{name: "the most changed first, three levels deep", paths: []string{"README.md", "daemon/internal/merge/x/a.go", "daemon/internal/merge/b.go"}, want: []string{"daemon/internal/merge", "the root"}},
		{name: "past five, how many more", paths: []string{"a/x", "b/x", "c/x", "d/x", "e/x", "f/x", "g/x"}, want: []string{"a", "b", "c", "d", "e", "2 more"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := areasOf(tt.paths)

			// Assert
			if len(got)+len(tt.want) > 0 && !slices.Equal(got, tt.want) {
				t.Fatalf("areasOf = %v, want %v", got, tt.want)
			}
		})
	}
}
