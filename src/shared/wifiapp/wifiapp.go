// Package wifiapp is what Zettel's Wi-Fi helper app is to every program that
// touches it: where it is installed, which tools stop it, and how a running
// helper is stopped. The persistent-wifi service launches it; the daemon's
// deploy installs it and stops the asks a rebuilt one replaced.
//
// It holds no more than that, so a change to the service never rebuilds the
// daemon and a change to the daemon never rebuilds the service.
package wifiapp

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"zettel/logging/clock"
	"zettel/logging/zettelhome"
)

// EnvToolsDir replaces the directory EVERY host tool is resolved from: each
// tool becomes `<dir>/<its base name>`. It is the test and operator knob, the
// sibling of ZETTEL_BROWSER_CMD; unset is the production layout.
const EnvToolsDir = "ZETTEL_PERSISTENT_WIFI_TOOLS_DIR"

// Name is the Wi-Fi helper app's bundle name, installed by the deploy
// (deploy.Live.WifiApp) and launched by the failover.
const Name = "ZettelWifi.app"

// Executable is the helper's executable inside its bundle
// (src/services/wifi/helper/Info.plist's CFBundleExecutable).
const Executable = "Contents/MacOS/zettel-wifi"

// VerbAuthorize is the helper's verb that asks macOS for its Location
// Services permission (src/services/wifi/helper/main.swift).
const VerbAuthorize = "authorize"

// DefaultPkill is the production pkill.
const DefaultPkill = "/usr/bin/pkill"

// In is where Zettel installs its Wi-Fi helper app in HOME
// (src/services/wifi/helper/build.sh's default).
func In(home zettelhome.Home) string {
	return home.Path(Name)
}

// Tools are what stopping a helper needs: the installed app and pkill.
type Tools struct {
	App   string
	Pkill string
}

// FromEnv resolves this host's Tools from getenv: the tools dir's, else the
// production layout. Linux has no helper, so it answers none.
func FromEnv(getenv func(string) string) (Tools, error) {
	return fromEnv(runtime.GOOS, getenv)
}

// fromEnv is FromEnv on the platform goos.
func fromEnv(goos string, getenv func(string) string) (Tools, error) {
	dir := getenv(EnvToolsDir)
	switch {
	case dir != "" && !filepath.IsAbs(dir):
		return Tools{}, fmt.Errorf("wifiapp: %s=%q is not an absolute path", EnvToolsDir, dir)
	case goos == "linux":
		return Tools{}, nil
	case dir != "":
		return Tools{App: filepath.Join(dir, Name), Pkill: filepath.Join(dir, filepath.Base(DefaultPkill))}, nil
	}
	home, err := zettelhome.From(getenv, goos, getenv("HOME"))
	if err != nil {
		return Tools{}, fmt.Errorf("wifiapp: the Wi-Fi helper app cannot be found: %w", err)
	}
	return Tools{App: In(home), Pkill: DefaultPkill}, nil
}

// Runner runs one host tool and answers its combined output and exit code. An
// error means the run could not be classified at all (the tool could not be
// spawned, the context ended); a tool that ran and failed is a non-zero code
// and a nil error. scriptrunner's Runner is the production one.
type Runner interface {
	Run(ctx context.Context, dir string, argv []string) (string, int, error)
}

// runDir is the directory pkill runs in. It reads none; it is named because
// the runner refuses an empty one.
const runDir = "/"

// Expected time and bound of the pkill, spawned the way the daemon spawns it.
// The live daemon deploys on the same host the merge queue's test gate runs
// on, so the healthy worst case is the one under that gate's load. Measured
// 2026-11-17 19:07 in the gate's full run of the selected suites (8 slots,
// 1146s of cpu in 180s): the deploy timed this stop of a one-line fake pkill
// at 200ms, and the daemon's 259 spawns of a fake git across that run's kept
// artifacts had a p99 of 78ms and a worst of 91ms. The expected time is the
// 200ms the gate measured, and the bound 2.5 times it. The earlier 140ms
// bound, measured 2026-11-16 at load average 4 to 6 (1500 pkills, worst
// 56ms), fired under that gate.
const (
	PkillExpected = 200 * time.Millisecond
	PkillBound    = 500 * time.Millisecond
)

// StopAsks stops every authorize ask of the helper app installed in TOOLS
// that is still running, and reports whether one was. The deploy calls it once
// it installed a rebuilt helper: an ask waits on the owner unbounded and holds
// the bundle's one Location Services client, so an ask of the build the install
// replaced (whose answer would go to the old signature) kept every scan of the
// installed build from hearing its standing (2026-11-16 02:53). The next scan
// asks again, from the installed helper. A scan is never stopped: it ends on
// its own within its own bound.
func StopAsks(ctx context.Context, clk clock.Source, r Runner, tools Tools) (bool, error) {
	return Stop(ctx, clk, r, tools, "asks", VerbAuthorize, "( |$)")
}

// Stop is THE ONE stop of Wi-Fi helper processes: `pkill -f` of the helper
// executable installed in TOOLS running VERB, the rest of its argv matching
// TAIL (a regexp), bounded by PkillBound on CLK. It reports whether one was
// running; WHAT names the processes in an error.
func Stop(ctx context.Context, clk clock.Source, r Runner, tools Tools, what, verb, tail string) (bool, error) {
	bounded, cancel := clk.WithTimeout(ctx, PkillBound)
	defer cancel()
	exe := filepath.Join(tools.App, Executable)
	pattern := "^" + regexp.QuoteMeta(exe) + " " + verb + tail
	out, code, err := r.Run(bounded, runDir, []string{tools.Pkill, "-f", pattern})
	switch {
	case bounded.Err() != nil:
		return false, fmt.Errorf("pkill of the Wi-Fi helper's %s did not end within %s (expected %s): %w", what, PkillBound, PkillExpected, bounded.Err())
	case err != nil:
		return false, fmt.Errorf("pkill could not be run: %w", err)
	case code == 0:
		return true, nil
	case code == 1:
		// pkill answers 1 when nothing matched: no such helper was running.
		return false, nil
	default:
		return false, fmt.Errorf("pkill exited %d: %s", code, strings.TrimSpace(out))
	}
}
