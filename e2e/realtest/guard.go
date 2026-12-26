package realtest

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// WHETHER A PROMPT COULD REACH THE REAL VENDOR.
//
// The daemon reads the vendor guard from its OWN environment and only then
// starts its shims faked, and a shim already listening is adopted as it is. So
// guarding Emacs guards neither a daemon that was already running nor a shim it
// already holds: each process is asked for itself.

// processListing is `ps -axEww -o pid=,command=`: every process with its
// environment after its command line.
func processListing(ctx context.Context) (string, error) {
	callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(callCtx, "ps", "-axEww", "-o", "pid=,command=").Output()
	if err != nil {
		return "", fmt.Errorf("list the processes and their environments: %w", err)
	}
	return string(out), nil
}

// unguardedProcesses names every process of listing that could call the real
// vendor for this stack and does not carry the guard: the daemon (pid, zero
// for none), every shim listening under stateDir, and the shims' helpers under
// homeBin. An empty answer means none.
func unguardedProcesses(listing string, pid int, stateDir, homeBin string) []string {
	socketFlag := "--listen " + filepath.Join(stateDir, "sock") + "/"
	helpers := []string{filepath.Join(homeBin, "shim-lock"), filepath.Join(homeBin, "vendor-holder")}

	var out []string
	daemonListed := false
	for _, line := range strings.Split(listing, "\n") {
		first, command, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok {
			continue
		}
		linePID, err := strconv.Atoi(first)
		if err != nil {
			continue
		}
		what := ""
		switch {
		case pid != 0 && linePID == pid:
			what, daemonListed = "daemon", true
		case strings.Contains(command, socketFlag):
			what = "shim"
		default:
			for _, helper := range helpers {
				if strings.HasPrefix(command, helper+" ") {
					what = filepath.Base(helper)
				}
			}
		}
		if what == "" || strings.Contains(command, " "+vendorGuardEnv+"=") {
			continue
		}
		out = append(out, fmt.Sprintf("%s pid %d", what, linePID))
	}
	if pid != 0 && !daemonListed {
		out = append(out, fmt.Sprintf("daemon pid %d is not in the process listing, so its environment is unread", pid))
	}
	return out
}
