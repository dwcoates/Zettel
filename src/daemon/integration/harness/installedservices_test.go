package harness

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"zettel/daemon/internal/deploy"
	"zettel/logging/buildreport"
)

// TestInstallServicesLeavesNothingForABootToInstall pins the two things a boot
// looks for before it runs a service's install script: its binary, and its
// definition under the label the service manager holds it by.
func TestInstallServicesLeavesNothingForABootToInstall(t *testing.T) {
	// Arrange
	home := t.TempDir()
	launchAgents, units := filepath.Join(home, "LaunchAgents"), filepath.Join(home, "units")

	// Act
	installServices(t, home, launchAgents, units, DeploySources{})

	// Assert
	installed := installedServicesOf(t, runtime.GOOS, home, launchAgents, units)
	for _, s := range deploy.Standalones {
		if info, err := os.Stat(filepath.Join(installed.bin, s.Service)); err != nil || info.Size() == 0 {
			t.Errorf("the installed %s = %v, %v, want a file with bytes in it", s.Service, info, err)
		}
		if _, err := os.Stat(installed.manager.Definition(s.Label)); err != nil {
			t.Errorf("the definition of %s: %v", s.Label, err)
		}
	}
}

// TestInstallServicesNamesARealBinaryByASymbolicLink pins the link's kind: a
// hard link moves the shared binary's change time, so every process started
// from it would hash it again.
func TestInstallServicesNamesARealBinaryByASymbolicLink(t *testing.T) {
	// Arrange
	home := t.TempDir()
	real := writeStandIn(t, home, "real-tests", "the real test service\n")

	// Act
	installServices(t, home, filepath.Join(home, "agents"), filepath.Join(home, "units"), DeploySources{Tests: real})

	// Assert
	at := filepath.Join(installedServicesOf(t, runtime.GOOS, home, "", "").bin, buildreport.ServiceTests)
	if got, err := os.Readlink(at); err != nil || got != real {
		t.Fatalf("Readlink(%s) = %q, %v, want %q", at, got, err, real)
	}
}

func TestInstalledServicesOfNamesEachPlatformsDefinition(t *testing.T) {
	const label = "com.example.svc"
	cases := []struct{ goos, want string }{
		{goos: "darwin", want: filepath.Join("/agents", label+".plist")},
		{goos: "linux", want: filepath.Join("/units", label+".service")},
	}
	for _, tc := range cases {
		t.Run(tc.goos, func(t *testing.T) {
			// Act
			got := installedServicesOf(t, tc.goos, "/home", "/agents", "/units").manager.Definition(label)

			// Assert
			if got != tc.want {
				t.Fatalf("Definition(%q) = %q, want %q", label, got, tc.want)
			}
		})
	}
}
