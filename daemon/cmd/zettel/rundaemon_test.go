package main

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"zettel/daemon/internal/daemonaddr"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/wsm"
	"zettel/logging/zettelhome"
)

// fakeProcessEnv is a process environment that reads GETENV's answers, and
// moves and renames nothing.
func fakeProcessEnv(vars map[string]string) processEnv {
	return processEnv{
		Getenv: func(name string) string { return vars[name] },
		Setenv: func(string, string) error { return nil },
		Getwd:  func() (string, error) { return "/started", nil },
		Chdir:  func(string) error { return nil },
		Home:   func() (zettelhome.Home, error) { return zettelhome.At("/z"), nil },
	}
}

// bootEnvironment states the environment a spine test's daemon reads.
func bootEnvironment(t *testing.T) {
	t.Helper()
	t.Setenv("ZETTEL_FORBID_VENDOR_CALLS", "1")
	t.Setenv(wsm.EnvTestUnsyncedWrites, "1")
	t.Setenv(dlog.LevelEnvironment, "info")
}

// TestRunDaemonRefusesBeforeItTouchesTheStateRoot pins the checks that come
// before the boot claim: each exits exitFailure with its reason on stderr, and
// the state root is left as it was, with no run log and no lock.
func TestRunDaemonRefusesBeforeItTouchesTheStateRoot(t *testing.T) {
	refused := errors.New("refused")
	tests := []struct {
		name   string
		adjust func(*options, *processEnv)
		want   string
	}{
		{name: "no default config dir", want: "Roots.Default is required",
			adjust: func(o *options, _ *processEnv) { o.defaultConfigDir = "" }},
		{name: "a multi-repo root with no config dir for it", want: "Roots.MultiRepo is required",
			adjust: func(o *options, _ *processEnv) { o.multiRepoConfigDir = "" }},
		{name: "a relative path flag", want: `--webapp-dist "dist" is relative`,
			adjust: func(o *options, _ *processEnv) { o.webapp = "dist" }},
		{name: "a home that does not resolve", want: "where Zettel keeps its files: refused",
			adjust: func(_ *options, e *processEnv) {
				e.Home = func() (zettelhome.Home, error) { return zettelhome.Home{}, refused }
			}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			bootEnvironment(t)
			root := shortRoot(t)
			opts := options{stateDir: root, holder: testHolder(t), defaultConfigDir: "/roots/default", multiRepoConfigDir: "/roots/work"}
			env := fakeProcessEnv(map[string]string{envMultiRepoRoot: "/work"})
			tt.adjust(&opts, &env)
			var stderr bytes.Buffer

			// Act
			code := runDaemon(context.Background(), opts, newTestHooks().hooks, env, &stderr)

			// Assert
			if code != exitFailure || !strings.Contains(stderr.String(), tt.want) {
				t.Fatalf("runDaemon = %d with stderr %q, want %d naming %q", code, stderr.String(), exitFailure, tt.want)
			}
			left, err := os.ReadDir(root)
			if err != nil {
				t.Fatal(err)
			}
			if len(left) != 0 {
				t.Fatalf("the refused boot left %v in the state root, want it untouched", left)
			}
		})
	}
}

// TestRunDaemonAnswersTheClaimLosersStatus pins what an unflagged second daemon
// tells whoever launched it: exitClaimLost, the reason on stderr, and the
// incumbent's advertisement byte for byte as it was.
func TestRunDaemonAnswersTheClaimLosersStatus(t *testing.T) {
	// Arrange
	bootEnvironment(t)
	root := shortRoot(t)
	incumbent, before := publishedIncumbent(t, root)
	var stderr bytes.Buffer
	opts := options{stateDir: root, holder: testHolder(t), defaultConfigDir: "/roots/default"}

	// Act
	code := runDaemon(context.Background(), opts, newTestHooks().hooks, fakeProcessEnv(nil), &stderr)

	// Assert
	if code != exitClaimLost || !strings.Contains(stderr.String(), daemonaddr.ErrClaimed.Error()) {
		t.Fatalf("runDaemon = %d with stderr %q, want %d naming %q", code, stderr.String(), exitClaimLost, daemonaddr.ErrClaimed)
	}
	requireAdvertisement(t, root, before)
	if err := incumbent.Verify(); err != nil {
		t.Fatalf("the incumbent's claim after the refusal: %v, want it intact", err)
	}
}

// TestRunDaemonAnswersAFailedBootsStatus pins that a boot step's failure is
// exitFailure with its reason on stderr.
func TestRunDaemonAnswersAFailedBootsStatus(t *testing.T) {
	// Arrange
	bootEnvironment(t)
	var stderr bytes.Buffer
	opts := options{stateDir: shortRoot(t), holder: testHolder(t), defaultConfigDir: "/roots/default"}

	// Act: the test hooks' graph refuses with errServed.
	code := runDaemon(context.Background(), opts, newTestHooks().hooks, fakeProcessEnv(nil), &stderr)

	// Assert
	if code != exitFailure || !strings.Contains(stderr.String(), errServed.Error()) {
		t.Fatalf("runDaemon = %d with stderr %q, want %d naming %q", code, stderr.String(), exitFailure, errServed)
	}
}

// TestRunDaemonAnswersAnOrderlyExitsStatus pins that a daemon told to leave
// exits 0 and says nothing on stderr.
func TestRunDaemonAnswersAnOrderlyExitsStatus(t *testing.T) {
	// Arrange
	bootEnvironment(t)
	ctx, leave := context.WithCancel(context.Background())
	defer leave()
	th := servingHooks(&answeringSequence{})
	th.hooks.Serve = func(ctx context.Context, _ net.Listener, _ http.Handler, _ serveExit) error {
		leave()
		<-ctx.Done()
		return nil
	}
	var stderr bytes.Buffer
	opts := options{stateDir: shortRoot(t), holder: testHolder(t), defaultConfigDir: "/roots/default"}

	// Act
	code := runDaemon(ctx, opts, th.hooks, fakeProcessEnv(nil), &stderr)

	// Assert
	if code != exitSuccess || stderr.Len() != 0 {
		t.Fatalf("runDaemon = %d with stderr %q, want %d and nothing said", code, stderr.String(), exitSuccess)
	}
}

// publishedIncumbent binds and advertises an incumbent on ROOT for the test's
// life, and answers its claim and its advertisement's bytes.
func publishedIncumbent(t *testing.T, root string) (daemonaddr.Claim, string) {
	t.Helper()
	incumbent, err := daemonaddr.Bind(filepath.Join(root, "daemon.addr"), 0)
	if err != nil {
		t.Fatalf("the incumbent could not bind: %v", err)
	}
	t.Cleanup(func() { incumbent.Close() })
	if err := incumbent.Publish(); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(root, "daemon.addr"))
	if err != nil {
		t.Fatalf("read the incumbent's daemon.addr: %v", err)
	}
	return incumbent, string(raw)
}

// requireAdvertisement fails unless ROOT's daemon.addr holds exactly WANT.
func requireAdvertisement(t *testing.T, root, want string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(root, "daemon.addr"))
	if err != nil {
		t.Fatalf("read daemon.addr: %v", err)
	}
	if string(raw) != want {
		t.Fatalf("daemon.addr = %q, want the incumbent's %q untouched", raw, want)
	}
}
