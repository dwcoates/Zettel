package harness

import (
	"bufio"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"zettel/shared/tempdirs/tempdirstest"

	"zettel/daemon/internal/audiooutput"
	"zettel/logging/zettelhome"
)

// runRecorder runs the fake with args and answers its exit status.
func runRecorder(t *testing.T, r *Recorder, args ...string) int {
	t.Helper()
	err := exec.Command(r.Path, args...).Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &exit):
		return exit.ExitCode()
	default:
		t.Fatalf("run %s: %v", r.Path, err)
		return -1
	}
}

func TestInvocationsExceptSetsTheNamedVerbsAside(t *testing.T) {
	// Arrange
	r := NewRecorderExecutable(t, t.TempDir(), "launchctl")
	runRecorder(t, r, "print", "gui/501/a")
	runRecorder(t, r, "kickstart", "-k", "gui/501/a")
	runRecorder(t, r, "print", "gui/501/b")

	// Act
	got := r.InvocationsExcept("print")

	// Assert
	if len(got) != 1 || got[0].Argv[0] != "kickstart" {
		t.Fatalf("invocations = %+v, want only the kickstart", got)
	}
}

func TestRecorderRecordsEveryArgumentVerbatim(t *testing.T) {
	cases := []struct {
		name string
		arg  string
	}{
		{"a double quote", `say "hi"`},
		{"a backslash", `C:\path\to`},
		{"a backslash before a quote", `end\"`},
		{"spaces", "print gui/501/com.example"},
		{"an empty argument", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// Arrange
			r := NewRecorderExecutable(t, t.TempDir(), "launchctl")

			// Act
			runRecorder(t, r, "print", c.arg)

			// Assert
			got := r.Invocations()
			if len(got) != 1 || len(got[0].Argv) != 2 || got[0].Argv[1] != c.arg {
				t.Fatalf("recorded %+v, want one invocation whose second argument is %q", got, c.arg)
			}
		})
	}
}

func TestWriteExecutableWritesAnExecutable(t *testing.T) {
	// Arrange
	path := filepath.Join(t.TempDir(), "bin", "hook.sh")

	// Act
	writeExecutable(t, path, "#!/bin/sh\n")

	// Assert
	info, err := os.Stat(path)
	if err != nil || info.Mode()&0o111 == 0 {
		t.Fatalf("stat = %v, %v; want an executable", info, err)
	}
}

// readStateLine reads one line a stateSocket wrote. The read is bounded by
// the test binary's own deadline, set on the connection when it is dialed.
func readStateLine(t *testing.T, r *bufio.Reader) string {
	t.Helper()
	line, err := r.ReadString('\n')
	if err != nil {
		t.Fatalf("read a state line: %v", err)
	}
	return strings.TrimSpace(line)
}

func TestStateSocketWritesEachConnectionTheStateThenEveryChange(t *testing.T) {
	// Arrange: two daemons connect, a handover's predecessor and successor.
	dir := tempdirstest.ShortDir(t, "hss")
	s := newStateSocket(t, dir, "shade", "light")
	var readers []*bufio.Reader
	for range 2 {
		conn, err := net.Dial("unix", s.Path)
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		if deadline, ok := t.Deadline(); ok {
			_ = conn.SetReadDeadline(deadline)
		}
		r := bufio.NewReader(conn)
		if got := readStateLine(t, r); got != "light" {
			t.Fatalf("first line = %q, want the standing state light", got)
		}
		readers = append(readers, r)
	}

	// Act
	s.set("dark")

	// Assert: each connection hears the change on its own stream.
	for i, r := range readers {
		if got := readStateLine(t, r); got != "dark" {
			t.Fatalf("connection %d heard %q, want dark", i, got)
		}
	}
}

func TestFakeLidIsAStateSocketNamedLidStartingOpen(t *testing.T) {
	// Arrange
	dir := tempdirstest.ShortDir(t, "hsl")

	// Act
	l := NewFakeLid(t, dir)

	// Assert
	if l.Path != filepath.Join(dir, "lid") || l.state != "open" {
		t.Fatalf("lid socket %s in state %q, want %s open", l.Path, l.state, filepath.Join(dir, "lid"))
	}
}

func TestLinkPromptsStagesEveryShippedPrompt(t *testing.T) {
	// Arrange
	src := filepath.Join(RepoRoot(t), "harness", "prompts")
	want, err := os.ReadDir(src)
	if err != nil {
		t.Fatalf("read %s: %v", src, err)
	}

	// Act
	dst := LinkPrompts(t, filepath.Join(t.TempDir(), "prompts"))

	// Assert
	for _, e := range want {
		if e.IsDir() {
			continue
		}
		shipped, _ := os.ReadFile(filepath.Join(src, e.Name()))
		staged, err := os.ReadFile(filepath.Join(dst, e.Name()))
		if err != nil || string(staged) != string(shipped) {
			t.Fatalf("staged %s = (%d bytes, %v), want the shipped %d bytes", e.Name(), len(staged), err, len(shipped))
		}
	}
}

func TestLinkPromptsRefusesEveryChangeThroughTheLink(t *testing.T) {
	cases := []struct {
		name   string
		change func(dir, prompt string) error
	}{
		{name: "a write into a prompt", change: func(_, prompt string) error { return os.WriteFile(prompt, []byte("changed"), 0o644) }},
		{name: "a prompt removed", change: func(_, prompt string) error { return os.Remove(prompt) }},
		{name: "a prompt made", change: func(dir, _ string) error { return os.WriteFile(filepath.Join(dir, "new.md"), nil, 0o644) }},
		{name: "a prompt renamed over", change: func(dir, prompt string) error { return os.Rename(prompt, filepath.Join(dir, "new.md")) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			dst := LinkPrompts(t, filepath.Join(t.TempDir(), "prompts"))
			entries, _ := os.ReadDir(dst)

			// Act
			err := tc.change(dst, filepath.Join(dst, entries[0].Name()))

			// Assert: the change would have been every daemon's at once.
			if !errors.Is(err, os.ErrPermission) {
				t.Fatalf("the change = %v, want it refused", err)
			}
		})
	}
}

// Removing a linked prompts directory, as a test of its loss does, removes the
// link alone.
func TestRemovingLinkedPromptsLeavesTheSharedCopy(t *testing.T) {
	// Arrange
	mine := LinkPrompts(t, filepath.Join(t.TempDir(), "mine"))
	theirs := LinkPrompts(t, filepath.Join(t.TempDir(), "theirs"))
	before, _ := os.ReadDir(theirs)

	// Act
	err := os.RemoveAll(mine)

	// Assert
	after, _ := os.ReadDir(theirs)
	if err != nil || len(before) == 0 || len(after) != len(before) {
		t.Fatalf("RemoveAll = %v, leaving %d of %d shared prompts", err, len(after), len(before))
	}
	if _, err := os.Lstat(mine); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Lstat of the removed directory = %v, want it gone", err)
	}
}

func TestFakeSpeechProgramsSpeakNothingAndReadNoPrivateDevice(t *testing.T) {
	cases := []struct {
		name       string
		fake       func(t testing.TB, dir string) *Recorder
		args       []string
		wantStdout string
	}{
		{name: "the audio-output reader prints the built-in speakers", fake: NewFakeAudioOutput, args: []string{"audio-output"}, wantStdout: FakeAudioOutput},
		{name: "the bluetooth reader prints no device", fake: NewFakeBluetooth, args: []string{"SPBluetoothDataType", "-json"}, wantStdout: FakeBluetoothReport},
		{name: "say prints nothing", fake: NewFakeSay, args: []string{"--", "hello"}, wantStdout: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			r := tc.fake(t, t.TempDir())

			// Act
			out, err := exec.Command(r.Path, tc.args...).Output()

			// Assert
			if err != nil || string(out) != tc.wantStdout {
				t.Fatalf("ran %s: %q, %v, want %q", r.Path, out, err, tc.wantStdout)
			}
		})
	}
}

// TestFakeAudioOutputIsADeviceTheDaemonReads pins that the fake prints the
// one shape the daemon's verb prints, and that it names no private
// listening device.
func TestFakeAudioOutputIsADeviceTheDaemonReads(t *testing.T) {
	// Act
	device, err := audiooutput.Decode(FakeAudioOutput)

	// Assert
	if err != nil {
		t.Fatalf("Decode(FakeAudioOutput): %v", err)
	}
	if device.Transport != audiooutput.TransportBuiltIn || device.DataSource != audiooutput.DataSourceInternalSpeakers {
		t.Fatalf("FakeAudioOutput = %+v, want the built-in speakers", device)
	}
}

// TestFakeHostToolsReadBackWhatWasWrittenWithNoHelperProgram runs the tools
// that keep state with an empty PATH, so one that starts a helper program
// (`dirname`, `cat`) fails here.
func TestFakeHostToolsReadBackWhatWasWrittenWithNoHelperProgram(t *testing.T) {
	settings := func(sleepDisabled, mode string) string {
		return "System-wide power settings:\n SleepDisabled\t\t" + sleepDisabled +
			"\nCurrently in use:\n standby 1\n powermode            " + mode + "\n"
	}
	cases := []struct {
		name  string
		tool  string
		write []string
		read  []string
		want  string
	}{
		{name: "pmset before anything is written", tool: "pmset", read: []string{"-g"}, want: settings("0", FakeEnergyMode)},
		{name: "pmset after disablesleep", tool: "pmset", write: []string{"-a", "disablesleep", "1"}, read: []string{"-g"}, want: settings("1", FakeEnergyMode)},
		{name: "pmset after powermode", tool: "pmset", write: []string{"-a", "powermode", "1"}, read: []string{"-g"}, want: settings("0", "1")},
		{name: "mac-brightness before anything is written", tool: "mac-brightness", want: FakeBrightness + "\n"},
		{name: "mac-brightness after a level is set", tool: "mac-brightness", write: []string{"0.25"}, want: "0.25\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			tool := filepath.Join(t.TempDir(), tc.tool)
			writeExecutable(t, tool, fakeHostTools[tc.tool])
			run := func(args ...string) string {
				t.Helper()
				cmd := exec.Command(tool, args...)
				cmd.Env = []string{"PATH="}
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("%s %v = %v:\n%s", tc.tool, args, err, out)
				}
				return string(out)
			}
			if tc.write != nil {
				run(tc.write...)
			}

			// Act
			got := run(tc.read...)

			// Assert
			if got != tc.want {
				t.Fatalf("%s %v = %q, want %q", tc.tool, tc.read, got, tc.want)
			}
		})
	}
}

func TestFakeRequirementsScriptAnswersEachVerbADeployRuns(t *testing.T) {
	const label = "com.example.svc"
	cases := []struct {
		name       string
		verb       string
		standing   string
		wantCode   int
		wantExists bool
		wantBody   string
		// home is "default" for the platform's own home, else a named one.
		home string
	}{
		{name: "define-service writes a missing definition of the platform's own home", verb: "define-service", home: "default", wantExists: true},
		{name: "define-service writes a missing definition", verb: "define-service", wantExists: true},
		{name: "ensure-service writes a missing definition", verb: "ensure-service", wantExists: true},
		{name: "ensure-service never changes a definition that stands", verb: "ensure-service", standing: "<plist>standing</plist>", wantExists: true, wantBody: "<plist>standing</plist>"},
		{name: "ensure-holder writes nothing", verb: "ensure-holder"},
		{name: "an unknown verb is refused", verb: "install", wantCode: 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			dir := t.TempDir()
			services := filepath.Join(dir, "services")
			script := NewFakeRequirementsScript(t, filepath.Join(dir, "bin"))
			home, installed := "/z", label+zettelhome.At("/z").LabelSuffix()
			if tc.home == "default" {
				home, installed = "", label
			}
			definition := filepath.Join(services, installed+".plist")
			if runtime.GOOS == "linux" {
				definition = filepath.Join(services, installed+".service")
			}
			if tc.standing != "" {
				writeFile(t, definition, tc.standing)
			}
			cmd := exec.Command(script, tc.verb, label)
			cmd.Env = append(os.Environ(), "ZETTEL_HOME="+home, "ZETTEL_LAUNCH_AGENTS_DIR="+services, "ZETTEL_SYSTEMD_USER_DIR="+services)

			// Act
			out, err := cmd.CombinedOutput()

			// Assert
			code := 0
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				code = exit.ExitCode()
			} else if err != nil {
				t.Fatalf("run the fake requirements script: %v", err)
			}
			if code != tc.wantCode {
				t.Fatalf("%s exited %d (%s), want %d", tc.verb, code, out, tc.wantCode)
			}
			body, err := os.ReadFile(definition)
			if exists := err == nil; exists != tc.wantExists {
				t.Fatalf("definition exists = %v (%v), want %v", exists, err, tc.wantExists)
			}
			if tc.wantExists && string(body) != tc.wantBody {
				t.Fatalf("definition = %q, want %q", body, tc.wantBody)
			}
		})
	}
}
