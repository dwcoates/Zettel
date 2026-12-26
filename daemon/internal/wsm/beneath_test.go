package wsm

import (
	"context"
	"testing"
)

// answeringDB is a client whose two answers name it.
type answeringDB struct{ DB }

func (answeringDB) MergeRequestedOf(context.Context, WorkspaceID) (bool, error) { return true, nil }
func (answeringDB) ReadOnly() bool                                              { return true }

// notReadOnly answers one method in the client's place.
type notReadOnly struct{}

func (notReadOnly) ReadOnly() bool { return false }

// A METHOD THE OBSERVER HAS IS THE OBSERVER'S, and every other is the client's.
func TestAnObserversMethodAnswersInPlaceOfTheClientBeneathIt(t *testing.T) {
	// Arrange
	var composed DB = struct {
		notReadOnly
		Beneath
	}{Beneath: Beneath{answeringDB{}}}

	// Act
	readOnly := composed.ReadOnly()
	requested, err := composed.MergeRequestedOf(context.Background(), "ws-1")

	// Assert
	if readOnly {
		t.Error("ReadOnly was the client's, want the observer's in its place")
	}
	if err != nil || !requested {
		t.Errorf("MergeRequestedOf = (%v, %v), want the client's own answer", requested, err)
	}
}
