package wifiapp

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"zettel/logging/clock/clocktest"
	"zettel/logging/zettelhome"
)

type answer struct {
	out  string
	code int
	err  error
}

// fakeRunner answers one scripted pkill and records what it was asked to run.
type fakeRunner struct {
	t        *testing.T
	answer   answer
	outlives *clocktest.Fake
	ran      []string
}

func (f *fakeRunner) Run(ctx context.Context, dir string, argv []string) (string, int, error) {
	if dir != runDir {
		f.t.Errorf("Run dir = %q, want %q", dir, runDir)
	}
	f.ran = append(f.ran, strings.Join(argv, " "))
	if f.outlives != nil {
		f.outlives.Advance(PkillBound)
		<-ctx.Done()
		return "", 0, ctx.Err()
	}
	return f.answer.out, f.answer.code, f.answer.err
}

func newFakeClock(t *testing.T) *clocktest.Fake { return clocktest.NewFake(t, time.Unix(0, 0)) }

var testTools = Tools{Pkill: "/t/pkill", App: "/t/ZettelWifi.app"}

func TestStopAsks(t *testing.T) {
	const argv = `/t/pkill -f ^/t/ZettelWifi\.app/Contents/MacOS/zettel-wifi authorize( |$)`
	cases := []struct {
		name        string
		answer      answer
		wantStopped bool
		wantErr     string
	}{
		{name: "an ask that was waiting is stopped", answer: answer{code: 0}, wantStopped: true},
		{name: "no ask waiting stops nothing", answer: answer{code: 1}},
		{name: "a pkill that failed says how", answer: answer{out: "pkill: bad pattern\n", code: 2}, wantErr: "pkill exited 2: pkill: bad pattern"},
		{name: "a pkill that could not run says why", answer: answer{err: errors.New("no such file")}, wantErr: "pkill could not be run: no such file"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			r := &fakeRunner{t: t, answer: tc.answer}

			// Act
			stopped, err := StopAsks(context.Background(), newFakeClock(t), r, testTools)

			// Assert
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("StopAsks error = %v, want one saying %q", err, tc.wantErr)
				}
				return
			}
			if err != nil || stopped != tc.wantStopped {
				t.Fatalf("StopAsks = %v, %v, want %v", stopped, err, tc.wantStopped)
			}
			if len(r.ran) != 1 || r.ran[0] != argv {
				t.Fatalf("ran %q, want the one pkill %q", r.ran, argv)
			}
		})
	}
}

func TestStopNamesTheVerbAndTailItWasAsked(t *testing.T) {
	// Arrange
	const argv = `/t/pkill -f ^/t/ZettelWifi\.app/Contents/MacOS/zettel-wifi verb x$`
	r := &fakeRunner{t: t, answer: answer{code: 0}}

	// Act
	stopped, err := Stop(context.Background(), newFakeClock(t), r, testTools, "things", "verb", " x$")

	// Assert
	if err != nil || !stopped || len(r.ran) != 1 || r.ran[0] != argv {
		t.Fatalf("Stop = %v, %v, ran %q, want the one pkill %q", stopped, err, r.ran, argv)
	}
}

func TestAStopThatOutlivesItsBoundNamesWhatItStopped(t *testing.T) {
	// Arrange
	clk := newFakeClock(t)
	r := &fakeRunner{t: t, outlives: clk}

	// Act
	_, err := Stop(context.Background(), clk, r, testTools, "things", "verb", "$")

	// Assert
	if err == nil || !errors.Is(err, context.DeadlineExceeded) ||
		!strings.Contains(err.Error(), "pkill of the Wi-Fi helper's things did not end within 500ms (expected 200ms)") {
		t.Fatalf("Stop error = %v, want what it stopped, the bound and its measurement named", err)
	}
}

func TestFromEnv(t *testing.T) {
	home, err := zettelhome.From(func(string) string { return "" }, "darwin", "/home/owner")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name    string
		goos    string
		env     map[string]string
		want    Tools
		wantErr bool
	}{
		{name: "unset is the production layout under HOME", goos: "darwin", env: map[string]string{"HOME": "/home/owner"}, want: Tools{App: In(home), Pkill: DefaultPkill}},
		{name: "a tools dir resolves both from it", goos: "darwin", env: map[string]string{EnvToolsDir: "/fakes"}, want: Tools{App: "/fakes/ZettelWifi.app", Pkill: "/fakes/pkill"}},
		{name: "a relative tools dir is refused", goos: "darwin", env: map[string]string{EnvToolsDir: "fakes"}, wantErr: true},
		{name: "a HOME that is not absolute is refused", goos: "darwin", env: map[string]string{"HOME": "home/owner"}, wantErr: true},
		{name: "linux has no helper", goos: "linux", env: map[string]string{"HOME": "/home/owner"}},
		{name: "linux refuses a relative tools dir too", goos: "linux", env: map[string]string{EnvToolsDir: "fakes"}, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			getenv := func(k string) string { return tc.env[k] }

			// Act
			got, err := fromEnv(tc.goos, getenv)

			// Assert
			if (err != nil) != tc.wantErr || got != tc.want {
				t.Fatalf("fromEnv = (%+v, %v), want (%+v, error %v)", got, err, tc.want, tc.wantErr)
			}
		})
	}
}
