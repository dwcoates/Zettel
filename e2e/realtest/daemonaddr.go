package realtest

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// THE DAEMON IS THE ONE ITS ADDRESS FILE NAMES.
//
// A process-name search for `zettel` matches every auxiliary service and every
// `zettel` command running, so the daemon's pid is read from the address file
// it publishes: the address on the first line and `pid=N` on the second.

// daemonPID answers the pid the daemon advertises under stateDir, and false
// when there is no address file. A file naming no pid is an error: a realtest
// cannot check a daemon it cannot name.
func daemonPID(stateDir string) (int, bool, error) {
	path := filepath.Join(stateDir, reliedValue("daemon-addr"))
	body, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("read the daemon's address file %s: %w", path, err)
	}
	for _, line := range strings.Split(string(body), "\n") {
		value, ok := strings.CutPrefix(strings.TrimSpace(line), "pid=")
		if !ok {
			continue
		}
		pid, err := strconv.Atoi(value)
		if err != nil || pid <= 0 {
			return 0, false, fmt.Errorf("the daemon's address file %s names %q, which is not a pid", path, value)
		}
		return pid, true, nil
	}
	return 0, false, fmt.Errorf("the daemon's address file %s names no pid", path)
}
