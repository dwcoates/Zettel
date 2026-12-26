package wsm

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"zettel/daemon/internal/semver"
)

func TestARequestKeepsItsVersionIncrementInTheQueue(t *testing.T) {
	tests := []struct {
		name    string
		version *VersionIncrement
	}{
		{name: "a changelog line", version: &VersionIncrement{ChangelogLine: "Fix the footer"}},
		{name: "a major", version: &VersionIncrement{Major: true, ChangelogLine: "Zettel 1.0"}},
		{name: "no increment", version: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _ := testStore(t)
			ws := testWorkspace(t, s)
			repo := RepoKey(t.TempDir())
			source := MergeSource{Kind: MergeSourceOwnBranch, Version: tt.version}

			// Act
			err := s.RequestMerge(context.Background(), repo, ws.ID, source, time.Unix(100, 0))
			queue, readErr := s.MergeQueue(context.Background(), repo)

			// Assert
			if err != nil || readErr != nil || len(queue) != 1 {
				t.Fatalf("RequestMerge = %v, MergeQueue = %+v, %v; want one request", err, queue, readErr)
			}
			got := queue[0].Source.Version
			if (got == nil) != (tt.version == nil) || (got != nil && *got != *tt.version) {
				t.Fatalf("Version = %+v, want %+v", got, tt.version)
			}
		})
	}
}

func TestAVersionIncrementThatContradictsItsSourceIsInvalid(t *testing.T) {
	tests := []struct {
		name   string
		source MergeSource
		want   string
	}{
		{name: "a blank changelog line", source: MergeSource{Kind: MergeSourceOwnBranch, Version: &VersionIncrement{}}, want: "one non-blank changelog line"},
		{name: "a changelog line of two lines", source: MergeSource{Kind: MergeSourceOwnBranch, Version: &VersionIncrement{ChangelogLine: "a\nb"}}, want: "one non-blank changelog line"},
		{name: "a whitespace changelog line", source: MergeSource{Kind: MergeSourceOwnBranch, Version: &VersionIncrement{ChangelogLine: "  "}}, want: "one non-blank changelog line"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange in the table. Act.
			err := tt.source.Validate()

			// Assert
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("validate = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestAHalfRecordedVersionIncrementIsRefusedOnRead(t *testing.T) {
	tests := []struct {
		name   string
		update string
	}{
		{name: "a part without a line", update: `UPDATE merge_queue SET source_version_part = 1 WHERE workspace_id = ?`},
		{name: "a line without a part", update: `UPDATE merge_queue SET source_changelog_line = 'x' WHERE workspace_id = ?`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _ := testStore(t)
			ws := testWorkspace(t, s)
			repo := RepoKey(t.TempDir())
			if err := s.RequestMerge(context.Background(), repo, ws.ID, MergeSource{Kind: MergeSourceOwnBranch}, time.Unix(100, 0)); err != nil {
				t.Fatalf("RequestMerge: %v", err)
			}
			corrupt(t, s, tt.update, ws.ID)

			// Act
			_, err := s.MergeQueue(context.Background(), repo)

			// Assert
			var decode *DecodeError
			if !errors.As(err, &decode) || decode.Field != "version" {
				t.Fatalf("MergeQueue = %v, want a version DecodeError", err)
			}
		})
	}
}

// An earlier build stored the part its agent named. It reads as a say with no
// major, so the landing decides the part.
func TestAStoredMinorOrPatchFromAnEarlierBuildReadsAsNoMajor(t *testing.T) {
	tests := []struct {
		name string
		part semver.Part
	}{
		{name: "a stored minor", part: semver.Minor},
		{name: "a stored patch", part: semver.Patch},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got, err := scanVersion(sql.NullInt64{Int64: int64(tt.part), Valid: true}, sql.NullString{String: "Fix it", Valid: true})

			// Assert
			if err != nil || got == nil || *got != (VersionIncrement{ChangelogLine: "Fix it"}) {
				t.Fatalf("scanVersion = %+v, %v; want the line with no major", got, err)
			}
		})
	}
}

func TestAStoredVersionPartThatIsNoPartIsRefused(t *testing.T) {
	// Act
	_, err := scanVersion(sql.NullInt64{Int64: 9, Valid: true}, sql.NullString{String: "x", Valid: true})

	// Assert
	if err == nil {
		t.Fatal("scanVersion = nil error, want the bad part refused")
	}
}

// A batch an earlier build chose recorded the part each agent named. It still
// decodes, and the part is not read.
func TestABatchMemberAnEarlierBuildRecordedStillDecodes(t *testing.T) {
	// Arrange
	stored := []byte(`{"workspace":"ws-a","name":"a","branch":"a","part":"minor","changelog_line":"adds a."}`)

	// Act
	var got BatchMember
	err := json.Unmarshal(stored, &got)

	// Assert
	if err != nil || got.Major || got.ChangelogLine != "adds a." {
		t.Fatalf("BatchMember = %+v, %v; want its line with no major", got, err)
	}
}
