package discover

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	sharedlogging "zettel/logging"
	"zettel/shim-claude-sidecar/internal/readmeter/readmetertest"
	"zettel/shim-claude-sidecar/internal/tail"
)

var testWorkspaceNonAlphanumeric = regexp.MustCompile(`[^A-Za-z0-9]`)

func TestResolveWorkspaceReadsCWDWithoutDecodingTheProjectSlug(t *testing.T) {
	// Arrange.
	root := t.TempDir()
	workspaceDir := filepath.Join(root, "work_tree")
	slug := testWorkspaceNonAlphanumeric.ReplaceAllString(workspaceDir, "-")
	projectDir := filepath.Join(root, "config", "projects", slug)
	if err := os.MkdirAll(projectDir, 0o755); err != nil {
		t.Fatalf("create project fixture: %v", err)
	}
	transcript := filepath.Join(projectDir, "session-1.jsonl")
	contents := "{\"type\":\"queue-operation\"}\n{\"cwd\":" + quotedJSON(t, workspaceDir) + "}\n"
	if err := os.WriteFile(transcript, []byte(contents), 0o600); err != nil {
		t.Fatalf("write transcript fixture: %v", err)
	}
	target := Target{Path: transcript, Kind: tail.KindSessionTranscript, SessionID: "session-1", ConfigRoot: filepath.Join(root, "config")}
	wantID, err := sharedlogging.WorkspaceID(workspaceDir)
	if err != nil {
		t.Fatalf("derive expected workspace id: %v", err)
	}

	// Act.
	got, err := ResolveWorkspace(target)

	// Assert.
	if err != nil {
		t.Fatalf("ResolveWorkspace = %v", err)
	}
	if got != (Attribution{Dir: workspaceDir, ID: wantID}) {
		t.Fatalf("attribution = %+v, want (%q, %q) matched to its project folder", got, workspaceDir, wantID)
	}
}

func TestResolveWorkspaceNeverDecodesTheLossyProjectDirectory(t *testing.T) {
	// Arrange.
	root := t.TempDir()
	projectDir := filepath.Join(root, "config", "projects", "-wrong-project")
	if err := os.MkdirAll(projectDir, 0o755); err != nil {
		t.Fatalf("create project fixture: %v", err)
	}
	transcript := filepath.Join(projectDir, "session-1.jsonl")
	if err := os.WriteFile(transcript, []byte("{\"cwd\":\"/actual/project\"}\n"), 0o600); err != nil {
		t.Fatalf("write transcript fixture: %v", err)
	}
	target := Target{Path: transcript, Kind: tail.KindSessionTranscript, SessionID: "session-1", ConfigRoot: filepath.Join(root, "config")}

	// Act.
	got, err := ResolveWorkspace(target)

	// Assert.
	if err != nil {
		t.Fatalf("ResolveWorkspace = %v", err)
	}
	if got.Dir != "/actual/project" {
		t.Fatalf("workspace dir = %q, want the transcript cwd rather than a decoded slug", got.Dir)
	}
}

func TestTranscriptCWDReadsACompleteTokenFromAGrowingRecord(t *testing.T) {
	// Arrange.
	path := filepath.Join(t.TempDir(), "session.jsonl")
	if err := os.WriteFile(path, []byte(`{"cwd":"/work/project","message":`), 0o600); err != nil {
		t.Fatalf("write growing transcript fixture: %v", err)
	}

	// Act.
	got, _, err := transcriptCWD(path, "-work-project")

	// Assert.
	if err != nil {
		t.Fatalf("transcriptCWD = %v", err)
	}
	if got != "/work/project" {
		t.Fatalf("cwd = %q, want the complete token from the growing record", got)
	}
}

// sessionTranscript writes a main transcript into the project folder named
// slug, one record per cwd, and answers the target that names it.
func sessionTranscript(t *testing.T, slug string, cwds ...string) Target {
	t.Helper()
	configRoot := filepath.Join(t.TempDir(), "config")
	projectDir := filepath.Join(configRoot, "projects", slug)
	if err := os.MkdirAll(projectDir, 0o755); err != nil {
		t.Fatalf("create project fixture: %v", err)
	}
	var contents string
	for _, cwd := range cwds {
		contents += "{\"cwd\":" + quotedJSON(t, cwd) + ",\"type\":\"user\"}\n"
	}
	transcript := filepath.Join(projectDir, "session-1.jsonl")
	if err := os.WriteFile(transcript, []byte(contents), 0o600); err != nil {
		t.Fatalf("write transcript fixture: %v", err)
	}
	return Target{Path: transcript, Kind: tail.KindSessionTranscript, SessionID: "session-1", ConfigRoot: configRoot}
}

func TestResolveWorkspaceAttributesTheCWDThatEncodesToTheProjectFolder(t *testing.T) {
	tests := []struct {
		name         string
		slug         string
		cwds         []string
		wantDir      string
		wantFallback bool
	}{
		{
			name:    "a single cwd matching its folder is attributed as before",
			slug:    "-work-ship-gns",
			cwds:    []string{"/work/ship-gns"},
			wantDir: "/work/ship-gns",
		},
		{
			name:    "a later cwd matching the folder wins over the first",
			slug:    "-work-ship-gns",
			cwds:    []string{"/work/iterm-2", "/work/iterm-2", "/work/ship-gns", "/work/iterm-2"},
			wantDir: "/work/ship-gns",
		},
		{
			name:         "no cwd matching the folder falls back to the first",
			slug:         "-elsewhere",
			cwds:         []string{"/work/iterm-2", "/work/ship-gns"},
			wantDir:      "/work/iterm-2",
			wantFallback: true,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Arrange.
			target := sessionTranscript(t, test.slug, test.cwds...)

			// Act.
			got, err := ResolveWorkspace(target)

			// Assert.
			if err != nil {
				t.Fatalf("ResolveWorkspace = %v", err)
			}
			if got.Dir != test.wantDir || got.FirstCWDFallback != test.wantFallback {
				t.Fatalf("attribution = %+v, want dir %q fallback %v", got, test.wantDir, test.wantFallback)
			}
		})
	}
}

func TestTranscriptCWDRefusesATranscriptWithNoCWDYet(t *testing.T) {
	// Arrange.
	path := filepath.Join(t.TempDir(), "session.jsonl")
	if err := os.WriteFile(path, []byte("{\"type\":\"queue-operation\"}\n"), 0o600); err != nil {
		t.Fatalf("write transcript fixture: %v", err)
	}

	// Act.
	_, _, err := transcriptCWD(path, "-work-project")

	// Assert.
	if !errors.Is(err, ErrNoCWDYet) {
		t.Fatalf("transcriptCWD error = %v, want ErrNoCWDYet", err)
	}
}

func quotedJSON(t *testing.T, value string) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal fixture string: %v", err)
	}
	return string(encoded)
}

func TestWhatTranscriptCWDReadsIsCounted(t *testing.T) {
	// Arrange.
	path := filepath.Join(t.TempDir(), "session.jsonl")
	content := `{"cwd":"/work/project"}` + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write fixture: %v", err)
	}

	// Act.
	got := readmetertest.Counted(t, "transcript", func() {
		if _, _, err := transcriptCWD(path, "-work-project"); err != nil {
			t.Fatalf("transcriptCWD: %v", err)
		}
	})

	// Assert.
	if got != len(content) {
		t.Fatalf("%d byte(s) counted, want the transcript's %d", got, len(content))
	}
}

// padding is records that name no cwd, more than `pieces` of cwdPiece of them.
func padding(pieces int) string {
	line := `{"n":"` + strings.Repeat("x", 1000) + `"}` + "\n"
	return strings.Repeat(line, pieces*cwdPiece/len(line)+1)
}

func TestTranscriptCWDReadsALongTranscriptFromBothEnds(t *testing.T) {
	const slug, old, moved = "-work-new", `{"cwd":"/work/old"}` + "\n", `{"cwd":"/work/new"}` + "\n"
	tests := []struct {
		name        string
		content     string
		want        string
		wantMatched bool
		// most is how many bytes may be read, 0 for the whole file and more.
		most int
	}{
		{name: "the first record names the folder", content: moved + padding(40), want: "/work/new", wantMatched: true, most: cwdPiece},
		{name: "a session that moved names it at the end", content: old + padding(40) + moved + padding(0), want: "/work/new", wantMatched: true, most: 2 * cwdPiece},
		{name: "a session that moved long before the end", content: old + padding(40) + moved + padding(3), want: "/work/new", wantMatched: true, most: 5 * cwdPiece},
		{name: "a session that moved again keeps its folder's directory", content: old + padding(2) + moved + old, want: "/work/new", wantMatched: true, most: 2 * cwdPiece},
		{name: "of two directories with one encoding the last is answered", content: old + padding(2) + `{"cwd":"/work.new"}` + "\n" + moved, want: "/work/new", wantMatched: true},
		{name: "no cwd names the folder", content: old + padding(2) + `{"cwd":"/work/other"}` + "\n", want: "/work/old"},
		{name: "the first cwd lies past the first piece", content: padding(2) + old + `{"cwd":"/work/other"}` + "\n", want: "/work/old"},
		{name: "the record that names it is cut by the first piece", content: `{"n":"` + strings.Repeat("x", cwdPiece) + `","cwd":"/work/new"}` + "\n", want: "/work/new", wantMatched: true},
		{name: "the last record is cut inside its cwd", content: old + padding(2) + moved + `{"cwd":"/wor`, want: "/work/new", wantMatched: true, most: 2 * cwdPiece},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			path := filepath.Join(t.TempDir(), "session.jsonl")
			if err := os.WriteFile(path, []byte(tc.content), 0o600); err != nil {
				t.Fatalf("write transcript fixture: %v", err)
			}
			var got string
			var matched bool
			var err error

			// Act.
			read := readmetertest.Counted(t, "transcript", func() { got, matched, err = transcriptCWD(path, slug) })

			// Assert.
			if err != nil || got != tc.want || matched != tc.wantMatched {
				t.Fatalf("transcriptCWD = %q (matched %t), %v; want %q (matched %t)", got, matched, err, tc.want, tc.wantMatched)
			}
			if tc.most != 0 && read > tc.most {
				t.Errorf("read %d byte(s) of %d, want at most %d", read, len(tc.content), tc.most)
			}
		})
	}
}

func TestTranscriptCWDFindsNoneInALongTranscriptThatHoldsNone(t *testing.T) {
	// Arrange.
	path := filepath.Join(t.TempDir(), "session.jsonl")
	if err := os.WriteFile(path, []byte(padding(2)), 0o600); err != nil {
		t.Fatalf("write transcript fixture: %v", err)
	}

	// Act.
	_, _, err := transcriptCWD(path, "-work-project")

	// Assert.
	if !errors.Is(err, ErrNoCWDYet) {
		t.Fatalf("transcriptCWD error = %v, want ErrNoCWDYet", err)
	}
}

func TestTranscriptCWDRefusesACWDThatIsNoPath(t *testing.T) {
	for name, content := range map[string]string{
		"in the first piece": `{"cwd":"work"}` + "\n",
		"at the end":         `{"cwd":"/work/old"}` + "\n" + padding(2) + `{"cwd":"work"}` + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			// Arrange.
			path := filepath.Join(t.TempDir(), "session.jsonl")
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatalf("write transcript fixture: %v", err)
			}

			// Act.
			got, _, err := transcriptCWD(path, "-work-project")

			// Assert.
			if err == nil || errors.Is(err, ErrNoCWDYet) || !strings.Contains(err.Error(), "invalid absolute cwd") {
				t.Fatalf("transcriptCWD = %q, %v; want the cwd refused", got, err)
			}
		})
	}
}

func TestARecordCutInsideItsCWDHoldsNoneYet(t *testing.T) {
	for _, line := range []string{`{"cwd":`, `{"cwd":"/work/pro`} {
		// Act.
		got, ok, err := cwdToken([]byte(line))

		// Assert.
		if ok || err != nil {
			t.Errorf("cwdToken(%s) = %q, %t, %v; want no cwd and no failure", line, got, ok, err)
		}
	}
}
