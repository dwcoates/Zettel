package realtest

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDaemonPIDIsReadFromTheAddressFile(t *testing.T) {
	tests := []struct {
		name    string
		body    string
		absent  bool
		pid     int
		serving bool
		fails   bool
	}{
		{name: "a published address", body: "127.0.0.1:4000\npid=4242\n", pid: 4242, serving: true},
		{name: "no address file", absent: true},
		{name: "no pid line", body: "127.0.0.1:4000\n", fails: true},
		{name: "a pid that is not a number", body: "127.0.0.1:4000\npid=many\n", fails: true},
		{name: "a pid that is not positive", body: "127.0.0.1:4000\npid=0\n", fails: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			state := t.TempDir()
			if !test.absent {
				path := filepath.Join(state, reliedValue("daemon-addr"))
				if err := os.WriteFile(path, []byte(test.body), 0o600); err != nil {
					t.Fatalf("write the address file: %v", err)
				}
			}

			pid, serving, err := daemonPID(state)

			if pid != test.pid || serving != test.serving || (err != nil) != test.fails {
				t.Errorf("daemonPID() = %d, %v, %v, want %d, %v, failing: %v",
					pid, serving, err, test.pid, test.serving, test.fails)
			}
		})
	}
}
