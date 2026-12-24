package daemonrules

import (
	"bytes"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"zettel/daemon/reposcans/internal/repofiles"

	"zettel/daemon/reposcans/internal/sourcescan"
)

// integrationDir is the package these rules hold, under the daemon module's root.
const integrationDir = "integration"

func TestEveryStrayCheckGoesThroughRequireNoStrays(t *testing.T) {
	sourcescan.InPackage(t, integrationDir)
	// Arrange.
	files, err := repofiles.Glob("*_test.go")
	if err != nil {
		t.Fatalf("glob the package's tests: %v", err)
	}
	for _, name := range files {
		// Act.
		raw, err := repofiles.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}

		// Assert: a leak check reads StrayPIDs only through the helper (or to
		// prove, before an act, that there is something to reclaim). The
		// helper's own read is the one line that may.
		for _, line := range strings.Split(string(raw), "\n") {
			if strings.Contains(line, "StrayPIDs(); len(") && !strings.Contains(line, "== 0") && strings.TrimSpace(line) != "if left := d.StrayPIDs(); len(left) > 0 {" {
				t.Fatalf("%s checks for strays by hand (%q); use requireNoStrays", name, strings.TrimSpace(line))
			}
		}
	}
}

// TestNoTestHandRollsTheBootWifiStanding pins that every wait for the settled
// boot standing goes through harness.TopbarBootWifiStanding: a hand-rolled
// predicate drifts (one took the first standing, its lid unheard, and failed
// on the lid's later push, 2026-11-14).
func TestNoTestHandRollsTheBootWifiStanding(t *testing.T) {
	sourcescan.InPackage(t, integrationDir)
	// Arrange: the predicate's body, assembled so this file does not hold it.
	predicate := "GetPersistentWifi()" + ".GetLidOpen() != nil"
	files, err := repofiles.Glob("*_test.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("list the package's test files = %v, %v, want them", files, err)
	}

	for _, file := range files {
		// Act
		src, err := repofiles.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}

		// Assert
		if strings.Contains(string(src), predicate) {
			t.Errorf("%s hand-rolls %q, want harness.TopbarBootWifiStanding", file, predicate)
		}
	}
}

// TestNoIntegrationTestReadsTheDurableQueue holds the merge queue's stored
// order to the wsm package's unit tests: no integration test reads the table.
func TestNoIntegrationTestReadsTheDurableQueue(t *testing.T) {
	sourcescan.InPackage(t, integrationDir)
	// Arrange: the suite's TEST sources, which is where such a read would
	// live (the suite has no production source, so sourcescan.Production,
	// which skips tests, does not apply).
	entries, err := repofiles.ReadDir(".")
	if err != nil {
		t.Fatalf("list the suite's sources: %v", err)
	}
	var files []string
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), "_test.go") {
			files = append(files, entry.Name())
		}
	}

	// Act
	var sites []string
	for _, file := range files {
		code, err := repofiles.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		for range strings.Count(string(code), "FROM merge_queue") {
			sites = append(sites, file)
		}
	}

	// Assert: none; this rule's literal lives in reposcans, outside the files
	// it reads.
	if len(sites) != 0 {
		t.Fatalf("integration tests read the merge_queue table in %v, want none: pin it in internal/wsm", sites)
	}
}

// TestNoRPCAssertionReadsAResponseAfterAFailedCall pins that no failure line
// formats resp.Msg in a branch a failed rpc reaches: such a site panics on the
// very failure it reports. harness.RequireRPCAnswered is the shared step instead.
func TestNoRPCAssertionReadsAResponseAfterAFailedCall(t *testing.T) {
	sourcescan.InPackage(t, integrationDir)
	// Arrange.
	files, err := repofiles.Glob("*_test.go")
	if err != nil {
		t.Fatalf("Glob: %v", err)
	}
	handRolled := regexp.MustCompile(`err != nil \|\| (\w+)\.Msg[^\n]*\{\n\s*t\.(?:Fatalf|Errorf)\([^\n]*`)

	// Act.
	var sites []string
	for _, file := range files {
		body, err := repofiles.ReadFile(file)
		if err != nil {
			t.Fatalf("ReadFile %s: %v", file, err)
		}
		for _, m := range handRolled.FindAllSubmatch(body, -1) {
			failureLine := m[0][bytes.LastIndexByte(m[0], '\n'):]
			if regexp.MustCompile(`\b` + string(m[1]) + `\.Msg\b`).Match(failureLine) {
				sites = append(sites, fmt.Sprintf("%s: %s", file, bytes.TrimSpace(failureLine)))
			}
		}
	}

	// Assert.
	if len(sites) != 0 {
		t.Fatalf("hand-rolled rpc success checks read the response after a failed call: %v; use harness.RequireRPCAnswered or harness.RequireRPCSuccess", sites)
	}
}

// TestEveryScriptedClaudeIsWrittenByOneHelper holds the suites that script
// the vendor to harness.ScriptedClaudeEnv: a hand-written fake claude fails here.
func TestEveryScriptedClaudeIsWrittenByOneHelper(t *testing.T) {
	sourcescan.InPackage(t, integrationDir)
	for _, file := range []string{"news_digest_test.go"} {
		t.Run(file, func(t *testing.T) {
			// Act.
			src, err := repofiles.ReadFile(file)
			if err != nil {
				t.Fatalf("read %s: %v", file, err)
			}

			// Assert.
			if strings.Contains(string(src), `"claude")`) || !strings.Contains(string(src), "harness.ScriptedClaudeEnv(") {
				t.Fatalf("%s writes its fake claude by hand", file)
			}
		})
	}
}

// TestTheFeedReopenLoopHasOneHome pins that "re-open the feed on each row its
// tail delivers until the page matches" is written at most once: a second test
// that writes the loop by hand, rather than share it from support_test.go,
// fails here. No test waits that way now, so none may stand outside it.
func TestTheFeedReopenLoopHasOneHome(t *testing.T) {
	sourcescan.InPackage(t, integrationDir)
	// Arrange.
	entries, err := repofiles.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}

	// Act.
	var sites []string
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		src, err := repofiles.ReadFile(e.Name())
		if err != nil {
			t.Fatal(err)
		}
		// Spelled in two parts so this test's own source is not a site.
		for range strings.Count(string(src), `"a feed change`+` toward `) {
			sites = append(sites, e.Name())
		}
	}

	// Assert.
	if got := strings.Join(sites, ","); got != "" && got != "support_test.go" {
		t.Fatalf("feed re-open loops in %v, want at most one, in support_test.go", sites)
	}
}
