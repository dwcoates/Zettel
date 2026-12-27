package prompts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const movedBrief = "<!-- used by: a test; placeholders: none -->\nhello\n"

// checkoutAt lays a checkout whose layout names corpus as its prompts, with
// one brief there.
func checkoutAt(t *testing.T, root, corpus, body string) {
	t.Helper()
	for file, content := range map[string]string{
		filepath.Join(root, ".zettel", "layout.json"):  `{"sources": {"prompts": "` + corpus + `"}, "artifacts": {}}`,
		filepath.Join(root, corpus, "greeting"+Suffix): body,
	} {
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestACheckoutsCorpusFollowsTheLayoutAtEachUse(t *testing.T) {
	// Arrange
	root := t.TempDir()
	checkoutAt(t, root, "prompts", movedBrief)
	splice := InCheckout(root).Splicer()
	if got, err := splice("greeting", nil); err != nil || got != "hello" {
		t.Fatalf("before the move: %q, %v", got, err)
	}

	// Act
	checkoutAt(t, root, "src/briefs", strings.Replace(movedBrief, "hello", "moved", 1))
	got, err := splice("greeting", nil)

	// Assert
	if err != nil || got != "moved" {
		t.Fatalf("after the move: %q, %v; want the brief at the new location", got, err)
	}
}

func TestACorpusWithNoLayoutIsRefused(t *testing.T) {
	root := t.TempDir()
	if _, err := InCheckout(root).Load("greeting"); err == nil || !strings.Contains(err.Error(), "layout.json") {
		t.Fatalf("Load = %v; want a refusal naming the layout file", err)
	}
	if _, err := InCheckout(root).Splicer()("greeting", nil); err == nil {
		t.Fatal("the splicer must refuse too")
	}
}

func TestAFixedCorpusIsTheDirectoryNamed(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "greeting"+Suffix), []byte(movedBrief), 0o644); err != nil {
		t.Fatal(err)
	}
	brief, err := Fixed(dir).Load("greeting")
	if err != nil || brief.Body != "hello" {
		t.Fatalf("Load = %q, %v", brief.Body, err)
	}
}
