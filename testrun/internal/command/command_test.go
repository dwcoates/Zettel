package command

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"zettel/logging/clock"
	"zettel/logging/clock/clocktest"
	"zettel/testrun/internal/scripttest"
)

// The commands are this test binary re-executed in a helper mode, so no
// external program runs.
const helperEnv = "TESTRUN_COMMAND_HELPER"

func TestMain(m *testing.M) {
	switch os.Getenv(helperEnv) {
	case "":
		os.Exit(m.Run())
	case "pass":
		os.Stdout.WriteString("listed\n")
		os.Exit(0)
	case "fail":
		os.Stdout.WriteString("partial\n")
		os.Stderr.WriteString("the reason it failed\n")
		os.Exit(4)
	}
	os.Exit(2)
}

func helper(mode string) *exec.Cmd {
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), helperEnv+"="+mode)
	cmd.Dir = os.TempDir()
	return cmd
}

// ample is a Limit no healthy helper nears.
var ample = Limit{Expected: 20 * time.Second, Bound: 50 * time.Second}

// hangs answers the clock a hanging shell command's bound is counted on, and
// the script of one that hangs after BEFORE: its bound, ample's, passes once
// it does.
func hangs(t *testing.T, before string) (*clocktest.Fake, []string) {
	t.Helper()
	clk := clocktest.NewFake(t, time.Unix(0, 0))
	return clk, []string{"-c", before + scripttest.Hangs(t, func() { clk.Advance(ample.Bound) })}
}

// helperCall is the Call of this test binary playing mode.
func helperCall(mode string) Call {
	cmd := helper(mode)
	return Call{What: "list the things", Limit: ample, Dir: cmd.Dir, Env: cmd.Env, Name: cmd.Path}
}

func TestOutputAndCombined(t *testing.T) {
	tests := []struct {
		name    string
		run     func(Call) ([]byte, error)
		call    func(t *testing.T) Call
		want    string
		wantErr []string
	}{
		{name: "stdout of a passing command", run: Output, call: func(*testing.T) Call { return helperCall("pass") }, want: "listed\n"},
		{name: "both streams of a passing command", run: Combined, call: func(*testing.T) Call { return helperCall("pass") }, want: "listed\n"},
		{
			name: "a command reads its standard input",
			run:  Output,
			call: func(*testing.T) Call {
				return Call{What: "echo the things", Limit: ample, Name: "/bin/cat", Stdin: []byte("a\x00b")}
			},
			want: "a\x00b",
		},
		{
			name: "an exit status that is an answer is no failure",
			run:  Output,
			call: func(*testing.T) Call {
				return Call{What: "match the things", Limit: ample, Name: "/bin/sh", Args: []string{"-c", "echo none; exit 1"}, Answers: []int{1}}
			},
			want: "none\n",
		},
		{
			name: "any other exit status still is",
			run:  Output,
			call: func(*testing.T) Call {
				return Call{What: "match the things", Limit: ample, Name: "/bin/sh", Args: []string{"-c", "exit 2"}, Answers: []int{1}}
			},
			wantErr: []string{"match the things", "exit status 2"},
		},
		{
			name:    "a failing command names its operation, itself, its directory, its status and its stderr",
			run:     Output,
			call:    func(*testing.T) Call { return helperCall("fail") },
			wantErr: []string{"list the things", os.Args[0], "(in " + os.TempDir() + ")", "exit status 4", "the reason it failed"},
		},
		{
			name:    "a failing command's combined output carries both streams",
			run:     Combined,
			call:    func(*testing.T) Call { return helperCall("fail") },
			wantErr: []string{"partial\n", "the reason it failed"},
		},
		{
			name: "a missing program is an error naming it",
			run:  Output,
			call: func(t *testing.T) Call {
				return Call{What: "list the things", Limit: ample, Name: filepath.Join(t.TempDir(), "absent")}
			},
			wantErr: []string{"absent"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			out, err := tt.run(tt.call(t))

			// Assert
			if tt.wantErr != nil {
				if err == nil || out != nil {
					t.Fatalf("= %q, %v; want an error and no output", out, err)
				}
				for _, w := range tt.wantErr {
					if !strings.Contains(err.Error(), w) {
						t.Errorf("err = %v, want it to mention %q", err, w)
					}
				}
				return
			}
			if err != nil || string(out) != tt.want {
				t.Fatalf("= %q, %v; want %q", out, err, tt.want)
			}
		})
	}
}

func TestACommandStillRunningAtItsBoundIsKilled(t *testing.T) {
	tests := []struct {
		name    string
		run     func(clock.Source, Call) ([]byte, error)
		what    string
		before  string
		wantErr []string
	}{
		{
			name: "and names the operation, the bound, the expected time and what it printed", run: output,
			what: "list the things", before: "echo printed >&2; ",
			wantErr: []string{"list the things did not answer within 50s", "it is expected within 20s", "/bin/sh -c", "printed\n"},
		},
		{name: "when its streams are read as one", run: combined, what: "make it ready", wantErr: []string{"make it ready did not answer within 50s"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			clk, args := hangs(t, tt.before)

			// Act
			out, err := tt.run(clk, Call{What: tt.what, Limit: ample, Name: "/bin/sh", Args: args})

			// Assert
			if err == nil || out != nil {
				t.Fatalf("= %q, %v; want an error and no output", out, err)
			}
			for _, w := range tt.wantErr {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("err = %v, want it to mention %q", err, w)
				}
			}
		})
	}
}

func TestOutputsTimeoutIsAnUnanswered(t *testing.T) {
	// Arrange
	clk, args := hangs(t, "")

	// Act
	_, err := output(clk, Call{What: "list the things", Limit: ample, Name: "/bin/sh", Args: args})

	// Assert
	var u *Unanswered
	if !errors.As(err, &u) || u.Bound != ample.Bound || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want an *Unanswered at %s", err, ample.Bound)
	}
}

func TestACutCallIsKilledAndSaysWhatCutIt(t *testing.T) {
	stopped := errors.New("the run was stopped")
	tests := []struct {
		name string
		// began waits for the command's own word that it runs, before the cut.
		began bool
	}{
		{name: "while the command runs", began: true},
		{name: "before the command starts"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: a command that says it runs, then never ends.
			fifo := filepath.Join(t.TempDir(), "began")
			if err := syscall.Mkfifo(fifo, 0o600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancelCause(context.Background())
			defer cancel(nil)
			call := Call{What: "make it ready", Limit: ample, Ctx: ctx, Name: "/bin/sh", Args: []string{"-c", "echo printed; echo began > \"$0\"; exec /bin/sleep 300", fifo}}
			ended := make(chan error, 1)

			// Act
			if !tt.began {
				cancel(stopped)
			}
			go func() {
				_, err := Combined(call)
				ended <- err
			}()
			if tt.began {
				if _, err := os.ReadFile(fifo); err != nil {
					t.Fatal(err)
				}
				cancel(stopped)
			}
			err := <-ended

			// Assert
			if !errors.Is(err, stopped) || !strings.Contains(err.Error(), "make it ready was cut before it ended") {
				t.Fatalf("err = %v, want the cut and its cause", err)
			}
			if tt.began && !strings.Contains(err.Error(), "printed") {
				t.Fatalf("err = %v, want what the command had printed", err)
			}
		})
	}
}

func TestOutputRefusesACallWithoutItsLimit(t *testing.T) {
	tests := []struct {
		name string
		call Call
	}{
		{name: "no operation", call: Call{Limit: ample, Name: "/usr/bin/true"}},
		{name: "no limit", call: Call{What: "x", Name: "/usr/bin/true"}},
		{name: "a bound under twice the expected time", call: Call{What: "x", Limit: Limit{Expected: time.Second, Bound: time.Second}, Name: "/usr/bin/true"}},
		{name: "a bound over three times the expected time", call: Call{What: "x", Limit: Limit{Expected: time.Second, Bound: 4 * time.Second}, Name: "/usr/bin/true"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act / Assert
			defer func() {
				if recover() == nil {
					t.Fatal("Output ran a call with no sound bound")
				}
			}()
			Output(tt.call)
		})
	}
}

func TestVerdict(t *testing.T) {
	tests := []struct {
		name           string
		cmd            func(t *testing.T) *exec.Cmd
		wantStdout     string
		wantStderr     string
		wantExitedZero bool
		wantErr        string
	}{
		{name: "a passing command exited zero", cmd: func(*testing.T) *exec.Cmd { return helper("pass") }, wantStdout: "listed\n", wantExitedZero: true},
		{name: "a failing command is an answer, with both outputs", cmd: func(*testing.T) *exec.Cmd { return helper("fail") }, wantStdout: "partial\n", wantStderr: "the reason it failed\n"},
		{name: "a missing program is an error naming it", cmd: func(t *testing.T) *exec.Cmd { return exec.Command(filepath.Join(t.TempDir(), "absent")) }, wantErr: "absent"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			stdout, stderr, exitedZero, err := Verdict(tt.cmd(t))

			// Assert
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) || stdout != nil || stderr != nil {
					t.Fatalf("Verdict = %q, %q, %v; want an error naming %q", stdout, stderr, err, tt.wantErr)
				}
				return
			}
			if err != nil || string(stdout) != tt.wantStdout || string(stderr) != tt.wantStderr || exitedZero != tt.wantExitedZero {
				t.Fatalf("Verdict = %q, %q, %v, %v; want %q, %q, %v", stdout, stderr, exitedZero, err, tt.wantStdout, tt.wantStderr, tt.wantExitedZero)
			}
		})
	}
}

func TestVerdictRefusesACommandWhoseOutputIsTaken(t *testing.T) {
	// Arrange
	cmd := helper("pass")
	cmd.Stdout = os.Stdout

	// Act / Assert
	defer func() {
		if recover() == nil {
			t.Fatal("Verdict ran a command whose stdout it could not capture")
		}
	}()
	Verdict(cmd)
}
