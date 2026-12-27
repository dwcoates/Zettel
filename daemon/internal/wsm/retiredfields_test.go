package wsm

import (
	"fmt"
	"testing"

	"google.golang.org/protobuf/reflect/protoreflect"

	frontendv1 "zettel/proto/frontend/v1"
)

// RETIRING A FIELD A STORED FEED ROW CAN CARRY OWES THE ROWS A STEP. The
// resolver refuses a stored row holding a field this build has no descriptor
// for (daemon.feed.durable) and draws it nowhere, and four landings retired one
// with no step for the rows already written (2026-10-24, 2026-11-26,
// 2026-11-30, 2026-12-27). So every field number reserved in a message
// frontend.v1.FeedRow reaches is answered for here, and the landing that
// reserves another fails until it says what became of the stored ones.

// retiredField says what became of a retired field's stored values: the layout
// whose step rewrites the rows that carry it, or why no stored row does.
type retiredField struct {
	layout      int
	neverStored string
}

// retiredBeforeTheseAnswers are the fields retired before 2026-12-27, whose
// stored rows the steps through layout 281 settled. NOTHING IS ADDED HERE: a
// new retirement is answered for in retiredFields.
var retiredBeforeTheseAnswers = []string{
	"frontend.v1.FeedAgentPromptAddress.1",
	"frontend.v1.FeedChild.3",
	"frontend.v1.FeedChildHead.1",
	"frontend.v1.FeedColdGateStanding.5",
	"frontend.v1.FeedColdGateStanding.6",
	"frontend.v1.FeedContextCutCompacted.2",
	"frontend.v1.FeedContextCutSummary.1",
	"frontend.v1.FeedMerge.5",
	"frontend.v1.FeedMergeHead.2",
	"frontend.v1.FeedMergeHead.5",
	"frontend.v1.FeedMergeHead.7",
	"frontend.v1.FeedMergeQueueEntry.5",
	"frontend.v1.FeedMergeTab.12",
	"frontend.v1.FeedMergeTab.3",
	"frontend.v1.FeedMergeTab.4",
	"frontend.v1.FeedMergeTab.5",
	"frontend.v1.FeedMergeTab.7",
	"frontend.v1.FeedMergeTab.8",
	"frontend.v1.FeedMergeTabConflictResolution.5",
	"frontend.v1.FeedMergeTabFixingTests.4",
	"frontend.v1.FeedMergeTabRebaseCommit.5",
	"frontend.v1.FeedMergeTabRebaseCommit.7",
	"frontend.v1.FeedMergeTabRebaseCommit.8",
	"frontend.v1.FeedMergeTabRebasing.6",
	"frontend.v1.FeedMergeTabResolvingConflicts.4",
	"frontend.v1.FeedMergeTabTests.3",
	"frontend.v1.FeedMergeTabTests.4",
	"frontend.v1.FeedMergeTabTests.6",
	"frontend.v1.FeedMergeTabTestsRun.4",
	"frontend.v1.FeedMergeTabTestsRunFixing.5",
	"frontend.v1.FeedMergeUpdate.1",
	"frontend.v1.FeedMergeUpdate.2",
	"frontend.v1.FeedMergeUpdate.3",
	"frontend.v1.FeedPeerMessage.1",
	"frontend.v1.FeedPeerMessage.2",
	"frontend.v1.FeedPermissionAbandoned.1",
	"frontend.v1.FeedPermissionAnswered.1",
	"frontend.v1.FeedPlanProse.1",
	"frontend.v1.FeedQuestionAnswered.1",
	"frontend.v1.FeedQuestionExpired.1",
	"frontend.v1.FeedQuoteBlock.1",
	"frontend.v1.FeedResponseNotice.1",
	"frontend.v1.FeedResponseProse.1",
	"frontend.v1.FeedResponseSuccess.2",
	"frontend.v1.FeedResponseUpdate.2",
	"frontend.v1.FeedSubagentResultReport.1",
	"frontend.v1.FeedTextBlock.1",
	"frontend.v1.FeedToolCallReturned.9",
	"frontend.v1.FeedTurnActivity.13",
	"frontend.v1.FeedTurnActivity.14",
	"frontend.v1.ProseBlock.3",
}

// retiredFields answers for every field retired since, by message and number.
var retiredFields = map[string]retiredField{
	"frontend.v1.TokenHeat.1": {layout: 283},
	"frontend.v1.FeedColdGateContextTokens.2": {
		neverStored: "a standing cold gate is published by the live gate and is never a durable row",
	},
}

// reservedUnder names every field number reserved in MSG or a message it
// reaches, as "<message>.<number>".
func reservedUnder(msg protoreflect.MessageDescriptor) map[string]bool {
	reserved := map[string]bool{}
	seen := map[protoreflect.FullName]bool{}
	var visit func(protoreflect.MessageDescriptor)
	visit = func(m protoreflect.MessageDescriptor) {
		if seen[m.FullName()] {
			return
		}
		seen[m.FullName()] = true
		ranges := m.ReservedRanges()
		for i := 0; i < ranges.Len(); i++ {
			for n := ranges.Get(i)[0]; n < ranges.Get(i)[1]; n++ {
				reserved[fmt.Sprintf("%s.%d", m.FullName(), n)] = true
			}
		}
		for i := 0; i < m.Fields().Len(); i++ {
			if child := m.Fields().Get(i).Message(); child != nil {
				visit(child)
			}
		}
	}
	visit(msg)
	return reserved
}

func TestEveryRetiredFeedFieldAnswersForItsStoredRows(t *testing.T) {
	// Arrange
	answered := map[string]bool{}
	for _, field := range retiredBeforeTheseAnswers {
		answered[field] = true
	}
	for field, became := range retiredFields {
		if answered[field] {
			t.Errorf("%s is answered for twice", field)
		}
		answered[field] = true
		if (became.layout == 0) == (became.neverStored == "") {
			t.Errorf("%s answers %+v, want exactly one of the step that rewrites its rows and why none is stored", field, became)
		}
		if became.layout != 0 && migrationTo(t, became.layout).Rewrite == nil {
			t.Errorf("%s names layout %d, whose step rewrites no stored row", field, became.layout)
		}
	}

	// Act
	reserved := reservedUnder((&frontendv1.FeedRow{}).ProtoReflect().Descriptor())

	// Assert
	for field := range reserved {
		if !answered[field] {
			t.Errorf("%s is retired and nothing says what became of the stored feed rows that carry it: add a layout step that rewrites them (retiredtokenheat.go is an example) and name it in retiredFields, or say there why no stored row carries it", field)
		}
	}
	for field := range answered {
		if !reserved[field] {
			t.Errorf("%s is answered for but is not a retired field a feed row reaches", field)
		}
	}
}
