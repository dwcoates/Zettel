package realtest

import (
	"slices"
	"strings"
	"testing"
)

func TestUnguardedProcessesNamesEveryProcessThatCouldCallTheVendor(t *testing.T) {
	const state, bin = "/h/state", "/h/bin"
	guard := " " + vendorGuardEnv + "=1"
	daemon := " 10 " + bin + "/zettel-daemon HOME=/h"
	shim := " 20 node shim.js --listen " + state + "/sock/a.sock HOME=/h"
	lock := " 30 " + bin + "/shim-lock --x HOME=/h"
	holder := " 40 " + bin + "/vendor-holder --x HOME=/h"
	other := " 50 node shim.js --listen /elsewhere/sock/a.sock HOME=/h"

	tests := []struct {
		name  string
		lines []string
		pid   int
		want  []string
	}{
		{
			name:  "every process guarded",
			lines: []string{daemon + guard, shim + guard, lock + guard, holder + guard},
			pid:   10,
		},
		{
			name:  "every process unguarded",
			lines: []string{daemon, shim, lock, holder},
			pid:   10,
			want:  []string{"daemon pid 10", "shim pid 20", "shim-lock pid 30", "vendor-holder pid 40"},
		},
		{
			name:  "another stack's shim and unrelated lines",
			lines: []string{other, "", "not-a-pid command", " 60 sh -c true"},
		},
		{
			name:  "a daemon the listing does not hold",
			lines: []string{shim + guard},
			pid:   10,
			want:  []string{"daemon pid 10 is not in the process listing, so its environment is unread"},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := unguardedProcesses(strings.Join(test.lines, "\n"), test.pid, state, bin)

			if !slices.Equal(got, test.want) {
				t.Errorf("unguardedProcesses() = %q, want %q", got, test.want)
			}
		})
	}
}
