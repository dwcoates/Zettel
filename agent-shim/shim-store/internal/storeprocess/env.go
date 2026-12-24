// Package storeprocess is what a test needs to run the store as a process and
// to say why one did not come up: the child's environment, a wait bounded by
// the process's own work, and an account of a stalled start.
package storeprocess

import (
	"os"
	"strings"
)

// Env is the child's environment: the private socket as the documented
// default, the vendor-call guard on, info logging, and a private
// ZETTEL_LOCK_DIR.
//
// THE LOCK DIR IS NOT OPTIONAL. It is also where the boot's build report
// (zettel/logging/buildreport) lands, and a real store spawned without it
// would overwrite the owner's own $ZETTEL_HOME/run/shim-store.build.json.
func Env(socket, lockDir string) []string {
	env := make([]string, 0, len(os.Environ())+4)
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "ZETTEL_LOG_LEVEL=") ||
			strings.HasPrefix(kv, "ZETTEL_LOG_LEVEL_UNTIL=") ||
			strings.HasPrefix(kv, "ZETTEL_STORE_SOCKET=") ||
			strings.HasPrefix(kv, "ZETTEL_FORBID_VENDOR_CALLS=") ||
			strings.HasPrefix(kv, "ZETTEL_TEST_SQLITE_UNSYNCED=") ||
			strings.HasPrefix(kv, "ZETTEL_LOCK_DIR=") {
			continue
		}
		env = append(env, kv)
	}
	return append(env,
		"ZETTEL_STORE_SOCKET="+socket,
		"ZETTEL_FORBID_VENDOR_CALLS=1",
		// The store's database is thrown away with the test: no forced flushes.
		"ZETTEL_TEST_SQLITE_UNSYNCED=1",
		"ZETTEL_LOCK_DIR="+lockDir,
		"ZETTEL_LOG_LEVEL=info",
	)
}
