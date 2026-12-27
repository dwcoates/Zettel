package turnpathtest

import (
	"reflect"
	"testing"
)

func TestToldAnswersOneEdgeAboutOneWorkspaceInOrder(t *testing.T) {
	// Arrange
	told := &Told{}
	told.note("Edges.TurnStarted", "ws-1", "first")
	told.note("Edges.TurnStarted", "ws-2", "another workspace's")
	told.note("Edges.TurnEnded", "ws-1", "another edge")
	told.note("Edges.TurnStarted", "ws-1", "second")

	// Act
	said, count := told.Of("Edges.TurnStarted", "ws-1"), told.Count("Edges.TurnStarted", "ws-1")

	// Assert
	if want := []any{"first", "second"}; !reflect.DeepEqual(said, want) || count != 2 {
		t.Fatalf("the edge was told %v, %d time(s); want %v, twice", said, count, want)
	}
}

func TestToldAnswersNothingForAnEdgeNeverTold(t *testing.T) {
	// Arrange
	told := &Told{}

	// Act
	said, count := told.Of("Edges.TurnEnded", "ws-1"), told.Count("Edges.TurnEnded", "ws-1")

	// Assert
	if said != nil || count != 0 {
		t.Fatalf("an edge never told answers %v, %d time(s)", said, count)
	}
}
