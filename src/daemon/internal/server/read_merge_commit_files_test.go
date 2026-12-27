package server

import (
	"context"
	"testing"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	"zettel/daemon/internal/mergeapi"
	zettelv1 "zettel/proto/zettel/v1"
)

// readCommitFiles asks for the files of commit SHA in the harness workspace.
func readCommitFiles(h *harness, sha string) (*connect.Response[zettelv1.ReadMergeCommitFilesResponse], error) {
	return h.Client.ReadMergeCommitFiles(context.Background(), connect.NewRequest(
		&zettelv1.ReadMergeCommitFilesRequest{Workspace: ref(), Sha: sha}))
}

func TestReadMergeCommitFilesAnswersTheCommitsFiles(t *testing.T) {
	// Arrange
	h := newHarness(t)
	want := &zettelv1.ReadMergeCommitFilesSuccess{Paths: []string{"a.go"}}
	h.Merge.commitFiles = map[string]*zettelv1.ReadMergeCommitFilesSuccess{"abcdef0": want}

	// Act
	resp, err := readCommitFiles(h, "abcdef0")

	// Assert
	if err != nil || !proto.Equal(resp.Msg.GetSuccess(), want) {
		t.Fatalf("ReadMergeCommitFiles = (%v, %v), want %v", resp, err, want)
	}
}

func TestReadMergeCommitFilesRefusesACommitGitCannotRead(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.Merge.logErr = &mergeapi.RefusalError{Arm: mergeapi.ArmUnknownCommit, Reason: "gone"}

	// Act
	resp, err := readCommitFiles(h, "abcdef0")

	// Assert
	if err != nil || resp.Msg.GetError().GetUnknownCommit() == nil {
		t.Fatalf("ReadMergeCommitFiles = (%v, %v), want unknown_commit", resp, err)
	}
}

func TestReadMergeCommitFilesRefusesANameThatIsNoSha(t *testing.T) {
	cases := []struct{ name, sha string }{
		{"empty", ""},
		{"too short", "abc"},
		{"revision syntax", "abcdef0^"},
		{"not hexadecimal", "mainbranch"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)

			// Act
			_, err := readCommitFiles(h, c.sha)

			// Assert
			if connect.CodeOf(err) != connect.CodeInvalidArgument {
				t.Fatalf("ReadMergeCommitFiles(%q) = %v, want InvalidArgument", c.sha, err)
			}
		})
	}
}
