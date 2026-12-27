package installed

import (
	"os"
	"path/filepath"
	"testing"

	"zettel/shared/layout"
	"zettel/shared/layout/layouttest"
)

func checkoutRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	layouttest.Write(t, root)
	return root
}

func put(t *testing.T, file, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

func open(t *testing.T, root string, pinned layout.Places) *Places {
	t.Helper()
	p, err := Open(root, pinned)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func recorded(t *testing.T, root string) bool {
	t.Helper()
	_, err := os.Stat(filepath.Join(root, ".zettel", "installed.json"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return err == nil
}

func TestPlacesStayWhereTheyWereInstalledThroughALayoutMove(t *testing.T) {
	// Arrange: a boot records, then a landing moves the layout.
	root := checkoutRoot(t)
	exe := filepath.Join(root, "src", "daemon", "bin", "zettel")
	put(t, exe, "daemon")
	p := open(t, root, layout.Places{})
	if err := p.Boot(exe); err != nil {
		t.Fatal(err)
	}
	layouttest.WriteEntries(t, root, layouttest.Moved())

	// Act: the daemon restarts in the window.
	restarted := open(t, root, layout.Places{})
	targets, err := restarted.Targets()

	// Assert
	if err != nil || restarted.Daemon() != exe || targets.Daemon != filepath.Join(root, "moved", "src", "daemon", "bin", "zettel") {
		t.Fatalf("installed %s, targets %+v, %v; want the old place installed and the new one targeted", restarted.Daemon(), targets, err)
	}
}

func TestABootFromElsewhereRecordsNothing(t *testing.T) {
	root := checkoutRoot(t)
	exe := filepath.Join(t.TempDir(), "zettel")
	put(t, exe, "daemon")
	if err := open(t, root, layout.Places{}).Boot(exe); err != nil {
		t.Fatal(err)
	}
	if recorded(t, root) {
		t.Fatal("a daemon that is not the checkout's installed one wrote the record")
	}
}

func TestMoveToServesFromTheNewPlacesAndUndoGoesBack(t *testing.T) {
	// Arrange
	root := checkoutRoot(t)
	p := open(t, root, layout.Places{})
	old := layout.Places{Daemon: p.Daemon(), Shim: p.Shim(), Webapp: p.Webapp()}
	layouttest.WriteEntries(t, root, layouttest.Moved())
	targets, err := p.Targets()
	if err != nil {
		t.Fatal(err)
	}

	// Act
	undo, err := p.MoveTo(targets)
	if err != nil {
		t.Fatal(err)
	}
	moved := layout.Places{Daemon: p.Daemon(), Shim: p.Shim(), Webapp: p.Webapp()}
	record, err := layout.Installed(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := undo(); err != nil {
		t.Fatal(err)
	}
	back, err := layout.Installed(root)

	// Assert: the undo's record names the old places though the layout has moved.
	if moved != targets || record != targets {
		t.Fatalf("moved %+v recorded %+v, want %+v", moved, record, targets)
	}
	if err != nil || back != old || p.Shim() != old.Shim {
		t.Fatalf("after the undo: %+v, %v; want %+v", back, err, old)
	}
}

func TestMoveToTheSamePlacesWritesNothing(t *testing.T) {
	root := checkoutRoot(t)
	p := open(t, root, layout.Places{})
	targets, err := p.Targets()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.MoveTo(targets); err != nil {
		t.Fatal(err)
	}
	if recorded(t, root) {
		t.Fatal("an unmoved deploy wrote the record")
	}
}

func TestAPinnedPlaceNeverMoves(t *testing.T) {
	root := checkoutRoot(t)
	p := open(t, root, layout.Places{Shim: "/pinned/main.js", Webapp: "/pinned/dist"})
	layouttest.WriteEntries(t, root, layouttest.Moved())
	targets, err := p.Targets()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.MoveTo(targets); err != nil {
		t.Fatal(err)
	}
	if p.Shim() != "/pinned/main.js" || p.Webapp() != "/pinned/dist" || targets.Shim != "/pinned/main.js" || p.Daemon() != targets.Daemon {
		t.Fatalf("shim %s webapp %s daemon %s targets %+v", p.Shim(), p.Webapp(), p.Daemon(), targets)
	}
}

func TestTheInstalledShimGetsItsModuleMarker(t *testing.T) {
	cases := []struct {
		name     string
		bundle   bool
		marker   string
		pinned   bool
		want     string
		wantFile bool
	}{
		{name: "a bundle with none gets one", bundle: true, want: `{"type":"module"}` + "\n", wantFile: true},
		{name: "a marker already there is kept", bundle: true, marker: "{}", want: "{}", wantFile: true},
		{name: "no bundle, no marker"},
		{name: "a pinned bundle is left alone", bundle: true, pinned: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			root := checkoutRoot(t)
			dist := filepath.Join(root, "src", "shim", "claude", "dist")
			if tc.bundle {
				put(t, filepath.Join(dist, "main.js"), "bundle")
			}
			if tc.marker != "" {
				put(t, filepath.Join(dist, "package.json"), tc.marker)
			}
			var pinned layout.Places
			if tc.pinned {
				pinned.Shim = filepath.Join(dist, "main.js")
			}

			// Act
			err := open(t, root, pinned).Boot("/nowhere")

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			body, readErr := os.ReadFile(filepath.Join(dist, "package.json"))
			if tc.wantFile != (readErr == nil) || string(body) != tc.want {
				t.Fatalf("marker = %q, %v", body, readErr)
			}
		})
	}
}

func TestABadRecordRefusesTheOpen(t *testing.T) {
	root := checkoutRoot(t)
	put(t, filepath.Join(root, ".zettel", "installed.json"), "{")
	if _, err := Open(root, layout.Places{}); err == nil {
		t.Fatal("want a refusal")
	}
}

func TestAMissingLayoutRefusesTargets(t *testing.T) {
	root := checkoutRoot(t)
	p := open(t, root, layout.Places{})
	if err := os.Remove(filepath.Join(root, ".zettel", "layout.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Targets(); err == nil {
		t.Fatal("want a refusal")
	}
}

func TestTheBinaryToSpawn(t *testing.T) {
	cases := []struct {
		name string
		// installedSelf is whether the running binary is the installed one.
		installedSelf bool
	}{{name: "the installed daemon spawns whatever is installed", installedSelf: true}, {name: "another binary spawns itself"}}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			root := checkoutRoot(t)
			p := open(t, root, layout.Places{})
			self := p.Daemon()
			if !tc.installedSelf {
				self = filepath.Join(root, "elsewhere")
			}
			put(t, p.Daemon(), "daemon")
			put(t, self, "daemon")
			spawn := p.SpawnBinary(self)
			layouttest.WriteEntries(t, root, layouttest.Moved())
			targets, err := p.Targets()
			if err != nil {
				t.Fatal(err)
			}

			// Act
			if _, err := p.MoveTo(targets); err != nil {
				t.Fatal(err)
			}
			got := spawn()

			// Assert
			want := self
			if tc.installedSelf {
				want = targets.Daemon
			}
			if got != want {
				t.Fatalf("spawns %s, want %s", got, want)
			}
		})
	}
}
