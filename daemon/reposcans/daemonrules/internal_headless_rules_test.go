package daemonrules

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"zettel/daemon/reposcans/internal/repofiles"

	"zettel/daemon/reposcans/internal/sourcescan"
)

// internalHeadlessDir is the package these rules hold, under the daemon module's root.
const internalHeadlessDir = "../src/shared/headless"

// TestNoHandRolledValidatedAskLoop fails on a daemon file that loops over
// Headless.Run attempts itself instead of calling AskValidated. The workspace
// naming call is the one exception: it rewrites its question between
// attempts (the shorten brief), which AskValidated's one Request cannot.
func TestNoHandRolledValidatedAskLoop(t *testing.T) {
	sourcescan.InPackage(t, internalHeadlessDir)
	root := sourcescan.DaemonRoot(t)
	loop := regexp.MustCompile(`for attempt := 1; attempt <=`)
	allowed := map[string]bool{filepath.Join("internal", "workspace", "namecall.go"): true, filepath.Join("..", "src", "shared", "headless", "ask.go"): true}
	err := sourcescan.WalkTrees(root, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		body, err := repofiles.ReadFile(path)
		if err != nil {
			return err
		}
		if loop.Match(body) && strings.Contains(string(body), ".Run(ctx, headless.Request") && !allowed[rel] {
			t.Errorf("%s loops over headless attempts by hand; call headless.AskValidated", rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestShortAnswersValidateThroughWords fails on a short-answer validator that
// trims and counts words by hand instead of through Words.
func TestShortAnswersValidateThroughWords(t *testing.T) {
	sourcescan.InPackage(t, internalHeadlessDir)
	for _, file := range []string{filepath.Join(sourcescan.DaemonRoot(t), "internal", "chat", "abbreviate.go")} {
		t.Run(file, func(t *testing.T) {
			body, err := repofiles.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(body), "headless.Words{") || strings.Contains(string(body), "strings.Fields(a)") {
				t.Fatalf("%s validates its short answer by hand; use headless.Words", file)
			}
		})
	}
}
