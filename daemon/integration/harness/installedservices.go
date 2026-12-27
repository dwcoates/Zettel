package harness

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"zettel/daemon/internal/deploy"
	"zettel/logging/zettelhome"
)

// installedServices is where a daemon whose HOME is a directory of its test's
// finds its installed services.
type installedServices struct {
	// bin holds the services' binaries.
	bin string
	// manager names each label's definition.
	manager interface{ Definition(label string) string }
}

// installedServicesOf are those of a daemon with home directory HOME on GOOS,
// whose definitions stand in LAUNCHAGENTS on macOS and in UNITS on Linux
// (ZETTEL_LAUNCH_AGENTS_DIR, ZETTEL_SYSTEMD_USER_DIR). The environment is not
// read: a ZETTEL_HOME a test binary was handed is never the test's to write.
func installedServicesOf(t testing.TB, goos, home, launchAgents, units string) installedServices {
	t.Helper()
	zettel, err := zettelhome.From(func(string) string { return "" }, goos, home)
	if err != nil {
		t.Fatalf("harness: resolve the home a test daemon's services are installed in: %v", err)
	}
	if goos == "linux" {
		return installedServices{bin: zettel.Bin(), manager: &deploy.SystemdUser{UnitDir: units}}
	}
	return installedServices{bin: zettel.Bin(), manager: &deploy.Launchctl{PlistDir: launchAgents}}
}

// installServices makes HOME the home of a machine whose install is done:
// every standalone service's binary stands where the service manager runs it
// from, the build SOURCES stages for it, and its definition stands too, empty
// as the stand-in for tools/install/requirements.sh writes one
// (NewFakeRequirementsScript).
//
// A HOME WITH NOTHING INSTALLED COST EVERY BOOT A SCRIPT PER SERVICE. A boot
// builds and installs a service whose binary is missing, so each test daemon
// ran eight shell scripts, and the shells they start, that a user's daemon
// runs once in the life of a machine (2026-12-24).
//
// A REAL BINARY IS NAMED BY A SYMBOLIC LINK, never a hard one: a hard link
// moves the shared file's change time, and every process started from it then
// hashes it again (buildreport.HashFileCached).
func installServices(t testing.TB, home, launchAgents, units string, sources DeploySources) {
	t.Helper()
	installed := installedServicesOf(t, runtime.GOOS, home, launchAgents, units)
	if err := os.MkdirAll(installed.bin, 0o755); err != nil {
		t.Fatalf("harness: mkdir %s: %v", installed.bin, err)
	}
	binaries := sources.binaries()
	for _, s := range deploy.Standalones {
		at := filepath.Join(installed.bin, s.Service)
		if binary := binaries[s.Service]; binary == "" {
			writeFile(t, at, fakeServiceBinary(s.Service))
		} else if err := os.Symlink(binary, at); err != nil {
			t.Fatalf("harness: install the %s service: %v", s.Service, err)
		}
		writeFile(t, installed.manager.Definition(s.Label), "")
	}
}
