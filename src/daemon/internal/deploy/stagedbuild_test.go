package deploy

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// stagedBuildFile is what the checkout's build scripts stage and this package
// asks for, reads and installs. tools/build/test-build-frontend.sh and
// tools/test/test-wifi-helper.sh hold the scripts to it.
const stagedBuildFile = "../../../proto/vocab/staged-build.json"

type stagedBuild struct {
	Comment            []string         `json:"_comment"`
	Artifacts          []stagedArtifact `json:"artifacts"`
	StampKinds         []string         `json:"stamp_kinds"`
	OutcomeLine        string           `json:"outcome_line"`
	Unstaged           []string         `json:"unstaged_targets"`
	WebappEntry        string           `json:"webapp_entry"`
	LauncherExecutable string           `json:"launcher_executable"`
	WifiHelperCommand  string           `json:"wifi_helper_command"`
	// WifiHelperRetired are commands a serving daemon has compiled in.
	WifiHelperRetired    []string `json:"wifi_helper_retired_commands"`
	WifiHelperSourceHash string   `json:"wifi_helper_source_hash"`
}

type stagedArtifact struct {
	Target  string `json:"target"`
	Name    string `json:"name"`
	Path    string `json:"path"`
	Stamp   string `json:"stamp"`
	Retired bool   `json:"retired"`
}

func readStagedBuild(t *testing.T) stagedBuild {
	t.Helper()
	raw, err := os.ReadFile(stagedBuildFile)
	if err != nil {
		t.Fatalf("read %s: %v", stagedBuildFile, err)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var v stagedBuild
	if err := decoder.Decode(&v); err != nil {
		t.Fatalf("parse %s: %v", stagedBuildFile, err)
	}
	return v
}

// asked are the artifacts the daemon still asks the script for.
func (v stagedBuild) asked() []stagedArtifact {
	return slices.DeleteFunc(slices.Clone(v.Artifacts), func(a stagedArtifact) bool { return a.Retired })
}

// stageInto writes under dir exactly the files the vocabulary says a build
// stages for the artifacts the daemon asks for, each with content of its own.
func (v stagedBuild) stageInto(t *testing.T, dir string) {
	t.Helper()
	for _, a := range v.asked() {
		path := filepath.Join(dir, a.Path)
		switch a.Target {
		case "webapp":
			writeFile(t, filepath.Join(path, "index.html"), "<script "+strings.ReplaceAll(v.WebappEntry, "{hash}", "Staged_1-x")+"></script>")
		case LauncherTarget:
			writeFile(t, filepath.Join(path, v.LauncherExecutable), "the staged "+a.Name)
		default:
			writeFile(t, path, "the staged "+a.Name)
		}
		for _, kind := range v.StampKinds {
			writeFile(t, filepath.Join(dir, a.Stamp+kind), "the "+kind+" of "+a.Name)
		}
	}
}

func TestTheDeployBuildsTheVocabularysTargets(t *testing.T) {
	// Arrange
	v := readStagedBuild(t)
	b, _, _ := newScriptBuilder(t, nil)
	b.Launcher = true
	want := slices.Clone(v.Unstaged)
	for _, a := range v.asked() {
		want = append(want, a.Target)
	}

	// Act
	var got []string
	for _, step := range buildSteps(t, b, "/staging/1") {
		got = append(got, step.name)
		if step.argv[len(step.argv)-1] != step.name {
			t.Errorf("step %q runs the script's target %q", step.name, step.argv[len(step.argv)-1])
		}
	}

	// Assert
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("the deploy builds %v; %s lists %v", got, stagedBuildFile, want)
	}
}

// Every file the vocabulary names is read from its staged path and installed
// at its live one, and nothing the install looks for is missing from it.
func TestTheDeployInstallsEverythingTheVocabularyStages(t *testing.T) {
	// Arrange
	v := readStagedBuild(t)
	h := newLauncherHarness(t, "")
	staging := t.TempDir()
	v.stageInto(t, staging)
	liveOf := func(rel string) string {
		name, inCacheBin := strings.CutPrefix(rel, "cache-bin/")
		daemonFile, inDaemon := strings.CutPrefix(rel, "daemon/bin/")
		shimFile, inShim := strings.CutPrefix(rel, "agent-shim/claude/shim/dist/")
		webappFile, inWebapp := strings.CutPrefix(rel, "webapp/dist/")
		switch {
		// The staged paths are fixed; the live ones are the checkout layout's.
		case inDaemon:
			return filepath.Join(h.live.ModuleRoot, "src/daemon/bin", daemonFile)
		case inShim:
			return filepath.Join(h.live.ModuleRoot, "src/shim/claude/dist", shimFile)
		case inWebapp:
			return filepath.Join(h.live.ModuleRoot, "src/webapp/dist", webappFile)
		case strings.HasPrefix(strings.TrimPrefix(name, "."), LauncherBundle):
			return filepath.Join(h.live.Applications, name)
		case inCacheBin:
			return h.live.CacheBinPath(name)
		default:
			return filepath.Join(h.live.ModuleRoot, rel)
		}
	}

	// Act
	fresh, err := h.d.hashStaged(Staged{Dir: staging})
	if err != nil {
		t.Fatalf("the daemon reads a path the vocabulary does not stage: %v", err)
	}
	if err := h.d.install(context.Background(), Staged{Dir: staging}, fresh, "n", &previous{root: t.TempDir()}); err != nil {
		t.Fatalf("install: %v", err)
	}

	// Assert
	if logged(h.log, "warn", opInstall, "a build stamp was not staged") {
		t.Errorf("the daemon installs a stamp the vocabulary does not stage: %v", records(h.log, opInstall))
	}
	err = filepath.WalkDir(staging, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(staging, path)
		if err != nil {
			return err
		}
		if got, err := os.ReadFile(liveOf(rel)); err != nil || string(got) != readFile(t, path) {
			t.Errorf("staged %s was not installed at %s: %q, %v", rel, liveOf(rel), got, err)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk the staging directory: %v", err)
	}
}

func TestTheDeployReadsTheVocabularysOutcomeLine(t *testing.T) {
	// Arrange
	v := readStagedBuild(t)
	b, _, log := newScriptBuilder(t, nil)
	var out strings.Builder
	var want []string
	for _, a := range v.Artifacts {
		out.WriteString(strings.NewReplacer("{name}", a.Name, "{source_tree}", "abc123-dirty", "{outcome}", "built").Replace(v.OutcomeLine) + "\n")
		want = append(want, a.Name+" abc123-dirty built")
	}

	// Act
	b.logOutcomes("a step", out.String())

	// Assert
	var got []string
	for _, r := range log.Records() {
		got = append(got, r.Context["target"].(string)+" "+r.Context["source_tree"].(string)+" "+r.Context["outcome"].(string))
	}
	if !slices.Equal(got, want) {
		t.Fatalf("outcomes read = %v, want %v", got, want)
	}
}

func TestTheDeployRunsTheVocabularysWifiHelperBuild(t *testing.T) {
	// Arrange
	v := readStagedBuild(t)
	b, _, _ := newScriptBuilder(t, nil)
	b.WifiInstalled = "/home/zettel-home/ZettelWifi.app"
	values := strings.NewReplacer("{out}", Staged{Dir: "/staging/1"}.WifiApp(), "{installed}", b.WifiInstalled)
	want := []string{"bash"}
	for i, word := range strings.Fields(v.WifiHelperCommand) {
		if i == 0 {
			word = filepath.Join(b.ModuleRoot, word)
		}
		want = append(want, values.Replace(word))
	}

	// Act
	steps := buildSteps(t, b, "/staging/1")

	// Assert
	i := slices.IndexFunc(steps, func(s buildStep) bool { return s.name == "wifi" })
	if i < 0 {
		t.Fatalf("the deploy builds no Wi-Fi helper: %v", steps)
	}
	if got := steps[i].argv; !slices.Equal(got, want) {
		t.Fatalf("the deploy builds the Wi-Fi helper with %q; %s states %q", got, stagedBuildFile, want)
	}
}

func TestTheDeployReadsTheVocabularysWifiHelperSourceHash(t *testing.T) {
	// Arrange
	v := readStagedBuild(t)
	app := t.TempDir()
	writeFile(t, filepath.Join(app, v.WifiHelperSourceHash), "abc123\n")

	// Act
	got, err := wifiSourceHash(app)

	// Assert
	if err != nil || got != "abc123" {
		t.Fatalf("wifiSourceHash = %q, %v; want the hash %s says the helper's build writes at %q", got, err, stagedBuildFile, v.WifiHelperSourceHash)
	}
}

// everPromised is every fact src/proto/vocab/staged-build.json has ever stated
// that a serving daemon has compiled in. A LINE IS ONLY EVER ADDED HERE.
//
// IN A DEPLOY THE OLDER DAEMON RUNS THE NEWER SCRIPT, so a fact dropped from
// the script fails the very deploy that lands the drop (2026-11-26, the
// launcher's staged name). No test can read what the serving daemon was built
// from: that is history, and a test runs no git. So this second copy is the
// record of it: dropping or changing a fact takes an edit here too, against
// the rule above, where the vocabulary alone would let one edit do it.
var everPromised = []string{
	"target shim stages agent-shim/claude/shim/dist/main.js as shim, stamped agent-shim/claude/shim/dist/.*",
	"target webapp stages webapp/dist as webapp, stamped webapp/dist/.*",
	"target daemon stages daemon/bin/zettel as daemon, stamped daemon/bin/.*",
	"target store stages cache-bin/shim-store as shim-store, stamped cache-bin/.shim-store.*",
	"target sidecar stages cache-bin/shim-claude-sidecar as shim-claude-sidecar, stamped cache-bin/.shim-claude-sidecar.*",
	"target learn stages cache-bin/learn as learn, stamped cache-bin/.learn.*",
	"target tests stages cache-bin/zettel-tests as zettel-tests, stamped cache-bin/.zettel-tests.*",
	"target persistent-wifi stages cache-bin/zettel-wifi as zettel-wifi, stamped cache-bin/.zettel-wifi.*",
	"target watcher stages cache-bin/zettel-watcher as zettel-watcher, stamped cache-bin/.zettel-watcher.*",
	"target login stages cache-bin/zettel-login as zettel-login, stamped cache-bin/.zettel-login.*",
	"target chessboard stages cache-bin/zettel-chessboard as zettel-chessboard, stamped cache-bin/.zettel-chessboard.*",
	"target news-digest stages cache-bin/zettel-newsdigest as zettel-newsdigest, stamped cache-bin/.zettel-newsdigest.*",
	"target resources stages cache-bin/zettel-resources as zettel-resources, stamped cache-bin/.zettel-resources.*",
	"target lock stages cache-bin/shim-lock as shim-lock, stamped cache-bin/.shim-lock.*",
	"target vendor-holder stages cache-bin/vendor-holder as vendor-holder, stamped cache-bin/.vendor-holder.*",
	"target sockethold stages cache-bin/sockethold as sockethold, stamped cache-bin/.sockethold.*",
	"target launcher stages cache-bin/Zettel.app as launcher, stamped cache-bin/.Zettel.app.*",
	"target proto stages nothing",
	"stamp built-sha",
	"stamp source-tree",
	"outcome line [build-frontend] outcome target={name} source_tree={source_tree} outcome={outcome}",
	`webapp entry src="/assets/index-{hash}.js"`,
	"launcher executable Contents/MacOS/Zettel",
	"wifi helper command wifi-helper/build.sh {out} --reuse {installed}",
	"wifi helper command src/services/wifi/helper/build.sh {out} --reuse {installed}",
	"wifi helper source hash Contents/Resources/source-sha256",
}

// promises are the vocabulary's facts, as everPromised records them.
func (v stagedBuild) promises() []string {
	var out []string
	for _, a := range v.Artifacts {
		out = append(out, "target "+a.Target+" stages "+a.Path+" as "+a.Name+", stamped "+a.Stamp+"*")
	}
	for _, target := range v.Unstaged {
		out = append(out, "target "+target+" stages nothing")
	}
	for _, kind := range v.StampKinds {
		out = append(out, "stamp "+kind)
	}
	for _, command := range v.WifiHelperRetired {
		out = append(out, "wifi helper command "+command)
	}
	return append(out, "outcome line "+v.OutcomeLine, "webapp entry "+v.WebappEntry, "launcher executable "+v.LauncherExecutable,
		"wifi helper command "+v.WifiHelperCommand, "wifi helper source hash "+v.WifiHelperSourceHash)
}

func TestTheStagedBuildOnlyGrows(t *testing.T) {
	// Arrange
	v := readStagedBuild(t)

	// Act
	promises := v.promises()

	// Assert
	for _, fact := range everPromised {
		if !slices.Contains(promises, fact) {
			t.Errorf("%s no longer states %q: a serving daemon still reads it from the script this change deploys; put it back, and mark a target the daemon stops asking for \"retired\"", stagedBuildFile, fact)
		}
	}
	for _, fact := range promises {
		if !slices.Contains(everPromised, fact) {
			t.Errorf("%s states %q, which everPromised does not record: add it there", stagedBuildFile, fact)
		}
	}
}
