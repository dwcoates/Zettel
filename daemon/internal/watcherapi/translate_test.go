package watcherapi

import (
	"testing"

	watcherv1 "zettel/proto/watcher/v1"
	zettelv1 "zettel/proto/zettel/v1"
)

func TestTranslateAnswersTheMirrorFieldForField(t *testing.T) {
	// Arrange
	from := &watcherv1.UnsubscribePullRequestResponse{Result: &watcherv1.UnsubscribePullRequestResponse_Success{Success: &watcherv1.UnsubscribePullRequestSuccess{
		Ended: &watcherv1.UnsubscribePullRequestSuccess_Unsubscribed{Unsubscribed: &watcherv1.UnsubscribePullRequestSuccessUnsubscribed{}}}}}

	// Act
	got := Translate(from, &zettelv1.UnsubscribePullRequestResponse{})

	// Assert
	if got.GetSuccess().GetUnsubscribed() == nil {
		t.Fatalf("Translate = %v, want the unsubscribed arm", got)
	}
}

func TestTranslatePanicsOnAMessageThatDoesNotReadAsItsMirror(t *testing.T) {
	// Arrange: a string read as a message field is no mirror.
	from := &watcherv1.ReadGateChecksRequest{Path: "x"}
	defer func() {
		// Assert
		if recover() == nil {
			t.Fatal("Translate read a message that is no mirror")
		}
	}()

	// Act
	Translate(from, &zettelv1.SubscribePullRequestResponse{})
}
