package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"zettel/daemon/internal/lifecycleconfig"

	"zettel/daemon/internal/chessboardrpc"
	"zettel/daemon/internal/classifier"
	"zettel/daemon/internal/classifierupdate"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/drain"
	"zettel/daemon/internal/envc"
	"zettel/daemon/internal/externalbrowser"
	"zettel/daemon/internal/features"
	"zettel/daemon/internal/headless"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/prompts"
	"zettel/daemon/internal/readyworktrees"
	"zettel/daemon/internal/shimapi"

	"zettel/daemon/internal/slackchannels"

	"testing"
	"time"

	"zettel/daemon/internal/server"
	"zettel/daemon/internal/sessionlock"
	"zettel/daemon/internal/workspace"
	"zettel/logging/zettelhome"
)

// TestAdoptedDeathWitnessReportsAFreeLockAsDeath pins that a workspace lock
// which reads free is the evidence that stops the redial loop.
func TestAdoptedDeathWitnessReportsAFreeLockAsDeath(t *testing.T) {
	// Arrange.
	witness := adoptedDeathWitness(func(string) (shimapi.State, error) {
		return shimapi.StateFree, nil
	})

	// Act.
	free, err := witness("/w")

	// Assert.
	if err != nil || !free {
		t.Fatalf("witness() = %t, %v, want true and no error", free, err)
	}
}

// TestAdoptedDeathWitnessReportsAHeldLockAsAlive pins that a lock a shim still
// holds is never read as a death.
func TestAdoptedDeathWitnessReportsAHeldLockAsAlive(t *testing.T) {
	// Arrange.
	witness := adoptedDeathWitness(func(string) (shimapi.State, error) {
		return shimapi.StateHeld, nil
	})

	// Act.
	free, err := witness("/w")

	// Assert.
	if err != nil || free {
		t.Fatalf("witness() = %t, %v, want false and no error", free, err)
	}
}

// TestAdoptedDeathWitnessSurfacesACouldNotTellProbe pins the boot rule: a probe
// that could not tell is never read as free, and its error is surfaced rather
// than swallowed into a "not free" answer.
func TestAdoptedDeathWitnessSurfacesACouldNotTellProbe(t *testing.T) {
	// Arrange.
	witness := adoptedDeathWitness(func(string) (shimapi.State, error) {
		return shimapi.StateUnknown, errors.New("permission denied")
	})

	// Act.
	free, err := witness("/w")

	// Assert.
	if free || err == nil {
		t.Fatalf("witness() = %t, %v, want false and the probe error", free, err)
	}
}

// TestResolveStartBoundDefaultsToTheProductionWindow pins that an unset knob
// leaves the production window in force.
func TestResolveStartBoundDefaultsToTheProductionWindow(t *testing.T) {
	// Arrange, Act.
	got, err := resolveStartBound("")

	// Assert.
	if err != nil {
		t.Fatalf("resolveStartBound(\"\") = error %v", err)
	}
	if got != workspace.DefaultStartSessionBound {
		t.Fatalf("resolveStartBound(\"\") = %v, want %v", got, workspace.DefaultStartSessionBound)
	}
}

// TestResolveStartBoundRefusesAMalformedValue pins the same refusal the
// adoption bound makes: a knob that silently did nothing would make the run it
// was set for report a bound it never used.
func TestResolveStartBoundRefusesAMalformedValue(t *testing.T) {
	// Arrange, Act.
	_, err := resolveStartBound("presently")

	// Assert.
	if err == nil {
		t.Fatalf("resolveStartBound(\"presently\") = nil error, want a refusal")
	}
}

// TestResolveStartBoundRefusesANonPositiveValue pins the other refusal: a zero
// bound would expire every start before the shim was asked.
func TestResolveStartBoundRefusesANonPositiveValue(t *testing.T) {
	// Arrange, Act.
	_, err := resolveStartBound("0s")

	// Assert.
	if err == nil {
		t.Fatalf("resolveStartBound(\"0s\") = nil error, want a refusal")
	}
}

// TestResolveStartBoundReadsADuration pins the ordinary case.
func TestResolveStartBoundReadsADuration(t *testing.T) {
	// Arrange, Act.
	got, err := resolveStartBound("250ms")

	// Assert.
	if err != nil {
		t.Fatalf("resolveStartBound(\"250ms\") = error %v", err)
	}
	if got != 250*time.Millisecond {
		t.Fatalf("resolveStartBound(\"250ms\") = %v, want 250ms", got)
	}
}

// gatedFleet is a session fleet with one operated session, GATED or not.
type gatedFleet struct{ gated bool }

func (f gatedFleet) HostSessionFacts(ids.WorkspaceID) (workspace.HostSessionFacts, bool) {
	return workspace.HostSessionFacts{}, false
}

func (f gatedFleet) ColdGateShown(ids.WorkspaceID) bool { return f.gated }

func TestTheHostViewsStandingGateIsTheFleetsShownColdGate(t *testing.T) {
	tests := []struct {
		name     string
		gated    bool
		wantKind server.HostGateKind
	}{
		{name: "a shown cold gate stands", gated: true, wantKind: server.HostGateColdGate},
		{name: "no gate stands once it is answered", gated: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			facts := hostSessionFacts{fleet: gatedFleet{gated: tc.gated}}

			// Act
			kind, stands := facts.StandingGate("ws-1")

			// Assert
			if stands != tc.gated || kind != tc.wantKind {
				t.Fatalf("StandingGate = (%v, %v), want (%v, %v)", kind, stands, tc.wantKind, tc.gated)
			}
		})
	}
}

// resolvePaths answers the ONE kernel-lock directory the fleet, the boot
// sequence and the reaper are all handed: sessionlock.ResolveRunDir's.
func TestResolvePathsTakesTheLockDirectoryFromSessionlock(t *testing.T) {
	tests := []struct {
		name    string
		env     string
		want    string
		wantErr string
	}{
		{name: "the override is the lock directory", env: "/tmp/locks", want: "/tmp/locks"},
		{name: "a relative override refuses the boot", env: "locks", wantErr: "resolve the kernel-lock directory"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			t.Setenv("ZETTEL_CHECKOUT", "/repo")
			t.Setenv(sessionlock.RunDirEnv, tt.env)

			// Act.
			got, err := resolvePaths(options{})

			// Assert.
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("resolvePaths() = (%+v, %v), want an error containing %q", got, err, tt.wantErr)
				}
				return
			}
			if err != nil || got.RunDir != tt.want {
				t.Fatalf("resolvePaths() = (RunDir %q, %v), want %q", got.RunDir, err, tt.want)
			}
		})
	}
}

func TestHomeRepositoryCheckout(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string
		want string
	}{
		{name: "the checkout by default", env: map[string]string{}, want: "/checkout"},
		{name: "none when the environment opts out", env: map[string]string{envNoHomeRepository: "1"}, want: ""},
		{name: "the checkout for any other value", env: map[string]string{envNoHomeRepository: "0"}, want: "/checkout"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			got := homeRepositoryCheckout("/checkout", func(key string) string { return tc.env[key] })

			// Assert
			if got != tc.want {
				t.Fatalf("homeRepositoryCheckout = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestResolveAdoptAwaitsParticipants(t *testing.T) {
	tests := []struct {
		name    string
		forbid  string
		value   string
		want    bool
		wantErr string
	}{
		{name: "unset leaves the seam off", value: "", want: false},
		{name: "a test run sets it", forbid: "1", value: "1", want: true},
		{name: "a live daemon refuses it", forbid: "", value: "1", wantErr: "honored only with " + envc.EnvForbidVendorCalls},
		{name: "any other value is refused", forbid: "1", value: "yes", wantErr: "is not 1"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			t.Setenv(envc.EnvForbidVendorCalls, tc.forbid)

			// Act
			got, err := resolveAdoptAwaitsParticipants(envc.Load(), tc.value)

			// Assert
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("resolveAdoptAwaitsParticipants = (%v, %v), want an error naming %q", got, err, tc.wantErr)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("resolveAdoptAwaitsParticipants = (%v, %v), want (%v, nil)", got, err, tc.want)
			}
		})
	}
}

// TestBuildBrowser pins which daemons get an external browser opener, and that
// a malformed Slack teams variable refuses the boot with an ERROR record.
func TestBuildBrowser(t *testing.T) {
	tests := []struct {
		name           string
		noBrowser      bool
		env            map[string]string
		defaultPresent bool
		wantOpener     bool
		wantTeams      externalbrowser.SlackTeams
		wantErr        bool
		wantRecord     dlog.Record
	}{
		{
			name:       "--no-browser builds no opener",
			noBrowser:  true,
			wantRecord: dlog.Record{Level: dlog.LevelWarn, Operation: graphOperation},
		},
		{
			name:           "--no-browser on a host with the pinned launcher builds no opener",
			noBrowser:      true,
			defaultPresent: true,
			wantRecord:     dlog.Record{Level: dlog.LevelWarn, Operation: graphOperation},
		},
		{
			name:       "no launcher on the host builds no opener",
			wantRecord: dlog.Record{Level: dlog.LevelWarn, Operation: graphOperation},
		},
		{
			name:           "the pinned launcher builds an opener and records the Slack teams",
			env:            map[string]string{externalbrowser.EnvSlackTeams: "acme=T0123ABCD"},
			defaultPresent: true,
			wantOpener:     true,
			wantTeams:      externalbrowser.SlackTeams{"acme": "T0123ABCD"},
			wantRecord:     dlog.Record{Level: dlog.LevelInfo, Operation: opSlackTeams},
		},
		{
			name:       "a launcher override builds an opener",
			env:        map[string]string{externalbrowser.EnvBrowserCmd: "/bin/true"},
			wantOpener: true,
			wantRecord: dlog.Record{Level: dlog.LevelInfo, Operation: opSlackTeams},
		},
		{
			name:           "a malformed Slack teams variable refuses the boot",
			env:            map[string]string{externalbrowser.EnvSlackTeams: "acme"},
			defaultPresent: true,
			wantErr:        true,
			wantRecord:     dlog.Record{Level: dlog.LevelError, Operation: opSlackTeams},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			log := dlog.NewTestLogger()
			getenv := func(k string) string { return tc.env[k] }

			// Act.
			browser, teams, err := buildBrowser(tc.noBrowser, getenv, tc.defaultPresent, log)

			// Assert.
			if (err != nil) != tc.wantErr {
				t.Fatalf("buildBrowser() error = %v, wantErr %v", err, tc.wantErr)
			}
			if (browser != nil) != tc.wantOpener {
				t.Fatalf("buildBrowser() opener = %v, want one: %v", browser, tc.wantOpener)
			}
			if len(teams) != len(tc.wantTeams) || !maps.Equal(teams, tc.wantTeams) {
				t.Fatalf("buildBrowser() teams = %v, want %v", teams, tc.wantTeams)
			}
			found := slices.ContainsFunc(log.Records(), func(r dlog.Record) bool {
				return r.Level == tc.wantRecord.Level && r.Operation == tc.wantRecord.Operation
			})
			if !found {
				t.Fatalf("records = %+v, want a %s record under %s", log.Records(), tc.wantRecord.Level, tc.wantRecord.Operation)
			}
		})
	}
}

// TestSlackChannelSubdomain pins which subdomain a workspace's channels link
// on, and that the boot records why when they link on none.
func TestSlackChannelSubdomain(t *testing.T) {
	tests := []struct {
		name    string
		teams   externalbrowser.SlackTeams
		want    string
		wantCtx dlog.Context
	}{
		{name: "no team links no channel", want: "",
			wantCtx: dlog.Context{"env": externalbrowser.EnvSlackTeams}},
		{name: "one team links on its subdomain", teams: externalbrowser.SlackTeams{"acme": "T0123ABCD"}, want: "acme",
			wantCtx: dlog.Context{"subdomain": "acme"}},
		{name: "several teams link no channel", teams: externalbrowser.SlackTeams{"b": "T2", "a": "T1"}, want: "",
			wantCtx: dlog.Context{"env": externalbrowser.EnvSlackTeams, "subdomains": []string{"a", "b"}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			log := dlog.NewTestLogger()

			// Act.
			got := slackChannelSubdomain(tc.teams, log)

			// Assert.
			if got != tc.want {
				t.Fatalf("slackChannelSubdomain() = %q, want %q", got, tc.want)
			}
			records := log.Records()
			if len(records) != 1 || records[0].Level != dlog.LevelInfo || records[0].Operation != opSlackChannelLinks {
				t.Fatalf("records = %+v, want one info record under %s", records, opSlackChannelLinks)
			}
			if !reflect.DeepEqual(map[string]any(records[0].Context), map[string]any(tc.wantCtx)) {
				t.Fatalf("record context = %#v, want %#v", records[0].Context, tc.wantCtx)
			}
		})
	}
}

func TestResolvePathsNamesTheRequirementsManifestAtTheModuleRoot(t *testing.T) {
	// Arrange
	root := filepath.FromSlash("/repo")
	t.Setenv("ZETTEL_CHECKOUT", root)
	t.Setenv(sessionlock.RunDirEnv, "/tmp/locks")

	// Act
	got, err := resolvePaths(options{})

	// Assert
	if err != nil || got.RequirementsManifest != filepath.Join(root, "requirements.json") {
		t.Fatalf("resolvePaths() = (RequirementsManifest %q, %v), want the manifest at the module root %q", got.RequirementsManifest, err, root)
	}
}

func TestRequireManifest(t *testing.T) {
	tests := []struct {
		name      string
		body      *string
		wantErr   bool
		wantLevel string
	}{
		{name: "a manifest that reads lets the boot go on", body: ptr(`{"requirements": [{"id": "h", "kind": "env", "name": "ZETTEL_PERSISTENT_WIFI_HOTSPOT"}]}`), wantLevel: dlog.LevelDebug},
		{name: "a missing manifest refuses the boot", wantErr: true, wantLevel: dlog.LevelError},
		{name: "a manifest that does not parse refuses the boot", body: ptr(`{"requirements": [`), wantErr: true, wantLevel: dlog.LevelError},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			manifest := filepath.Join(t.TempDir(), "requirements.json")
			if tt.body != nil {
				if err := os.WriteFile(manifest, []byte(*tt.body), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			log := dlog.NewTestLogger()

			// Act
			err := requireManifest(manifest, log)

			// Assert
			if (err != nil) != tt.wantErr {
				t.Fatalf("requireManifest = %v, want an error: %v", err, tt.wantErr)
			}
			rec, found := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: tt.wantLevel, Operation: graphOperation})
			if !found || rec.Context["manifest"] != manifest {
				t.Fatalf("records = %+v, want a %s record naming the manifest", log.Records(), tt.wantLevel)
			}
			if tt.wantErr && rec.Context["cause"] == "" {
				t.Fatalf("record = %+v, want the cause named", rec)
			}
		})
	}
}

func TestDeployConfigFiles(t *testing.T) {
	const carried = "pre_deploy: {}\n"
	tests := []struct {
		name       string
		built      func() ([]byte, bool)
		want       lifecycleconfig.Files
		wantRecord string
		wantFields dlog.Context
	}{
		{name: "a build that carries its config is pinned to it",
			built:      func() ([]byte, bool) { return []byte(carried), true },
			want:       lifecycleconfig.Pinned{Repository: "/checkout", Config: []byte(carried), Disk: lifecycleconfig.OnDisk{}},
			wantRecord: "this daemon reads its own repository's deploy config from its build's snapshot",
			wantFields: dlog.Context{"repository": "/checkout", "config_sha256": fmt.Sprintf("%x", sha256.Sum256([]byte(carried))), "config_bytes": len(carried)}},
		{name: "a build that carries an empty config is pinned to it, so the empty file is refused as one",
			built:      func() ([]byte, bool) { return nil, true },
			want:       lifecycleconfig.Pinned{Repository: "/checkout", Disk: lifecycleconfig.OnDisk{}},
			wantRecord: "this daemon reads its own repository's deploy config from its build's snapshot",
			wantFields: dlog.Context{"repository": "/checkout", "config_bytes": 0}},
		{name: "a build that carries none reads every checkout's own file",
			built:      func() ([]byte, bool) { return nil, false },
			want:       lifecycleconfig.OnDisk{},
			wantRecord: "this build carries no snapshot of its repository's deploy config; every repository's config is read from its own checkout",
			wantFields: dlog.Context{"repository": "/checkout"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			log := dlog.NewTestLogger()

			// Act
			files := deployConfigFiles(paths{Checkout: "/checkout"}, tt.built, log)

			// Assert
			if !reflect.DeepEqual(files, tt.want) {
				t.Fatalf("files = %#v, want %#v", files, tt.want)
			}
			record, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: "info", Message: tt.wantRecord})
			if !ok {
				t.Fatalf("records = %+v, want %q", log.Records(), tt.wantRecord)
			}
			for key, want := range tt.wantFields {
				if record.Context[key] != want {
					t.Errorf("record %s = %v, want %v", key, record.Context[key], want)
				}
			}
		})
	}
}

func TestGateEnvCarriesTheDaemonsPath(t *testing.T) {
	tests := []struct {
		name     string
		emacsDir string
		want     string
	}{
		{name: "no configured app: the daemon's PATH alone", want: "PATH=/opt/homebrew/bin:/usr/bin"},
		{name: "a configured app: its executables ahead of the daemon's PATH", emacsDir: "/Applications/Zettel Emacs.app/Contents/MacOS", want: "PATH=/Applications/Zettel Emacs.app/Contents/MacOS:/opt/homebrew/bin:/usr/bin"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act / Assert
			if got := gateEnv("/opt/homebrew/bin:/usr/bin", tt.emacsDir); !slices.Equal(got, []string{tt.want}) {
				t.Fatalf("gateEnv = %v, want %q", got, tt.want)
			}
		})
	}
}

func TestGateEmacsDirIsTheConfiguredAppOrTheBoot(t *testing.T) {
	const manifest = `{"requirements": [{"id": "emacs", "kind": "emacs", "install": {"source": {"darwin": {"app": %q}}}}]}`
	tests := []struct {
		name      string
		body      string
		goos      string
		installed bool
		wantDir   bool
		wantErr   bool
		wantLevel string
		wantMsg   string
	}{
		{name: "an installed app is the gates' Emacs", body: manifest, goos: "darwin", installed: true, wantDir: true, wantLevel: dlog.LevelInfo, wantMsg: "the merge gates run the configured Emacs app"},
		{name: "an app with no executable is still named, at WARN", body: manifest, goos: "darwin", wantDir: true, wantLevel: dlog.LevelWarn, wantMsg: "the configured Emacs app has no executable, so every ERT gate fails until it is installed"},
		{name: "a platform with no app leaves the PATH's emacs", body: manifest, goos: "linux", wantLevel: dlog.LevelInfo, wantMsg: "the platform names no Emacs app, so the merge gates run the emacs on the daemon's PATH"},
		{name: "a manifest with no emacs requirement refuses the boot", body: `{"requirements": []}`, goos: "darwin", wantErr: true, wantLevel: dlog.LevelError, wantMsg: "the configured Emacs could not be read from the requirements manifest; the boot is refused"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			app := filepath.Join(t.TempDir(), "Zettel Emacs.app")
			dir := filepath.Join(app, "Contents", "MacOS")
			if tt.installed {
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "emacs"), []byte("#!/bin/sh\n"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			body := tt.body
			if strings.Contains(body, "%q") {
				body = fmt.Sprintf(body, app)
			}
			path := filepath.Join(t.TempDir(), "requirements.json")
			if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
			log := dlog.NewTestLogger()

			// Act
			got, err := gateEmacsDir(path, tt.goos, defaultHome(t), log)

			// Assert
			if (err != nil) != tt.wantErr {
				t.Fatalf("gateEmacsDir error = %v, want error %v", err, tt.wantErr)
			}
			want := ""
			if tt.wantDir {
				want = dir
			}
			if got != want {
				t.Fatalf("gateEmacsDir = %q, want %q", got, want)
			}
			if _, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: tt.wantLevel, Message: tt.wantMsg}); !ok {
				t.Fatalf("records = %+v, want a %s record %q", log.Records(), tt.wantLevel, tt.wantMsg)
			}
		})
	}
}

func TestGateEnvRefusesADaemonWithNoPath(t *testing.T) {
	// Arrange
	defer func() {
		if recover() == nil {
			t.Fatal("gateEnv with no PATH did not panic")
		}
	}()

	// Act
	gateEnv("", "")
}

// notedRefusals is a drain controller that records only NoteRefusal; every
// other method is the nil embedded interface, which the noter never reaches.
type notedRefusals struct {
	drain.Controller
	noted []ids.WorkspaceID
}

func (n *notedRefusals) NoteRefusal(ws ids.WorkspaceID) { n.noted = append(n.noted, ws) }

func TestRefusalNoterForwardsToTheControllerItsRefPointsAt(t *testing.T) {
	cases := []struct {
		name string
		ws   ids.WorkspaceID
	}{
		{name: "one refused submission", ws: "ws-refused"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: the graph fills the ref in after the noter is built.
			var controller drain.Controller
			noter := refusalNoter{ref: &controller}
			recorder := &notedRefusals{}
			controller = recorder

			// Act
			noter.NoteRefusal(tc.ws)

			// Assert
			if want := []ids.WorkspaceID{tc.ws}; !slices.Equal(recorder.noted, want) {
				t.Fatalf("noted = %v, want %v", recorder.noted, want)
			}
		})
	}
}

func TestMetricsStoreURLReadsItsEnvironmentVariableOrTheDefault(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string
		want string
	}{
		{name: "unset in the default home is its store's port", want: "http://127.0.0.1:8428"},
		{name: "unset in a home of its own is that home's port", env: map[string]string{zettelhome.Env: "/srv/z2"}, want: fmt.Sprintf("http://127.0.0.1:%d", zettelhome.At("/srv/z2").MetricsPort())},
		{name: "set names the store", env: map[string]string{metricsStoreURLEnv: "http://127.0.0.1:9999"}, want: "http://127.0.0.1:9999"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			getenv := func(key string) string { return tt.env[key] }
			home, err := zettelhome.From(getenv, "darwin", "/Users/ada")
			if err != nil {
				t.Fatal(err)
			}

			// Act
			got := metricsStoreURL(getenv, home)

			// Assert
			if got != tt.want {
				t.Fatalf("metricsStoreURL = %q; want %q", got, tt.want)
			}
		})
	}
}

// ptr is a string's address, for an optional field a case sets.
func ptr(s string) *string { return &s }

func TestTheChessBoardsFollowTheChesscomFeatures(t *testing.T) {
	tests := []struct {
		name    string
		on      features.Set
		wantOff bool
	}{
		{name: "the features off dial no service and draw every board off", on: features.Set{Slack: true}, wantOff: true},
		{name: "the features on serve the chess board service's boards", on: features.Set{Chesscom: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			log := dlog.NewTestLogger()

			// Act
			boards, err := buildChessBoards(context.Background(), tt.on, filepath.Join(t.TempDir(), "chessboard.sock"), log)

			// Assert
			if err != nil {
				t.Fatalf("buildChessBoards = %v", err)
			}
			_, off := boards.(chessboardrpc.Off)
			if off != tt.wantOff {
				t.Fatalf("boards = %T, want off %v", boards, tt.wantOff)
			}
			logged := false
			for _, r := range log.Records() {
				logged = logged || (r.Operation == opChessBoards && r.Context["branch"] == "off")
			}
			if logged != tt.wantOff {
				t.Fatalf("records = %v, want the off branch logged %v", log.Records(), tt.wantOff)
			}
		})
	}
}

func TestTheSlackFeaturesOffBuildNothingOfSlack(t *testing.T) {
	// Arrange
	log := dlog.NewTestLogger()

	// Act
	renewer, channels, err := buildSlack(context.Background(), slackParams{On: features.Set{Chesscom: true}, Log: log})

	// Assert
	if err != nil || renewer != nil {
		t.Fatalf("buildSlack = (%v, %v), want no renewer", renewer, err)
	}
	if _, off := channels.(slackchannels.Off); !off {
		t.Fatalf("channels = %T, want slackchannels.Off", channels)
	}
	logged := false
	for _, r := range log.Records() {
		logged = logged || (r.Operation == opSlackFeatures && r.Context["branch"] == "off")
	}
	if !logged {
		t.Fatalf("records = %v, want the off branch logged", log.Records())
	}
}

func TestTheSlackFeaturesOnBuildTheChannelDirectory(t *testing.T) {
	// Arrange: a mocked daemon keeps no GNS sign-in alive.
	log := dlog.NewTestLogger()

	// Act
	renewer, channels, err := buildSlack(context.Background(), slackParams{On: features.Set{Slack: true}, Mocked: true, Log: log})

	// Assert
	if err != nil || renewer != nil {
		t.Fatalf("buildSlack = (%v, %v), want no renewer under mocked vendors", renewer, err)
	}
	if _, ok := channels.(*slackchannels.Directory); !ok {
		t.Fatalf("channels = %T, want the channel directory", channels)
	}
}

func TestTheWorkRootIsChessComsOnlyWhileTheChesscomFeaturesAreOn(t *testing.T) {
	tests := []struct {
		name string
		on   features.Set
		want string
	}{
		{name: "on", on: features.Set{Chesscom: true}, want: "/work/root"},
		{name: "off", on: features.Set{Slack: true}, want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := chesscomWorkRoot(tt.on, "/work/root")

			// Assert
			if got != tt.want {
				t.Fatalf("chesscomWorkRoot = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestTheTakeoverOfABootBesideOlderDaemonsWaitsForItsOwnBoot(t *testing.T) {
	held := errors.New("the boot claim's own answer")
	tests := []struct {
		name string
		// beside is whether the daemon boots beside older ones; primed whether
		// its opening views are drawn; ended whether its lifetime has ended.
		beside, primed, ended bool
		want                  error
	}{
		{name: "a successor waits for the claim at once", want: held},
		{name: "a boot beside older daemons asks once its views are drawn", beside: true, primed: true, want: held},
		{name: "a boot that ends before its views are drawn takes nothing over", beside: true, ended: true, want: context.Canceled},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tt.ended {
				cancel()
			}
			primed := make(chan struct{})
			if tt.primed {
				close(primed)
			}

			// Act
			err := afterPrimed(tt.beside, primed, func(context.Context) error { return held })(ctx)

			// Assert
			if !errors.Is(err, tt.want) {
				t.Fatalf("the wait answered %v, want %v", err, tt.want)
			}
		})
	}
}

// defaultHome is a user's home at the platform's own place.
func defaultHome(t *testing.T) zettelhome.Home {
	t.Helper()
	home, err := zettelhome.From(func(string) string { return "" }, "darwin", "/Users/ada")
	if err != nil {
		t.Fatal(err)
	}
	return home
}

// answeringRunner is a headless.Runner that answers every run with its text.
type answeringRunner string

func (r answeringRunner) Run(context.Context, headless.Request) (headless.Response, error) {
	return headless.Response{Text: string(r)}, nil
}

func (r answeringRunner) Bin() string { return "/fake/claude" }

// committingGit is a classifierupdate.Git whose paths are clean and whose
// commits are recorded as "<dir> <path>".
type committingGit struct{ commits []string }

func (g *committingGit) PathClean(context.Context, string, string) (bool, error) { return true, nil }

func (g *committingGit) CommitPath(_ context.Context, dir, path, _ string) (string, error) {
	g.commits = append(g.commits, dir+" "+path)
	return "aaaabbbbccccdddd", nil
}

// TestTheClassifierPromptUpdaterRewritesTheDaemonsOwnPromptsDirectory pins
// which directory the updater is given: the prompts directory the classifier
// reads its brief from, rewritten on disk and committed there with that
// checkout held.
func TestTheClassifierPromptUpdaterRewritesTheDaemonsOwnPromptsDirectory(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	brief := prompts.Path(dir, classifier.BriefRouting)
	for path, content := range map[string]string{
		brief: "<!-- used by: this test; placeholders: {{new_message}} -->\nRoute {{new_message}}.\n",
		prompts.Path(dir, classifierupdate.BriefRewrite): "<!-- used by: this test; placeholders: {{current_prompt}}, {{instruction}}, {{example_text}}, {{example_route}} -->\n" +
			"{{current_prompt}} {{instruction}} {{example_text}} {{example_route}}\n",
	} {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git := &committingGit{}
	at := paths{Checkout: t.TempDir(), WebappDist: t.TempDir(), VocabDir: t.TempDir(), PromptsDir: dir}
	var held []string
	hold := func(_ context.Context, dir string) (func(), error) {
		held = append(held, dir)
		return func() { held = append(held, "released") }, nil
	}
	updater, err := buildClassifierPrompt(answeringRunner("Route ⟦new_message⟧ at once."), git, at, hold, dlog.NewTestLogger())
	if err != nil {
		t.Fatalf("buildClassifierPrompt: %v", err)
	}

	// Act
	_, err = updater.Update(context.Background(), classifierupdate.Request{Instruction: "route at once",
		Example: classifierupdate.Example{Text: "now", Route: classifier.RouteInterrupt}})

	// Assert
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	loaded, err := prompts.Load(dir, classifier.BriefRouting)
	if err != nil || !strings.Contains(loaded.Body, "Route {{new_message}} at once.") {
		t.Fatalf("the brief on disk = %+v, %v; want the rewrite", loaded, err)
	}
	if want := []string{dir + " " + brief}; !slices.Equal(git.commits, want) {
		t.Fatalf("commits = %v, want %v", git.commits, want)
	}
	if want := []string{dir, "released"}; !slices.Equal(held, want) {
		t.Fatalf("the checkout was held as %v, want %v", held, want)
	}
}

func TestDeployStamp(t *testing.T) {
	tests := []struct {
		name string
		env  string
		// arrange writes the stamp file at the path, or leaves it missing.
		arrange func(t *testing.T, path string)
		want    string
		wantErr string
	}{
		{name: "the environment outranks the file", env: "from-env", arrange: writesStamp("from-file"), want: "from-env"},
		{name: "the file's stamp is trimmed", arrange: writesStamp("  abc123\n"), want: "abc123"},
		{name: "a missing file is no stamp, not a failure", arrange: func(*testing.T, string) {}, want: ""},
		{name: "a blank file is refused", arrange: writesStamp(" \n"), wantErr: "is empty"},
		{name: "a file that cannot be read is refused", arrange: func(t *testing.T, path string) {
			if err := os.Mkdir(path, 0o755); err != nil {
				t.Fatal(err)
			}
		}, wantErr: "read the deploy stamp"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			t.Setenv(DeployStampEnv, tt.env)
			path := filepath.Join(t.TempDir(), "deploy.stamp")
			tt.arrange(t, path)

			// Act
			got, err := deployStamp(path)()

			// Assert
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) || !strings.Contains(err.Error(), path) {
					t.Fatalf("deployStamp = %q, %v; want an error naming %q and %s", got, err, tt.wantErr, path)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("deployStamp = %q, %v; want %q", got, err, tt.want)
			}
		})
	}
}

// writesStamp arranges a deploy stamp file holding TEXT.
func writesStamp(text string) func(*testing.T, string) {
	return func(t *testing.T, path string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestResolveReadyWorktrees(t *testing.T) {
	for _, tc := range []struct {
		name, value string
		want        int
		refused     bool
	}{
		{"unset keeps the default", "", readyworktrees.DefaultCount, false},
		{"a count", "3", 3, false},
		{"zero turns the pool off", "0", 0, false},
		{"a negative count is refused", "-1", 0, true},
		{"a word is refused", "many", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveReadyWorktrees(tc.value)
			if got != tc.want || (err != nil) != tc.refused {
				t.Fatalf("resolveReadyWorktrees(%q) = %d, %v; want %d, refused %v", tc.value, got, err, tc.want, tc.refused)
			}
			if err != nil && !strings.Contains(err.Error(), envReadyWorktrees) {
				t.Fatalf("the refusal %q does not name %s", err, envReadyWorktrees)
			}
		})
	}
}
