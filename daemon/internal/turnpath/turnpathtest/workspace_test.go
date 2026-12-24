package turnpathtest

import (
	"testing"

	conversationv1 "zettel/proto/conversation/v1"

	"zettel/daemon/internal/classifier"
	"zettel/daemon/internal/promptqueue"
	"zettel/daemon/internal/resolve/sidebar"
)

func TestAWorkspaceRegisteredWithNoSessionStartsOneAtItsFirstPrompt(t *testing.T) {
	// Arrange
	d := New(t)
	ws := d.RegisterWorkspace("feature")

	// Act
	turn := ws.Submit("first")

	// Assert
	if got := d.Told.Count("Sessions.Revive", ws.ID); got != 1 || ws.Running() != turn {
		t.Fatalf("the prompt revived %d session(s) and the shim runs %q; want one, running %q", got, ws.Running(), turn)
	}
}

func TestStartingASessionThatIsUpStartsNothing(t *testing.T) {
	// Arrange
	d := New(t)
	ws := d.OpenWorkspace("feature")
	up, _ := ws.sessionWatcher()

	// Act
	ws.StartSession()

	// Assert
	if got, _ := ws.sessionWatcher(); got != up {
		t.Fatal("a second watcher was started over a session that is up")
	}
}

func TestAnInterruptEndsTheRunningTurn(t *testing.T) {
	// Arrange
	d := New(t)
	ws := d.OpenWorkspace("feature")
	turn := ws.Submit("first")

	// Act
	ws.Interrupt()

	// Assert
	if got := d.Told.Of("Shim.KillTurn", ws.ID); len(got) != 1 || got[0] != turn || ws.Running() != "" {
		t.Fatalf("the shim was told to kill %v and runs %q; want the turn killed and none running", got, ws.Running())
	}
	if got := d.Told.Count("Deps.TurnEnded", ws.ID); got != 1 {
		t.Fatalf("%d turn(s) ended, want the interrupted one", got)
	}
}

// TestAStoppedTurnStandsUntilItsEndIsServed proves the state between a kill the
// shim confirmed and the turn's end: a prompt sent then is held, unjudged, and
// runs next.
func TestAStoppedTurnStandsUntilItsEndIsServed(t *testing.T) {
	// Arrange
	d := New(t)
	ws := d.OpenWorkspace("feature")
	first := ws.Submit("first")

	// Act
	ws.Stop()
	stopping := ws.Running()
	second := ws.Submit("second")
	held := ws.Shown().Held
	ws.EndStopped()

	// Assert
	if stopping != first || len(held) != 1 || ws.Running() != second {
		t.Fatalf("after the stop turn %q ran with %q held, then %q; want %q with the second prompt held, then %q", stopping, held, ws.Running(), first, second)
	}
}

// TestAPromptJudgedToInterruptEndsTheRunningTurn proves the queue's own
// interrupt, whose killed turn the shim ends by itself.
func TestAPromptJudgedToInterruptEndsTheRunningTurn(t *testing.T) {
	// Arrange
	d := New(t)
	d.Judge.Rules(classifier.Verdict{Route: classifier.RouteInterrupt, Reason: "the test says so"})
	ws := d.OpenWorkspace("feature")
	first := ws.Submit("first")

	// Act
	second := ws.Submit("instead")

	// Assert
	if got := d.Told.Of("Shim.KillTurn", ws.ID); len(got) != 1 || got[0] != first || ws.Running() != second {
		t.Fatalf("the shim was told to kill %v and runs %q; want %q killed and %q running", got, ws.Running(), first, second)
	}
}

// TestWorkIsServedInTheTurnItNames proves ServeIn: a frame of a turn that ended
// is kept under that turn.
func TestWorkIsServedInTheTurnItNames(t *testing.T) {
	// Arrange
	d := New(t)
	ws := d.OpenWorkspace("feature")
	turn := ws.Submit("first")
	ws.Answer("one")

	// Act
	ws.ServeIn(turn, MainAgent, BashStarted("bash-1", "npm test"))

	// Assert
	book := ws.shim.books[MainAgent]
	if got := book[len(book)-1].GetTurn().GetValue(); got != string(turn) {
		t.Fatalf("the frame was served in turn %q, want %q", got, turn)
	}
}

func TestAFailedTurnEnds(t *testing.T) {
	// Arrange
	d := New(t)
	d.JudgesItsOwnWarnings()
	ws := d.OpenWorkspace("feature")
	ws.Submit("first")

	// Act
	ws.Fail(&conversationv1.AgentFailure{Failure: &conversationv1.AgentFailure_ApiRequestFailed{ApiRequestFailed: &conversationv1.ApiRequestFailed{
		Kind: &conversationv1.ApiRequestFailed_Overloaded{Overloaded: &conversationv1.ApiOverloaded{}},
	}}})

	// Assert
	if got := d.Told.Count("Deps.TurnEnded", ws.ID); got != 1 || ws.Running() != "" {
		t.Fatalf("%d turn(s) ended with %q running, want the failed one and none", got, ws.Running())
	}
}

func TestSubmitAsChangesTheSubmission(t *testing.T) {
	// Arrange
	d := New(t)
	ws := d.OpenWorkspace("feature")

	// Act
	turn, _ := ws.SubmitAs("first", func(sub *promptqueue.Submission) { sub.Turn = "turn-named" })

	// Assert
	if turn != "turn-named" || ws.Running() != "turn-named" {
		t.Fatalf("submitted %q and the shim runs %q, want the turn the change named", turn, ws.Running())
	}
}

func TestAChildIsRegisteredUnderItsParent(t *testing.T) {
	// Arrange
	d := New(t)
	parent := d.RegisterWorkspace("parent")

	// Act
	child := parent.RegisterChild("child")

	// Assert
	record, err := d.DB.Workspace(t.Context(), child.ID)
	if err != nil || record.Parent == nil || *record.Parent != parent.ID {
		t.Fatalf("the child's record is %+v, %v; want it under %s", record, err, parent.ID)
	}
}

func TestListRegistryListsWhatTheStateHoldsWithTheChange(t *testing.T) {
	// Arrange
	d := New(t)
	ws := d.RegisterWorkspace("feature")

	// Act
	d.ListRegistry(func(registry *sidebar.Registry) {
		for i := range registry.Workspaces {
			if registry.Workspaces[i].ID == ws.ID {
				registry.Workspaces[i].Name = "renamed"
			}
		}
	})

	// Assert
	if got := ws.Row().GetName().GetText(); got != "renamed" {
		t.Fatalf("the row is named %q, want the changed name", got)
	}
}
