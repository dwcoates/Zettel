package deploy

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"
	"zettel/shared/layout"
	"zettel/shared/layout/layouttest"

	"zettel/shared/dlog"
)

func TestInstallingAFileReplacesItWithItsStamps(t *testing.T) {
	// Arrange
	staged, live := t.TempDir(), t.TempDir()
	writeFile(t, filepath.Join(staged, "shim-store"), "new")
	writeFile(t, filepath.Join(staged, ".shim-store.built-sha"), "sha-new")
	writeFile(t, filepath.Join(live, "shim-store"), "old")
	in := installer{nonce: "n1", log: dlog.NewTestLogger()}

	// Act
	err := in.file(filepath.Join(staged, "shim-store"), filepath.Join(live, "shim-store"),
		stampsBeside(staged, live, "shim-store."))

	// Assert
	if err != nil {
		t.Fatalf("file: %v", err)
	}
	if got := readFile(t, filepath.Join(live, "shim-store")); got != "new" {
		t.Fatalf("installed = %q, want the staged bytes", got)
	}
	if got := readFile(t, filepath.Join(live, ".shim-store.built-sha")); got != "sha-new" {
		t.Fatalf("stamp = %q, want the staged stamp", got)
	}
	info, err := os.Stat(filepath.Join(live, "shim-store"))
	if err != nil || info.Mode().Perm()&0o100 == 0 {
		t.Fatalf("mode = %v (%v), want the staged binary's executable bit kept", info.Mode(), err)
	}
	leftovers, err := filepath.Glob(filepath.Join(live, ".*.install-*"))
	if err != nil || len(leftovers) != 0 {
		t.Fatalf("temporaries left behind: %v (%v)", leftovers, err)
	}
}

func TestAMissingStampIsWarnedNotFatal(t *testing.T) {
	// Arrange: the build wrote no source-tree stamp.
	staged, live := t.TempDir(), t.TempDir()
	writeFile(t, filepath.Join(staged, "zettel"), "new")
	log := dlog.NewTestLogger()
	in := installer{nonce: "n1", log: log}

	// Act
	err := in.file(filepath.Join(staged, "zettel"), filepath.Join(live, "zettel"), stampsBeside(staged, live, ""))

	// Assert
	if err != nil {
		t.Fatalf("file: %v", err)
	}
	if !loggedTo(log, "warn", "a build stamp was not staged") {
		t.Fatalf("records = %+v, want the missing stamp warned", log.Records())
	}
}

func TestAMissingStagedArtifactFailsTheInstall(t *testing.T) {
	// Arrange
	staged, live := t.TempDir(), t.TempDir()
	writeFile(t, filepath.Join(live, "main.js"), "old")
	in := installer{nonce: "n1", log: dlog.NewTestLogger()}

	// Act
	err := in.file(filepath.Join(staged, "main.js"), filepath.Join(live, "main.js"), nil)

	// Assert
	if err == nil {
		t.Fatalf("an install of nothing succeeded")
	}
	if got := readFile(t, filepath.Join(live, "main.js")); got != "old" {
		t.Fatalf("installed = %q, want the old artifact untouched", got)
	}
}

func TestInstallingATreeSwapsItWhole(t *testing.T) {
	tests := []struct {
		name    string
		hadLive bool
	}{
		{name: "over an installed tree", hadLive: true},
		{name: "where none was installed"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			staged := filepath.Join(t.TempDir(), "dist")
			parent := t.TempDir()
			live := filepath.Join(parent, "dist")
			writeFile(t, filepath.Join(staged, "index.html"), "new-index")
			writeFile(t, filepath.Join(staged, "assets", "index-B.js"), "new-bundle")
			if tc.hadLive {
				writeFile(t, filepath.Join(live, "index.html"), "old-index")
				writeFile(t, filepath.Join(live, "assets", "index-A.js"), "old-bundle")
			}
			in := installer{nonce: "n1", log: dlog.NewTestLogger()}

			// Act
			err := in.dir(staged, live)

			// Assert
			if err != nil {
				t.Fatalf("dir: %v", err)
			}
			if got := readFile(t, filepath.Join(live, "assets", "index-B.js")); got != "new-bundle" {
				t.Fatalf("bundle = %q, want the staged tree", got)
			}
			if _, err := os.Stat(filepath.Join(live, "assets", "index-A.js")); !os.IsNotExist(err) {
				t.Fatalf("the old bundle survived the swap: %v", err)
			}
			entries, err := os.ReadDir(parent)
			if err != nil || len(entries) != 1 {
				t.Fatalf("entries beside the tree = %v (%v), want the retired tree removed", entries, err)
			}
		})
	}
}

func TestLiveNamesWhereTheDaemonRunsFrom(t *testing.T) {
	tests := []struct {
		name       string
		pinned     layout.Places
		wantShim   string
		wantWebapp string
	}{
		{name: "the checkout's own artifacts",
			wantShim: "agent-shim/claude/shim/dist/main.js", wantWebapp: "webapp/dist"},
		{name: "the daemon pointed elsewhere", pinned: layout.Places{Shim: "/s/main.js", Webapp: "/w/dist"},
			wantShim: "/s/main.js", wantWebapp: "/w/dist"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			root := t.TempDir()
			layouttest.Write(t, root)
			live := Live{ModuleRoot: root, Places: openPlaces(t, root, tc.pinned)}
			under := func(path string) string {
				if filepath.IsAbs(path) {
					return path
				}
				return filepath.Join(root, path)
			}

			// Act
			shim, webapp := live.ShimMain(), live.WebappDist()

			// Assert
			if shim != under(tc.wantShim) || webapp != under(tc.wantWebapp) {
				t.Fatalf("(shim, webapp) = (%q, %q), want (%q, %q)", shim, webapp, under(tc.wantShim), under(tc.wantWebapp))
			}
		})
	}
}

func TestInstallingAFileLeavesNoStampOfTheReplacedBuild(t *testing.T) {
	// Arrange: the build staged the artifact but not its source-tree stamp.
	staged, live := t.TempDir(), t.TempDir()
	writeFile(t, filepath.Join(staged, "zettel"), "new")
	writeFile(t, filepath.Join(staged, ".built-sha"), "sha-new")
	writeFile(t, filepath.Join(live, "zettel"), "old")
	writeFile(t, filepath.Join(live, ".source-tree"), "tree-old")
	in := installer{nonce: "n1", log: dlog.NewTestLogger()}

	// Act
	err := in.file(filepath.Join(staged, "zettel"), filepath.Join(live, "zettel"), stampsBeside(staged, live, ""))

	// Assert
	if err != nil {
		t.Fatalf("file: %v", err)
	}
	if _, err := os.Stat(filepath.Join(live, ".source-tree")); !os.IsNotExist(err) {
		t.Fatalf("stat the old source-tree stamp = %v, want it gone: it described the replaced build", err)
	}
	if got := readFile(t, filepath.Join(live, ".built-sha")); got != "sha-new" {
		t.Fatalf("built-sha = %q, want the staged stamp", got)
	}
}

func TestAFailedInstallLeavesNoStampBesideTheUnchangedArtifact(t *testing.T) {
	// Arrange: the staged artifact is absent, so the copy fails.
	staged, live := t.TempDir(), t.TempDir()
	writeFile(t, filepath.Join(live, "zettel"), "old")
	writeFile(t, filepath.Join(live, ".source-tree"), "tree-old")
	in := installer{nonce: "n1", log: dlog.NewTestLogger()}

	// Act
	err := in.file(filepath.Join(staged, "zettel"), filepath.Join(live, "zettel"), stampsBeside(staged, live, ""))

	// Assert
	if err == nil {
		t.Fatal("file succeeded, want the missing staged artifact to fail the install")
	}
	if _, err := os.Stat(filepath.Join(live, ".source-tree")); !os.IsNotExist(err) {
		t.Fatalf("stat the stamp = %v, want none: a reuse must build rather than trust a stamp an interrupted install left", err)
	}
}

func TestACopiedStampKeepsTheTimeItsBuildBegan(t *testing.T) {
	began := time.Date(2026, 12, 24, 1, 0, 0, 0, time.UTC)
	tests := []struct {
		name string
		file string
		copy func(in installer, src, dst string) error
		kept bool
	}{
		{name: "a stamp installed beside its artifact", file: ".shim-lock.source-tree", kept: true,
			copy: func(in installer, src, dst string) error { return in.stamps(map[string]string{src: dst}) }},
		{name: "a stamp inside an installed tree", file: ".source-tree", kept: true,
			copy: func(in installer, src, dst string) error { return in.dir(filepath.Dir(src), filepath.Dir(dst)) }},
		{name: "a stamp of the revision", file: ".built-sha", kept: true,
			copy: func(_ installer, src, dst string) error { return copyFile(src, dst, 0o644) }},
		{name: "an artifact", file: "zettel",
			copy: func(_ installer, src, dst string) error { return copyFile(src, dst, 0o755) }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			root := t.TempDir()
			src, dst := filepath.Join(root, "staged", tc.file), filepath.Join(root, "live", tc.file)
			writeFile(t, src, "staged")
			writeFile(t, dst, "old")
			if err := os.Chtimes(src, began, began); err != nil {
				t.Fatal(err)
			}

			// Act
			err := tc.copy(installer{nonce: "n1", log: dlog.NewTestLogger()}, src, dst)

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(dst)
			if err != nil {
				t.Fatal(err)
			}
			if got := info.ModTime().Equal(began); got != tc.kept {
				t.Fatalf("installed at %v, the build began at %v; want its time kept: %v", info.ModTime(), began, tc.kept)
			}
		})
	}
}

func TestAStagingDirectoryNeverPutsAVanishedStateRootBack(t *testing.T) {
	// Arrange: a state root that is gone.
	root := filepath.Join(t.TempDir(), "root")

	// Act.
	_, err := holdStaging(context.Background(), filepath.Join(root, "deploy", "staging", "1"))

	// Assert.
	if _, statErr := os.Stat(root); !errors.Is(err, fs.ErrNotExist) || !errors.Is(statErr, fs.ErrNotExist) {
		t.Fatalf("err = %v and the root %v, want a not-exist error and no root", err, statErr)
	}
}
