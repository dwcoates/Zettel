package merge

import (
	"context"
	"errors"
	"slices"
	"testing"

	"zettel/daemon/internal/mergeapi"
	"zettel/shared/gitclient"
)

func TestCommitFilesListsWhatTheCommitChanged(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.git.changed = []string{"a.go", "b.go"}

	// Act
	got, err := h.o.CommitFiles(context.Background(), theWorkspace, "/w", "abcdef0")

	// Assert
	if err != nil || !slices.Equal(got.GetPaths(), []string{"a.go", "b.go"}) {
		t.Fatalf("CommitFiles = (%v, %v), want a.go and b.go", got, err)
	}
	if !slices.Contains(h.git.rangesAsked, "abcdef0^..abcdef0") {
		t.Fatalf("ranges asked = %v, want the commit against its parent", h.git.rangesAsked)
	}
}

func TestCommitFilesRefusesACommitGitCannotResolve(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.git.changedErr = &gitclient.Error{ExitCode: 128}

	// Act
	_, err := h.o.CommitFiles(context.Background(), theWorkspace, "/w", "abcdef0")

	// Assert
	var refusal *RefusalError
	if !errors.As(err, &refusal) || refusal.Arm != mergeapi.ArmUnknownCommit {
		t.Fatalf("err = %v, want an unknown_commit refusal", err)
	}
}

func TestCommitFilesSurfacesAFailureThatIsNotGits(t *testing.T) {
	// Arrange
	h := newHarness(t)
	want := errors.New("boom")
	h.git.changedErr = want

	// Act
	_, err := h.o.CommitFiles(context.Background(), theWorkspace, "/w", "abcdef0")

	// Assert
	if !errors.Is(err, want) {
		t.Fatalf("err = %v, want %v", err, want)
	}
}
