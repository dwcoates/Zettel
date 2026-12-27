package settlementtest

import (
	"testing"

	"google.golang.org/protobuf/proto"

	conversationv1 "zettel/proto/conversation/v1"
	storev1 "zettel/proto/store/v1"
)

func bashEntry(frame *conversationv1.AgentBash) *storev1.StoreEntry {
	return &storev1.StoreEntry{Entry: &storev1.StoreEntry_AgentUpdate{AgentUpdate: &storev1.StoreAgentUpdate{
		AgentInfo: &storev1.StoreAgentUpdate_Bash{Bash: &storev1.StoreAgentBash{Run: &conversationv1.AgentActivityId{Value: "run"}, Frame: frame}},
	}}}
}

func spawnEntry(subagent *conversationv1.AgentSubagent) *storev1.StoreEntry {
	activity := &conversationv1.AgentActivity{
		ActivityId: &conversationv1.AgentActivityId{Value: "run"},
		Item:       &conversationv1.AgentActivity_Subagent{Subagent: subagent},
	}
	return &storev1.StoreEntry{Entry: &storev1.StoreEntry_AgentUpdate{AgentUpdate: &storev1.StoreAgentUpdate{
		AgentInfo: &storev1.StoreAgentUpdate_ServeableFrame{ServeableFrame: &storev1.StorePageLine{
			AgentItem: &storev1.StoreAgentItem{Item: &storev1.StoreAgentItem_AgentFrame{AgentFrame: &conversationv1.AgentFrame{
				Result: &conversationv1.AgentFrame_Update{Update: &conversationv1.AgentUpdate{Update: &conversationv1.AgentUpdate_Activity{Activity: activity}}},
			}}},
		}},
	}}}
}

func TestEndedByAnswersTheSettlementAnEntryMakes(t *testing.T) {
	lost := &storev1.RunSettlement{RunId: "run", EndedAtMs: EndedAtMs, Ending: &storev1.RunSettlement_Lost{Lost: &storev1.RunSettlementLost{}}}
	tests := []struct {
		name  string
		entry *storev1.StoreEntry
		want  *storev1.RunSettlement
	}{
		{name: "a shell that ended", want: OnEvidence("run", EndedAtMs), entry: bashEntry(&conversationv1.AgentBash{
			Result: &conversationv1.AgentBash_Success{Success: &conversationv1.AgentBashSuccess{}}})},
		{name: "a shell that could not be run", want: OnEvidence("run", EndedAtMs), entry: bashEntry(&conversationv1.AgentBash{
			Result: &conversationv1.AgentBash_Failure{Failure: &conversationv1.AgentBashFailure{}}})},
		{name: "a shell concluded LOST", want: lost, entry: bashEntry(&conversationv1.AgentBash{
			Result: &conversationv1.AgentBash_Success{Success: &conversationv1.AgentBashSuccess{
				Outcome: &conversationv1.AgentBashSuccess_Interrupted{Interrupted: &conversationv1.AgentBashInterrupted{
					Cause: &conversationv1.AgentBashInterrupted_Lost{Lost: &conversationv1.DetachedLost{}}}}}}})},
		{name: "a shell that started", entry: bashEntry(&conversationv1.AgentBash{
			Result: &conversationv1.AgentBash_Start{Start: &conversationv1.AgentBashStart{}}})},
		{name: "a subagent that ended", want: OnEvidence("run", EndedAtMs), entry: spawnEntry(&conversationv1.AgentSubagent{
			Result: &conversationv1.AgentSubagent_Success{Success: &conversationv1.AgentSubagentSuccess{}}})},
		{name: "a subagent concluded LOST", want: lost, entry: spawnEntry(&conversationv1.AgentSubagent{
			Result: &conversationv1.AgentSubagent_Failure{Failure: &conversationv1.AgentSubagentFailure{
				Cause: &conversationv1.AgentSubagentFailure_Lost{Lost: &conversationv1.DetachedLost{}}}}})},
		{name: "a subagent that started", entry: spawnEntry(&conversationv1.AgentSubagent{
			Result: &conversationv1.AgentSubagent_Start{Start: &conversationv1.AgentSubagentStart{}}})},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Act.
			got, ended := EndedBy(test.entry)

			// Assert.
			if ended != (test.want != nil) || !proto.Equal(got, test.want) {
				t.Fatalf("EndedBy = %v, %v, want %v", got, ended, test.want)
			}
		})
	}
}

func TestEndedHoldsWhatAStoreThatTookTheEntriesHolds(t *testing.T) {
	lost := func(id string) *storev1.StoreEntry {
		entry := bashEntry(&conversationv1.AgentBash{Result: &conversationv1.AgentBash_Success{Success: &conversationv1.AgentBashSuccess{
			Outcome: &conversationv1.AgentBashSuccess_Interrupted{Interrupted: &conversationv1.AgentBashInterrupted{
				Cause: &conversationv1.AgentBashInterrupted_Lost{Lost: &conversationv1.DetachedLost{}}}}}}})
		entry.WriteId = id
		return entry
	}
	done := func(id string) *storev1.StoreEntry {
		entry := bashEntry(&conversationv1.AgentBash{Result: &conversationv1.AgentBash_Success{Success: &conversationv1.AgentBashSuccess{}}})
		entry.WriteId = id
		return entry
	}
	tests := []struct {
		name     string
		entries  []*storev1.StoreEntry
		wantLost bool
	}{
		{name: "the last terminal stands", entries: []*storev1.StoreEntry{lost("w1"), done("w2")}},
		{name: "a terminal under a write id that landed is absorbed", entries: []*storev1.StoreEntry{lost("w1"), done("w1")}, wantLost: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Act.
			got := Ended(test.entries)

			// Assert.
			if len(got) != 1 || (got["run"].GetLost() != nil) != test.wantLost {
				t.Fatalf("Ended = %v, want run with lost %v", got, test.wantLost)
			}
		})
	}
}
