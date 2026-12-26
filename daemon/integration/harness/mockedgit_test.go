package harness

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"zettel/testrun/roster"

	// The probe TestTheTestLinksReachTheirSeams builds is made of these, so
	// they are inputs of this package's run.
	_ "zettel/daemon/internal/ghclient"
	_ "zettel/daemon/internal/gnsclient"
)

func TestMockedGitLinkNamesTheGitclientSeam(t *testing.T) {
	// Act.
	got := MockedGitLink("/tmp/x/git")

	// Assert.
	if got != "-X zettel/daemon/internal/gitclient.gitBinary=/tmp/x/git" {
		t.Fatalf("MockedGitLink = %q", got)
	}
}

// TestTheTestLinksReachTheirSeams builds a daemon-module program with the
// daemon's test links and reads each seam back, so a renamed or moved variable
// fails here rather than leaving test daemons on the host's git, gh or gns: -X on a variable that
// does not exist is silently ignored by the linker.
func TestTheTestLinksReachTheirSeams(t *testing.T) {
	// Arrange: a throwaway main package inside the daemon module that prints
	// each seam through its package's own accessor. IT EXISTS ONLY IN
	// THE BUILD'S OVERLAY: a directory written into the module tree is walked
	// by every source-scanning test running beside this one, which then failed
	// on it vanishing (TestTurnCloseIsNamedOnlyByItsString, 2026-10-14).
	module, err := moduleRoot()
	if err != nil {
		t.Fatalf("module root: %v", err)
	}
	scratch := t.TempDir()
	src := `package main

import (
	"fmt"

	"zettel/daemon/internal/ghclient"
	"zettel/daemon/internal/gitclient"
	"zettel/daemon/internal/gnsclient"
)

func main() { fmt.Println(gitclient.Binary(), ghclient.Binary(), gnsclient.Binary()) }
`
	mainGo := filepath.Join(scratch, "main.go")
	if err := os.WriteFile(mainGo, []byte(src), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	overlay, err := json.Marshal(map[string]map[string]string{"Replace": {filepath.Join(module, "seamprobe", "main.go"): mainGo}})
	if err != nil {
		t.Fatalf("encode the overlay: %v", err)
	}
	overlayFile := filepath.Join(scratch, "overlay.json")
	if err := os.WriteFile(overlayFile, overlay, 0o644); err != nil {
		t.Fatalf("write the overlay: %v", err)
	}
	bin := filepath.Join(scratch, "probe")

	// Act.
	build := exec.Command("go", "build", "-buildvcs=false", "-overlay="+overlayFile, "-ldflags="+strings.Join(daemonLinks("/mocked/git"), " "), "-o", bin, "./seamprobe")
	build.Dir = module
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	out, err := exec.Command(bin).Output()

	// Assert.
	const want = "/mocked/git /dev/null/no-github-in-tests /dev/null/no-slack-in-tests"
	if err != nil || strings.TrimSpace(string(out)) != want {
		t.Fatalf("the linked seams read %q (%v), want %q", out, err, want)
	}
}

// TestARunLinksEachProgramAsThisHarnessDoes pins the links a test run builds
// each program with (roster.Programs) to the ones this harness gives its own
// build, so neither kind of run reaches a host's git, gh or gns.
func TestARunLinksEachProgramAsThisHarnessDoes(t *testing.T) {
	git := filepath.Join("/programs", "git")
	tests := []struct {
		program string
		want    []string
	}{
		{"zettel", daemonLinks(git)},
		{"zettel-resources", resourcesLinks(git)},
		{"zettel-watcher", watcherLinks()},
	}
	for _, tt := range tests {
		t.Run(tt.program, func(t *testing.T) {
			// Arrange
			program, ok := roster.LookupProgram(tt.program)
			if !ok {
				t.Fatalf("the roster holds no program %s", tt.program)
			}

			// Act
			var got []string
			for _, link := range program.Links {
				got = append(got, link.Flag("/programs"))
			}

			// Assert
			if !slices.Equal(got, tt.want) {
				t.Fatalf("the run links %q, the harness %q", got, tt.want)
			}
		})
	}
}

// TestTheScriptedGitHubIsOnNoHost pins that a Watcher given no script reaches
// nothing: the name it runs is on no PATH but one the harness wrote it to.
func TestTheScriptedGitHubIsOnNoHost(t *testing.T) {
	// Act
	path, err := exec.LookPath(scriptedGitHubName)

	// Assert
	if !errors.Is(err, exec.ErrNotFound) {
		t.Fatalf("LookPath(%s) = %q, %v; want none found", scriptedGitHubName, path, err)
	}
}

func TestNoGitHubLinkNamesTheLeafsBinaryAndNoFile(t *testing.T) {
	// Act
	got := NoGitHubLink

	// Assert
	if got != "-X zettel/daemon/internal/ghclient.ghBinary=/dev/null/no-github-in-tests" {
		t.Fatalf("NoGitHubLink = %q", got)
	}
	if _, err := os.Stat("/dev/null/no-github-in-tests"); err == nil {
		t.Fatal("the unreachable gh path exists")
	}
}

func TestNoSlackLinkNamesTheLeafsBinaryAndNoFile(t *testing.T) {
	// Act
	got := NoSlackLink

	// Assert
	if got != "-X zettel/daemon/internal/gnsclient.gnsBinary=/dev/null/no-slack-in-tests" {
		t.Fatalf("NoSlackLink = %q", got)
	}
	if _, err := os.Stat("/dev/null/no-slack-in-tests"); err == nil {
		t.Fatal("the unreachable gns path exists")
	}
}
