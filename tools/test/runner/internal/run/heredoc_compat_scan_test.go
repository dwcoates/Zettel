package run

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"zettel/testrun/internal/testdir"
)

// Bash 5.1 and later write a short here-document or here-string into a pipe
// before its reader starts, and that write never returns when macOS hands out a
// smaller pipe than the text (2026-12-24: a harness stood 25 minutes writing a
// fixed stub). BASH_COMPAT=50 puts every one of them in a regular file, so a
// production script that holds one sets it. Test scripts are not scanned: the
// test runner sets it for every unit.
var (
	feedsFromHere = regexp.MustCompile(`<<<|(^|[^<0-9])<<-?[ \t]*["'\\]?[A-Za-z_]`)
	setsCompat    = regexp.MustCompile(`(?m)^BASH_COMPAT=50$`)
)

// hereDocumentGlobs are the production scripts outside the hooks, the landing
// script and the shell libraries.
var hereDocumentGlobs = []string{
	"bin/*.sh",
	"bin/zettel*",
	"tools/diagnose/zettel_workspace*",
	"tools/*/*.sh",
	"tools/*/*/*.sh",
	"skills/*/*.sh",
	".claude/skills/*/*.sh",
}

// notScanned names what the globs match that this scan does not hold to the
// setting.
func notScanned(name string) bool {
	switch name {
	case "land-direct.sh", "byte-compile.sh", "test-run.sh":
		return true
	}
	return strings.HasPrefix(name, "test-") || strings.HasPrefix(name, "lib-")
}

func TestEveryProductionScriptFeedingFromAHereDocumentUsesRegularFiles(t *testing.T) {
	// Arrange
	repo := testdir.RepoRoot(t)
	var scripts []string
	for _, glob := range hereDocumentGlobs {
		matches, err := filepath.Glob(filepath.Join(repo, glob))
		if err != nil {
			t.Fatal(err)
		}
		if len(matches) == 0 {
			t.Fatalf("%s matches nothing: the layout this test assumes moved", glob)
		}
		scripts = append(scripts, matches...)
	}

	// Act
	var unguarded []string
	for _, path := range scripts {
		if notScanned(filepath.Base(path)) {
			continue
		}
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if setsCompat.Match(body) {
			continue
		}
		for _, line := range strings.Split(string(body), "\n") {
			if !strings.HasPrefix(strings.TrimSpace(line), "#") && feedsFromHere.MatchString(line) {
				rel, _ := filepath.Rel(repo, path)
				unguarded = append(unguarded, rel+": "+strings.TrimSpace(line))
				break
			}
		}
	}

	// Assert
	if len(unguarded) > 0 {
		t.Fatalf("a here-document or here-string can block bash for ever; set BASH_COMPAT=50 near the script's top:\n%s", strings.Join(unguarded, "\n"))
	}
}

func TestTheHereDocumentPatternMatchesHereDocumentsAndHereStringsOnly(t *testing.T) {
	tests := []struct {
		line  string
		match bool
	}{
		{`cat <<'EOF'`, true},
		{`cat <<EOF`, true},
		{`cat <<-EOF`, true},
		{`cat >"$f" << "STUB"`, true},
		{`read -r a <<<"$b"`, true},
		{`x=$((1 << 4))`, false},
		{`x=$((1<<shift))`, false},
		{`done < <(printf '%s\n' "$x")`, false},
	}
	for _, tt := range tests {
		t.Run(tt.line, func(t *testing.T) {
			// Act / Assert
			if got := feedsFromHere.MatchString(tt.line); got != tt.match {
				t.Fatalf("match = %v, want %v", got, tt.match)
			}
		})
	}
}
