package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"zettel/daemon/internal/daemonaddr"
	"zettel/logging"
)

func TestStartAsRecordedLeavesAStateRootWithNoRecordAsItIs(t *testing.T) {
	// Arrange
	root := filepath.Join(shortRoot(t), "none")

	// Act
	err := startAsRecorded(context.Background(), options{stateDir: root})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("the state root was made: %v", err)
	}
}

func TestStartAsRecordedRecordsWhatBecameOfIt(t *testing.T) {
	own, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	record := fmt.Sprintf(`{"program":%q,"command":["/no/such/daemon"],"looksFresh":["/no/such/check"]}`, own)
	tests := []struct {
		name, record, want string
		held, fails        bool
	}{
		{name: "a record it cannot read", record: "{", want: "daemon.cmd.early_start", fails: true},
		{name: "a daemon that runs", record: record, held: true, want: "a daemon already holds the boot claim"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			root := shortRoot(t)
			if err := os.MkdirAll(filepath.Join(root, "logs"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "daemon-launch.json"), []byte(tc.record), 0o644); err != nil {
				t.Fatal(err)
			}
			if tc.held {
				incumbent, err := daemonaddr.Bind(filepath.Join(root, "daemon.addr"), 0)
				if err != nil {
					t.Fatal(err)
				}
				defer incumbent.Close()
			}

			// Act
			err := startAsRecorded(context.Background(), options{stateDir: root})

			// Assert
			if (err != nil) != tc.fails {
				t.Fatalf("startAsRecorded = %v, want a failure: %v", err, tc.fails)
			}
			path := filepath.Join(root, "logs", "daemon.run.log")
			if tc.fails {
				path = logging.WarningsPath(path)
			}
			log, readErr := os.ReadFile(path)
			if readErr != nil || !strings.Contains(string(log), tc.want) {
				t.Fatalf("%s (%v) = %s, want a %s record", path, readErr, log, tc.want)
			}
		})
	}
}
