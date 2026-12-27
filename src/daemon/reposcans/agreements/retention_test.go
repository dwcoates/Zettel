package agreements

import (
	"path/filepath"
	"strings"
	"testing"
	"zettel/daemon/reposcans/internal/repofiles"
	"zettel/daemon/reposcans/internal/sourcescan"
)

// TestEveryRestatementOfTheLogRetentionMatchesTheLibrary pins the three days
// every log is kept (zettel/logging DefaultRetention) to the two places that
// cannot import it: the log reader is one standalone file built without the
// module, and Emacs is another language. A change to one must change all three.
func TestEveryRestatementOfTheLogRetentionMatchesTheLibrary(t *testing.T) {
	cases := []struct {
		file string
		want string
	}{
		{file: "src/logging/go/retention.go", want: "const DefaultRetention = 72 * time.Hour"},
		{file: "tools/diagnose/logs-reader.go", want: "const sinkRetention = 72 * time.Hour"},
		{file: "src/emacs/lisp/core.el", want: "(defcustom zettel-workspace-log-retention-seconds (* 3 86400)"},
	}
	root := sourcescan.RepoRoot(t)
	for _, tc := range cases {
		t.Run(tc.file, func(t *testing.T) {
			// Arrange.
			source, err := repofiles.ReadFile(filepath.Join(root, tc.file))
			if err != nil {
				t.Fatalf("read %s: %v", tc.file, err)
			}

			// Act / Assert.
			if !strings.Contains(string(source), tc.want) {
				t.Fatalf("%s no longer states the three-day log retention as %q; update every restatement together", tc.file, tc.want)
			}
		})
	}
}

// TestEveryRestatementOfTheStorageSweepWindowsMatchesThePackage pins the
// storage sweep's windows (src/services/resources/internal/storagesweep) to the prose that
// restates them: the resources service's AGENTS.md, the runtime skill and the
// PruneStorage contract's comments. A change to a window must change them all.
func TestEveryRestatementOfTheStorageSweepWindowsMatchesThePackage(t *testing.T) {
	cases := []struct {
		name string
		file string
		want string
	}{
		{name: "the landed window", file: "src/services/resources/internal/storagesweep/sweep.go", want: "DefaultLandedAfter = 3 * 24 * time.Hour"},
		{name: "the closed window", file: "src/services/resources/internal/storagesweep/sweep.go", want: "DefaultClosedAfter = 5 * 24 * time.Hour"},
		{name: "the aged window", file: "src/services/resources/internal/storagesweep/sweep.go", want: "DefaultAgedAfter = 5 * 24 * time.Hour"},
		{name: "the logs window", file: "src/services/resources/internal/storagesweep/sweep.go", want: "DefaultLogsAfter = 5 * 24 * time.Hour"},
		{name: "AGENTS.md, the landed window", file: "src/services/resources/AGENTS.md", want: "the whole directory, 3\n  days after the close (`landed`)"},
		{name: "AGENTS.md, the closed window", file: "src/services/resources/AGENTS.md", want: "only `backups/`, 5 days after the close"},
		{name: "AGENTS.md, the aged window", file: "src/services/resources/AGENTS.md", want: "own modification time is over 5 days old is deleted (`aged`)"},
		{name: "AGENTS.md, the logs window", file: "src/services/resources/AGENTS.md", want: "is over 5 days old loses every\ndaemon-written log file"},
		{name: "the runtime skill, the closed window", file: "skills/zettel-runtime/SKILL.md", want: "the transcript backups of workspaces closed over five days"},
		{name: "the runtime skill, the aged window", file: "skills/zettel-runtime/SKILL.md", want: "profiling sessions and test-reuse records over five days old"},
		{name: "the runtime skill, the logs window", file: "skills/zettel-runtime/SKILL.md", want: "daemon-written logs of closed workspaces nobody touched for five days"},
		{name: "the build cache window", file: "src/services/resources/internal/storagesweep/buildcache.go", want: "const BuildCacheBusinessDays = 2"},
		{name: "the build cache cadence", file: "src/services/resources/internal/storagesweep/buildcache.go", want: "const DefaultBuildCacheEvery = time.Hour"},
		{name: "AGENTS.md, the build cache window", file: "src/services/resources/AGENTS.md", want: "whose modification time is over 2 business days\nold is deleted"},
		{name: "AGENTS.md, the build cache cadence", file: "src/services/resources/AGENTS.md", want: "trimmed alone as it grows, and\nat least every `1h`"},
		{name: "the build cache check cadence", file: "src/services/resources/internal/storagesweep/growth.go", want: "const DefaultBuildCacheCheckEvery = time.Minute"},
		{name: "the build cache's least room", file: "src/services/resources/internal/storagesweep/growth.go", want: "const minBuildCacheRoom int64 = 4 << 30"},
		{name: "the build cache bound", file: "src/services/resources/internal/storagesweep/buildcache.go", want: "const DefaultGoBuildCacheBound int64 = 64 << 30"},
		{name: "the build cache target", file: "src/services/resources/internal/storagesweep/buildcache.go", want: "const DefaultGoBuildCacheTarget int64 = 56 << 30"},
		{name: "AGENTS.md, the build cache check cadence", file: "src/services/resources/AGENTS.md", want: "every minute (`DefaultBuildCacheCheckEvery`)"},
		{name: "AGENTS.md, the build cache's least room", file: "src/services/resources/AGENTS.md", want: "at least 4 GiB"},
		{name: "AGENTS.md, the build cache bound and target", file: "src/services/resources/AGENTS.md", want: "past 64\nGiB, down to 56 GiB"},
		{name: "the runtime skill, the build cache window", file: "skills/zettel-runtime/SKILL.md", want: "build cache's entries nothing used for two business days"},
		{name: "the runtime skill, the build cache cadence", file: "skills/zettel-runtime/SKILL.md", want: "also trims alone as the cache grows, and at least every hour"},
		{name: "the runtime skill, the build cache bound and target", file: "skills/zettel-runtime/SKILL.md", want: "back to 56 GiB\n  once it is past 64 GiB"},
		{name: "the contract, the build cache window", file: "src/proto/src/zettel/v1/endpoint_prune_storage.proto", want: "nothing used for two\n  // business days"},
		{name: "the contract, the build cache cadence", file: "src/proto/src/zettel/v1/endpoint_prune_storage.proto", want: "trims the build cache alone as that cache grows,\n// at least once an hour"},
		{name: "the contract, the landed window", file: "src/proto/src/zettel/v1/endpoint_prune_storage.proto", want: "more than three days ago: the whole directory"},
		{name: "the contract, the closed window", file: "src/proto/src/zettel/v1/endpoint_prune_storage.proto", want: "every workspace closed more than five\n  // days ago"},
		{name: "the contract, the aged window", file: "src/proto/src/zettel/v1/endpoint_prune_storage.proto", want: "A cache directory's entry older than five days."},
		{name: "the contract, the logs window", file: "src/proto/src/zettel/v1/endpoint_prune_storage.proto", want: "of a workspace nobody touched for five days"},
	}
	root := sourcescan.RepoRoot(t)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			source, err := repofiles.ReadFile(filepath.Join(root, tc.file))
			if err != nil {
				t.Fatalf("read %s: %v", tc.file, err)
			}

			// Act / Assert.
			if !strings.Contains(string(source), tc.want) {
				t.Fatalf("%s no longer states the storage sweep's window as %q; update every restatement together", tc.file, tc.want)
			}
		})
	}
}

// TestEveryRestatementOfTheClosedWorkspaceExpiryMatchesTheReaper pins the
// three days a closed workspace's worktree may go untouched
// (src/services/resources/internal/worktreereap) to the prose that restates it.
func TestEveryRestatementOfTheClosedWorkspaceExpiryMatchesTheReaper(t *testing.T) {
	cases := []struct {
		name string
		file string
		want string
	}{
		{name: "the window", file: "src/services/resources/internal/worktreereap/reaper.go", want: "DefaultClosedExpireAfter = 3 * 24 * time.Hour"},
		{name: "AGENTS.md", file: "src/services/resources/AGENTS.md", want: "`ZETTEL_WORKTREE_REAP_CLOSED_EXPIRE` (default 3 days"},
		{name: "the runtime skill", file: "skills/zettel-runtime/SKILL.md", want: "the worktree of every closed workspace nobody\n  touched for three days"},
		{name: "the contract", file: "src/proto/src/zettel/v1/endpoint_reap_worktrees.proto", want: "closed and nobody has touched it for three days"},
	}
	root := sourcescan.RepoRoot(t)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			source, err := repofiles.ReadFile(filepath.Join(root, tc.file))
			if err != nil {
				t.Fatalf("read %s: %v", tc.file, err)
			}

			// Act / Assert.
			if !strings.Contains(string(source), tc.want) {
				t.Fatalf("%s no longer states the closed-workspace expiry as %q; update every restatement together", tc.file, tc.want)
			}
		})
	}
}
