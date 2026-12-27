package turnpathtest

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"zettel/daemon/internal/classifier"
	"zettel/daemon/internal/netstate"
)

func TestTheJudgeAnswersItsLastRulingOrFailure(t *testing.T) {
	// Arrange
	d := New(t)
	ruled := classifier.Verdict{Route: classifier.RouteInterrupt, Reason: "the test says so"}
	failure := errors.New("the classifier is gone")

	// Act
	d.Judge.Rules(ruled)
	got, err := d.Judge.Judge(t.Context(), "running", "submitted")
	d.Judge.Fails(failure)
	_, failed := d.Judge.Judge(t.Context(), "running", "submitted")
	d.Judge.Rules(ruled)
	_, again := d.Judge.Judge(t.Context(), "running", "submitted")

	// Assert
	if got != ruled || err != nil {
		t.Errorf("the judge answered %v, %v; want its ruling", got, err)
	}
	if !errors.Is(failed, failure) {
		t.Errorf("the judge failed with %v, want %v", failed, failure)
	}
	if again != nil {
		t.Errorf("a ruling after a failure still fails with %v", again)
	}
}

func TestTheNetworkBlamesNothingUntilTold(t *testing.T) {
	// Arrange
	d := New(t)
	before := d.Network.Classify(t.Context(), "connection reset")
	blame := netstate.Verdict{Network: true, Detail: "the test says so"}

	// Act
	d.Network.Blames(blame)

	// Assert
	if before != (netstate.Verdict{}) {
		t.Errorf("the network blamed %v before the test said so", before)
	}
	if got := d.Network.Classify(t.Context(), "connection reset"); got != blame {
		t.Errorf("the network answered %v, want %v", got, blame)
	}
}

func TestAWorkspaceNeverRegisteredHasNoDirectory(t *testing.T) {
	// Arrange
	d := New(t)
	ws := d.RegisterWorkspace("feature")

	// Act
	dir, err := d.dirs.resolve(ws.ID)
	_, unknown := d.dirs.resolve("ws-never")

	// Assert
	if dir == "" || err != nil {
		t.Errorf("a registered workspace's directory = %q, %v", dir, err)
	}
	if unknown == nil {
		t.Error("a workspace never registered answered a directory")
	}
}

func TestTheVocabularyIsFoundFromAnyPackageOfTheRepository(t *testing.T) {
	// Act
	dir, err := vocabularyDir()

	// Assert
	if err != nil || filepath.Base(dir) != "vocab" {
		t.Fatalf("vocabularyDir = %q, %v; want the repository's src/proto/vocab", dir, err)
	}
}

func TestOutsideTheRepositoryNoVocabularyIsFound(t *testing.T) {
	// Arrange
	t.Chdir(t.TempDir())

	// Act
	dir, err := vocabularyDir()

	// Assert
	if err == nil || !strings.Contains(err.Error(), "src/proto/vocab") {
		t.Fatalf("vocabularyDir = %q, %v; want a refusal naming what was looked for", dir, err)
	}
}
