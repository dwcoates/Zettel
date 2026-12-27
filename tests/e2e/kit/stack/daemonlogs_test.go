package stack

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestConclusionBudgetRecords(t *testing.T) {
	cases := []struct {
		name    string
		message string
		want    int
	}{
		{name: "a teardown that ended its tails", message: "the session's watches were concluded", want: 0},
		{name: "a teardown that waited out a budget", message: "the WatchAgent tail on a-1 " + conclusionBudgetSpent, want: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			dir := t.TempDir()
			record := fmt.Sprintf(`{"timestamp":"2026-10-13T00:00:00Z","runtime":"shim","level":"error","operation":"shim.engine.session","message":%q}`+"\n", tc.message)
			if err := os.WriteFile(filepath.Join(dir, "shim.log"), []byte(record), 0o600); err != nil {
				t.Fatal(err)
			}

			// Act
			found := ConclusionBudgetRecords(t, dir)

			// Assert
			if len(found) != tc.want {
				t.Fatalf("found %v, want %d record(s)", found, tc.want)
			}
		})
	}
}
