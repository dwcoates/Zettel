package server

import (
	"fmt"
	"testing"

	zettelv1 "zettel/proto/zettel/v1"
)

// progressPush is a push told apart by OP.
func progressPush(op string) addressedPush {
	return addressedPush{push: &zettelv1.WatchDaemonResponse{Push: &zettelv1.WatchDaemonResponse_MutationProgress{
		MutationProgress: &zettelv1.WorkspaceMutationProgress{OpId: op}}}}
}

func TestAnEditorQueueGivesBackEveryPushInOrder(t *testing.T) {
	// Arrange: more pushes than any reader took in between.
	const pushes = 1000
	q := newEditorQueue()
	for i := range pushes {
		q.put(progressPush(fmt.Sprint(i)))
	}

	// Act / Assert: ready is signalled again for as long as one waits.
	for i := range pushes {
		<-q.ready
		push, waited := q.take()
		if got := push.push.GetMutationProgress().GetOpId(); !waited || got != fmt.Sprint(i) {
			t.Fatalf("take %d = (%q, %v), want the pushes in the order they were put", i, got, waited)
		}
	}
}

func TestAnEmptiedEditorQueueIsNotReady(t *testing.T) {
	// Arrange
	q := newEditorQueue()
	q.put(progressPush("only"))
	<-q.ready

	// Act
	q.take()

	// Assert
	if _, waited := q.take(); waited {
		t.Fatal("an emptied queue gave a push back")
	}
	select {
	case <-q.ready:
		t.Fatal("an emptied queue still signals a push")
	default:
	}
}

func TestAnEditorQueueEmptiedPastItsSignalAnswersNothing(t *testing.T) {
	// Arrange: a reader that drains without waiting leaves the signal behind.
	q := newEditorQueue()
	q.put(progressPush("only"))
	q.take()

	// Act
	<-q.ready
	_, waited := q.take()

	// Assert
	if waited {
		t.Fatal("a signal left behind gave a push that is gone")
	}
}
