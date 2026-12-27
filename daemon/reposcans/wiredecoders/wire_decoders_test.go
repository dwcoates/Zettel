package wiredecoders

// EVERY EMACS DECODER REFUSES A FIELD IT DOES NOT LIST
// (zettel-workspace-wire--check-keys in src/emacs/lisp/wire-*.el), so a field the daemon
// starts sending that Emacs's list lacks drops the whole message it rides. On
// 2026-10-29 the roster gained `cold_gates`, Emacs refused every roster that
// carried one, and switching workspaces broke until the decoder was taught it.
// These tests compare each decoder's list with its message's fields in the
// generated schema, so the omission fails the suite instead of the editor.
//
// The scan read only wire-common.el's helper until 2026-12-26, when
// SubmitPromptTurn gained `held` and Emacs reported every held prompt as failed:
// wire-verbs.el checks its keys through a helper of its own, under a let-bound
// message name, so both helpers and both spellings are read.
//
// Run by hand with -count=1: the files read here are outside this module, so
// Go's test cache does not see them change (the suite runner never caches).

import (
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
	"zettel/daemon/reposcans/internal/repofiles"
	"zettel/daemon/reposcans/internal/sourcescan"

	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	// The daemon's API, which registers every package its messages import.
	_ "zettel/proto/zettel/v1"
)

// checkKeys matches one key check, by either helper (wire-common.el's and
// wire-verbs.el's own). Its groups are the message argument, then, when the key
// list is literal, the object and the keys: (…--check-keys MESSAGE OBJECT
// '(key ...)), or nil.
var checkKeys = regexp.MustCompile(`\(zettel-workspace-wire(?:-verbs)?--check-keys\s+("[^"]+"|[^\s()]+|\()(?:\s+([^\s()]+|\([^()]*\))\s+(?:'\(([^)]*)\)|nil)\))?`)

// topLevelForm matches where a top-level form starts, and firstParameter a
// defun's name and its first parameter.
var (
	topLevelForm   = regexp.MustCompile(`(?m)^\(`)
	firstParameter = regexp.MustCompile(`^\(defun (\S+) \(([^\s)]+)`)
)

// computed are the key checks whose message name or key list is built in code,
// and the calls of a shared decoder that name no message, so this test cannot
// read them: by file, how many. A new one fails the test until it is counted
// here and its decoder is checked by hand (or, better, written with a literal
// list and a literal message name).
var computed = map[string]int{
	// The oneof-message decoder, whose keys are its arms'.
	"wire-common.el": 1,
	// The subject decoders, whose message names are arguments or concatenated
	// (3 checks, 3 calls), the open-tabs decoders, whose lists append their arms'
	// keys (4), and two other empty messages named in code.
	"wire-host.el": 12,
	// The lists that append their arms' keys, the roster row's identity-only
	// decoder, which narrows RosterRow on purpose, and the name priorities.
	"wire-roster.el": 6,
	// The generic helpers (ref arm, scalar fields, scalar arms), the arm makers
	// that take or build the message name (4 calls), PersistentWifiState, and
	// four compared by hand with the proto on 2026-12-26: SubmitPromptCommandPanel,
	// WorkspaceStatus and the two inner arms of SendBackloggedKeepalivesSkipped.
	"wire-verbs.el": 12,
}

// narrowed are the fields a decoder refuses ON PURPOSE, each with the
// contract that says the daemon never sends it there: by file, message and
// field. A decoder may narrow only what is listed here.
var narrowed = map[string]string{
	"wire-host.el/WatchDaemonResponse/newsDigest": "a webview stream's alone (endpoint_watch_daemon.proto); never sent to Emacs",
	"wire-roster.el/RosterSectionHeader/count":    "the Deploys section's header carries no count (wire-roster.el, roster-merged-section-header)",

	// The editor's requests are the user's own, with no placement, source branch,
	// landing target, transcript, subagent or effort, so it is never answered these.
	"wire-verbs.el/CreateWorkspaceError/blankPlacementSubsectionName": "answers a placement, which the editor never sends",
	"wire-verbs.el/CreateWorkspaceError/gatherNotGatherable":          "answers a placement, which the editor never sends",
	"wire-verbs.el/CreateWorkspaceError/gatherUnknownWorkspace":       "answers a placement, which the editor never sends",
	"wire-verbs.el/CreateWorkspaceError/placementOnChild":             "answers a placement, which the editor never sends",
	"wire-verbs.el/CreateWorkspaceError/placementRequiresWorkspace":   "answers a placement, which the editor never sends",
	"wire-verbs.el/CreateWorkspaceError/unknownPlacementSubsection":   "answers a placement, which the editor never sends",
	"wire-verbs.el/CreateWorkspaceError/effortCapabilitiesUnknown":    "answers an effort, which the editor never sends",
	"wire-verbs.el/CreateWorkspaceError/effortNotSupported":           "answers an effort, which the editor never sends",
	"wire-verbs.el/CreateWorkspaceError/originFetchFailed":            "answers a landing target or source branch, which the editor never sends",
	"wire-verbs.el/CreateWorkspaceError/originRemoteMissing":          "answers a landing target or source branch, which the editor never sends",
	"wire-verbs.el/CreateWorkspaceError/unknownLandingTarget":         "answers a landing target or source branch, which the editor never sends",
	"wire-verbs.el/CreateWorkspaceError/unknownSourceBranch":          "answers a landing target or source branch, which the editor never sends",
	"wire-verbs.el/CreateWorkspaceError/notATranscript":               "answers a transcript or subagent fork or a close-after, which the editor never sends",
	"wire-verbs.el/CreateWorkspaceError/transcriptMissing":            "answers a transcript or subagent fork or a close-after, which the editor never sends",
	"wire-verbs.el/CreateWorkspaceError/transcriptUnreadable":         "answers a transcript or subagent fork or a close-after, which the editor never sends",
	"wire-verbs.el/CreateWorkspaceError/unknownSubagent":              "answers a transcript or subagent fork or a close-after, which the editor never sends",
	"wire-verbs.el/CreateWorkspaceError/unknownCloseAfter":            "answers a transcript or subagent fork or a close-after, which the editor never sends",
	"wire-verbs.el/CreateWorkspaceError/requestedByDeployMediator":    "refuses only a workspace's own create, never the user's",
	"wire-verbs.el/CreateWorkspaceError/requestedWhileBypassingQueue": "refuses only a workspace's own create, never the user's",
	"wire-verbs.el/CreateWorkspaceError/staysOpenUnstated":            "refuses only a workspace's own create, never the user's",
	"wire-verbs.el/CreateWorkspaceResponse/waitingForRequesterTurn":   "answered only to a workspace forking itself (endpoint_create_workspace.proto)",
	"wire-verbs.el/FinishWorkspaceSuccess/finishesWhenTurnEnds":       "answered only to a workspace finishing itself",
	"wire-verbs.el/FinishWorkspaceSuccess/stands":                     "answered only to a finish that asked to stand, which the editor never sends",
	"wire-verbs.el/RestartWorkspaceResponse/scheduled":                "answers when_idle, which the editor never sends",
	"wire-verbs.el/SubmitPromptError/fanOutRefused":                   "refuses only an agent's prompt, never the user's",
	"wire-verbs.el/SubmitPromptError/slashCommandFromAgent":           "refuses only an agent's prompt, never the user's",
	"wire-verbs.el/SubmitPromptError/unknownSender":                   "refuses only an agent's prompt, never the user's",
}

// decoder is one key check whose message and keys are both readable.
type decoder struct {
	file    string
	message string
	keys    []string
}

// form is one top-level form of a wire file.
type form struct {
	file string
	text string
}

// formsOf answers TEXT's top-level forms, each from its opening parenthesis at
// column zero to the next one.
func formsOf(file, text string) []form {
	starts := topLevelForm.FindAllStringIndex(text, -1)
	out := make([]form, 0, len(starts))
	for i, at := range starts {
		end := len(text)
		if i+1 < len(starts) {
			end = starts[i+1][0]
		}
		out = append(out, form{file: file, text: text[at[0]:end]})
	}
	return out
}

// messageNamed answers the message ARGUMENT names inside FORM: a literal
// string, or a variable the form binds to one literal string alone. It answers
// "" for any other argument.
func messageNamed(form, argument string) string {
	if strings.HasPrefix(argument, `"`) {
		return strings.Trim(argument, `"`)
	}
	name := ""
	for _, m := range regexp.MustCompile(`\(`+regexp.QuoteMeta(argument)+`\s+"([^"]+)"\)`).FindAllStringSubmatch(form, -1) {
		if name != "" && name != m[1] {
			return ""
		}
		name = m[1]
	}
	return name
}

// decodersIn answers every key check in FORMS whose message and keys can be
// read, and how many of each file's cannot.
//
// A defun that checks a literal list for the message its first parameter names
// is a SHARED decoder: every call of it is read as that list checked for the
// message the call names.
func decodersIn(forms []form) ([]decoder, map[string]int) {
	var out []decoder
	other := map[string]int{}
	shared := map[string][]string{}
	for _, f := range forms {
		for _, m := range checkKeys.FindAllStringSubmatch(f.text, -1) {
			literal, keys := m[2] != "", strings.Fields(m[3])
			message := messageNamed(f.text, m[1])
			own := firstParameter.FindStringSubmatch(f.text)
			switch {
			case literal && message != "":
				out = append(out, decoder{file: f.file, message: message, keys: keys})
			case literal && own != nil && own[2] == m[1]:
				shared[own[1]] = keys
			default:
				other[f.file]++
			}
		}
	}
	for name, keys := range shared {
		call := regexp.MustCompile(`\(` + regexp.QuoteMeta(name) + `\s+("[^"]+"|[^\s()]+|\()`)
		for _, f := range forms {
			for _, m := range call.FindAllStringSubmatch(f.text, -1) {
				if message := messageNamed(f.text, m[1]); message != "" {
					out = append(out, decoder{file: f.file, message: message, keys: keys})
				} else {
					other[f.file]++
				}
			}
		}
	}
	return out, other
}

// readDecoders answers decodersIn over every wire file.
func readDecoders(t *testing.T) ([]decoder, map[string]int) {
	t.Helper()
	lispDir := filepath.Join(sourcescan.RepoRoot(t), "src", "emacs", "lisp")
	files, err := repofiles.Glob(filepath.Join(lispDir, "wire*.el"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no wire files under %s: %v", lispDir, err)
	}
	var forms []form
	for _, path := range files {
		text, err := repofiles.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		forms = append(forms, formsOf(filepath.Base(path), string(text))...)
	}
	return decodersIn(forms)
}

func TestDecodersInReadsEveryShapeOfKeyCheck(t *testing.T) {
	tests := []struct {
		name      string
		source    string
		want      []decoder
		wantOther map[string]int
	}{
		{
			name:   "a literal message through the common helper",
			source: `(defun d (v) (zettel-workspace-wire--check-keys "A" v '(x y)))`,
			want:   []decoder{{"w.el", "A", []string{"x", "y"}}},
		},
		{
			name:   "a let-bound message through the verbs helper",
			source: "(defun d (json)\n  (let ((message \"A\"))\n    (zettel-workspace-wire-verbs--check-keys message json '(x))))",
			want:   []decoder{{"w.el", "A", []string{"x"}}},
		},
		{
			name:   "a call of a shared decoder",
			source: "(defun s (message json)\n  (zettel-workspace-wire-verbs--check-keys message json nil))\n(defun d (json)\n  (s \"A\" json))",
			want:   []decoder{{"w.el", "A", []string{}}},
		},
		{
			name:      "a list built in code is counted",
			source:    `(defun d (v) (zettel-workspace-wire-verbs--check-keys "A" v keys))`,
			wantOther: map[string]int{"w.el": 1},
		},
		{
			name:      "a message bound to two names is counted",
			source:    `(defun d (v) (let ((m "A")) (let ((m "B")) (zettel-workspace-wire-verbs--check-keys m v '(x)))))`,
			wantOther: map[string]int{"w.el": 1},
		},
		{
			name:      "a shared decoder's call naming no message is counted",
			source:    "(defun s (message json)\n  (zettel-workspace-wire-verbs--check-keys message json nil))\n(defun d (name json)\n  (s (concat name \"A\") json))",
			wantOther: map[string]int{"w.el": 1},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			got, other := decodersIn(formsOf("w.el", tc.source))

			// Assert
			if !slices.EqualFunc(got, tc.want, func(a, b decoder) bool {
				return a.file == b.file && a.message == b.message && slices.Equal(a.keys, b.keys)
			}) {
				t.Errorf("decoders = %v, want %v", got, tc.want)
			}
			if !maps.Equal(other, tc.wantOther) {
				t.Errorf("unreadable = %v, want %v", other, tc.wantOther)
			}
		})
	}
}

// schema answers every message the daemon's API registers, by its short name.
func schema() map[string][]protoreflect.MessageDescriptor {
	out := map[string][]protoreflect.MessageDescriptor{}
	var walk func(protoreflect.MessageDescriptors)
	walk = func(ms protoreflect.MessageDescriptors) {
		for i := 0; i < ms.Len(); i++ {
			m := ms.Get(i)
			out[string(m.Name())] = append(out[string(m.Name())], m)
			walk(m.Messages())
		}
	}
	protoregistry.GlobalFiles.RangeFiles(func(fd protoreflect.FileDescriptor) bool {
		walk(fd.Messages())
		return true
	})
	return out
}

// jsonNames answers a message's fields as protojson names them.
func jsonNames(m protoreflect.MessageDescriptor) []string {
	fields := m.Fields()
	out := make([]string, 0, fields.Len())
	for i := 0; i < fields.Len(); i++ {
		out = append(out, fields.Get(i).JSONName())
	}
	sort.Strings(out)
	return out
}

func TestEveryEmacsDecoderListsExactlyItsMessagesFields(t *testing.T) {
	// Arrange
	decoders, _ := readDecoders(t)
	messages := schema()

	for _, d := range decoders {
		t.Run(d.file+"/"+d.message, func(t *testing.T) {
			// Act
			found := messages[d.message]

			// Assert
			if len(found) == 0 {
				t.Fatalf("%s checks the keys of %q, which the schema has no message named", d.file, d.message)
			}
			// A short name several packages share is matched by fields: the
			// decoder must match one of them exactly.
			var mismatches []string
			for _, m := range found {
				want := jsonNames(m)
				got := slices.Clone(d.keys)
				sort.Strings(got)
				if slices.Equal(got, want) {
					return
				}
				var missing, extra []string
				for _, k := range want {
					if !slices.Contains(got, k) && narrowed[d.file+"/"+d.message+"/"+k] == "" {
						missing = append(missing, k)
					}
				}
				for _, k := range got {
					if !slices.Contains(want, k) {
						extra = append(extra, k)
					}
				}
				if len(missing) == 0 && len(extra) == 0 {
					return
				}
				mismatches = append(mismatches, string(m.FullName())+": refuses "+strings.Join(missing, ", ")+"; lists unknown "+strings.Join(extra, ", "))
			}
			t.Fatalf("%s's decoder of %q does not list exactly its fields:\n  %s", d.file, d.message, strings.Join(mismatches, "\n  "))
		})
	}
}

// rosterRowOwnKeys matches the literal list of RosterRow's own fields in
// zettel-workspace-wire--roster-row-keys, and rosterRowArms the status arm table
// whose keys the list appends (wire-roster.el).
var (
	rosterRowOwnKeys = regexp.MustCompile(`\(defconst zettel-workspace-wire--roster-row-keys\s+\(append '\(([^)]*)\)\s+\(mapcar #'car zettel-workspace-wire-roster-row-status-arms\)\)`)
	rosterRowArms    = regexp.MustCompile(`(?s)\(defconst zettel-workspace-wire-roster-row-status-arms\s+'\((.*?)\)\s+"`)
	rosterRowArmKey  = regexp.MustCompile(`\((\w+)\s+:`)
)

// rosterRowKeys answers the keys SOURCE's RosterRow decoder lets through:
// the row's own fields and every status arm's key. It fails when either
// definition no longer has the shape this test reads.
func rosterRowKeys(t *testing.T, source string) []string {
	t.Helper()
	own := rosterRowOwnKeys.FindStringSubmatch(source)
	arms := rosterRowArms.FindStringSubmatch(source)
	if own == nil || arms == nil {
		t.Fatalf("wire-roster.el no longer defines zettel-workspace-wire--roster-row-keys as a literal list appended to the status arms' keys; teach this test its new shape")
	}
	keys := strings.Fields(own[1])
	for _, arm := range rosterRowArmKey.FindAllStringSubmatch(arms[1], -1) {
		keys = append(keys, arm[1])
	}
	sort.Strings(keys)
	return keys
}

// TestTheRosterRowDecoderListsExactlyItsMessagesFields reads the one key
// check whose list is built in code and rides every roster push. On
// 2026-11-20 the row gained `open_owned_pull_request`, the list lacked it,
// and Emacs refused every roster until the decoder was taught the field:
// the literal scan above passes a computed list over.
func TestTheRosterRowDecoderListsExactlyItsMessagesFields(t *testing.T) {
	// Arrange
	source, err := repofiles.ReadFile(filepath.Join(sourcescan.RepoRoot(t), "src", "emacs", "lisp", "wire-roster.el"))
	if err != nil {
		t.Fatalf("read wire-roster.el: %v", err)
	}
	var want []string
	for _, m := range schema()["RosterRow"] {
		if m.ParentFile().Package() == "frontend.v1" {
			want = jsonNames(m)
		}
	}
	if want == nil {
		t.Fatalf("the schema has no frontend.v1.RosterRow")
	}

	// Act
	got := rosterRowKeys(t, string(source))

	// Assert
	if !slices.Equal(got, want) {
		t.Fatalf("wire-roster.el's RosterRow decoder does not list exactly its fields:\n  lists   %v\n  message %v", got, want)
	}
}

func TestRosterRowKeysReadsTheOwnFieldsAndEveryStatusArm(t *testing.T) {
	tests := []struct {
		name   string
		source string
		want   []string
	}{
		{
			name: "own fields and arms, sorted",
			source: `(defconst zettel-workspace-wire-roster-row-status-arms
  '((thinking :thinking decode-thinking)
    (vendorSilent :vendor-silent
                  decode-vendor-silent))
  "Arms.")
(defconst zettel-workspace-wire--roster-row-keys
  (append '(workspace name)
          (mapcar #'car zettel-workspace-wire-roster-row-status-arms))
  "Keys.")`,
			want: []string{"name", "thinking", "vendorSilent", "workspace"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			got := rosterRowKeys(t, tc.source)

			// Assert
			if !slices.Equal(got, tc.want) {
				t.Fatalf("rosterRowKeys = %v, want %v", got, tc.want)
			}
		})
	}
}

// revisionSuccessKeys matches the literal key list of the shared decoder of a
// success holding a roster revision alone (wire-common.el), and
// revisionSuccessCall each call of it with the message it decodes.
var (
	revisionSuccessKeys = regexp.MustCompile(`(?s)\(defun zettel-workspace-wire--decode-roster-revision-success .*?\(zettel-workspace-wire--check-keys message-name object '\(([^)]*)\)\)`)
	revisionSuccessCall = regexp.MustCompile(`\(zettel-workspace-wire--decode-roster-revision-success\s+"([^"]+)"`)
)

// TestEveryRosterRevisionSuccessHoldsThatFieldAlone compares the shared
// decoder's one key list with every message decoded through it: the literal
// scan above passes the helper over, since its message name is an argument.
func TestEveryRosterRevisionSuccessHoldsThatFieldAlone(t *testing.T) {
	// Arrange
	lispDir := filepath.Join(sourcescan.RepoRoot(t), "src", "emacs", "lisp")
	common, err := repofiles.ReadFile(filepath.Join(lispDir, "wire-common.el"))
	if err != nil {
		t.Fatalf("read wire-common.el: %v", err)
	}
	list := revisionSuccessKeys.FindSubmatch(common)
	if list == nil {
		t.Fatalf("wire-common.el's roster-revision success decoder no longer checks a literal key list; teach this test its new shape")
	}
	keys := strings.Fields(string(list[1]))
	files, err := repofiles.Glob(filepath.Join(lispDir, "wire*.el"))
	if err != nil {
		t.Fatalf("list the wire files under %s: %v", lispDir, err)
	}
	var decoded []string
	for _, path := range files {
		text, err := repofiles.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		for _, m := range revisionSuccessCall.FindAllSubmatch(text, -1) {
			decoded = append(decoded, string(m[1]))
		}
	}
	if len(decoded) == 0 {
		t.Fatalf("no wire file under %s decodes a message through the roster-revision success decoder", lispDir)
	}
	messages := schema()

	for _, name := range decoded {
		t.Run(name, func(t *testing.T) {
			// Act
			found := messages[name]

			// Assert
			if len(found) == 0 {
				t.Fatalf("the schema has no message named %q", name)
			}
			for _, m := range found {
				if want := jsonNames(m); !slices.Equal(keys, want) {
					t.Errorf("%s holds %v, but its shared decoder lists %v", m.FullName(), want, keys)
				}
			}
		})
	}
}

func TestEveryNarrowingNamesAFieldItsMessageHas(t *testing.T) {
	// Arrange
	messages := schema()

	for key := range narrowed {
		t.Run(key, func(t *testing.T) {
			// Act
			parts := strings.Split(key, "/")
			found := false
			for _, m := range messages[parts[1]] {
				if m.Fields().ByJSONName(parts[2]) != nil {
					found = true
				}
			}

			// Assert
			if len(parts) != 3 || !found {
				t.Fatalf("narrowing %q names no field of its message", key)
			}
		})
	}
}

func TestEveryComputedEmacsKeyCheckIsCounted(t *testing.T) {
	// Arrange / Act
	_, other := readDecoders(t)

	// Assert
	for file, n := range other {
		if computed[file] != n {
			t.Errorf("%s has %d key checks this test cannot read, %d counted: count a new one in `computed` and check its decoder by hand", file, n, computed[file])
		}
	}
	for file, n := range computed {
		if other[file] != n {
			t.Errorf("`computed` counts %d unreadable key checks in %s, which has %d", n, file, other[file])
		}
	}
}
