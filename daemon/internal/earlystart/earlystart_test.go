package earlystart

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"zettel/daemon/internal/daemonaddr"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/scriptrunner"
)

// write puts body in a file of a temporary directory and answers its path.
func write(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestReadAnswersWhatEmacsRecorded(t *testing.T) {
	// Arrange
	path := write(t, `{"program":"/b/zettel","command":["/bin/sh","-c","x","/b/zettel"],"stated":["ZETTEL_STATE_DIR=/s"],"looksFresh":["/bin/bash","/c/build.sh","--looks-fresh"]}`)

	// Act
	got, found, err := Read(path)

	// Assert
	if err != nil || !found {
		t.Fatalf("Read = %v, %v; want the record", found, err)
	}
	if got.Program != "/b/zettel" || !slices.Equal(got.Command, []string{"/bin/sh", "-c", "x", "/b/zettel"}) || !slices.Equal(got.Stated, []string{"ZETTEL_STATE_DIR=/s"}) || !slices.Equal(got.LooksFresh, []string{"/bin/bash", "/c/build.sh", "--looks-fresh"}) {
		t.Fatalf("Read = %+v", got)
	}
}

func TestReadOfNoRecordIsNoFailure(t *testing.T) {
	// Act
	_, found, err := Read(filepath.Join(t.TempDir(), "none"))

	// Assert
	if found || err != nil {
		t.Fatalf("Read = %v, %v; want no record and no failure", found, err)
	}
}

func TestReadRefusesARecordItCannotRun(t *testing.T) {
	const check = `"program":"/b/zettel","looksFresh":["/bin/bash"]`
	tests := []struct{ name, body, want string }{
		{"not JSON", `{`, "launch record"},
		{"no command", `{` + check + `}`, "command"},
		{"a relative command", `{"command":["zettel"],` + check + `}`, "command"},
		{"no program", `{"command":["/b/zettel"],"looksFresh":["/bin/bash"]}`, "program"},
		{"a relative program", `{"program":"zettel","command":["/b/zettel"],"looksFresh":["/bin/bash"]}`, "program"},
		{"no check", `{"program":"/b/zettel","command":["/b/zettel"]}`, "looksFresh"},
		{"a stated entry with no name", `{"command":["/b/zettel"],` + check + `,"stated":["=v"]}`, "NAME=VALUE"},
		{"a stated entry with no value", `{"command":["/b/zettel"],` + check + `,"stated":["NAME"]}`, "NAME=VALUE"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			_, found, err := Read(write(t, tc.body))

			// Assert
			if found || err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Read = %v, %v; want a refusal naming %q", found, err, tc.want)
			}
		})
	}
}

func TestReadSurfacesAnUnreadableRecord(t *testing.T) {
	// Act: a directory cannot be read as a file.
	_, found, err := Read(t.TempDir())

	// Assert
	if found || err == nil {
		t.Fatalf("Read = %v, %v; want the failure", found, err)
	}
}

func TestEnvironLaysTheEnvFileOverTheStartersAndEmacssOverBoth(t *testing.T) {
	// Arrange
	base := []string{"PATH=/usr/bin", "HOME=/h", "DOOMDIR=/base", "ZETTEL_STATE_DIR=/base"}
	file := map[string]string{"PATH": "/opt/bin:/usr/bin", "EMACSDIR": "/file", "EMPTY": ""}
	stated := []string{"ZETTEL_STATE_DIR=/stated", "MULTI_REPO_ROOT=/a=b"}

	// Act
	got := Environ(base, file, stated)

	// Assert
	want := []string{"EMPTY=", "HOME=/h", "MULTI_REPO_ROOT=/a=b", "PATH=/opt/bin:/usr/bin", "ZETTEL_STATE_DIR=/stated"}
	if !slices.Equal(got, want) {
		t.Fatalf("Environ = %v, want %v", got, want)
	}
}

// start is one early start over fakes: what each collaborator answers, and
// what became of it.
type start struct {
	claim, envFileErr, checkErr, becomeErr, programErr error
	envFile                                            string
	run                                                scriptrunner.Run
	// recorded is the program the record names, and "" the one that runs.
	recorded string

	checked    []string
	checkedEnv []string
	became     []string
	becameEnv  []string
	log        *dlog.TestLogger
}

func (s *start) begin(t *testing.T) error {
	t.Helper()
	s.log = dlog.NewTestLogger()
	own := write(t, "a daemon")
	if s.recorded == "" {
		s.recorded = own
	}
	return Start(context.Background(), Record{
		Program:    s.recorded,
		Command:    []string{"/bin/sh", "-c", "x", "/b/zettel"},
		Stated:     []string{"ZETTEL_STATE_DIR=/s"},
		LooksFresh: []string{"/bin/bash", "/c/build.sh", "--looks-fresh"},
	}, Deps{
		Program:    func() (string, error) { return own, s.programErr },
		ProbeClaim: func() error { return s.claim },
		EnvFile:    func() (string, error) { return s.envFile, s.envFileErr },
		Environ:    []string{"HOME=/h"},
		Check: func(_ context.Context, _ string, argv []string, opts scriptrunner.Options, _ func(string)) (scriptrunner.Run, error) {
			s.checked, s.checkedEnv = argv, opts.Env
			if opts.Timeout != CheckBound {
				return scriptrunner.Run{}, errors.New("the check has no bound")
			}
			return s.run, s.checkErr
		},
		Become: func(path string, command, env []string) error {
			if path != command[0] {
				return errors.New("the program is not the command's first word")
			}
			s.became, s.becameEnv = command, env
			return s.becomeErr
		},
		Log: s.log,
	})
}

const envFileText = `("PATH=/opt/bin")`

func TestStartBecomesTheRecordedDaemonUnderTheUsersEnvironment(t *testing.T) {
	// Arrange
	s := &start{envFile: write(t, envFileText)}

	// Act
	err := s.begin(t)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	env := []string{"HOME=/h", "PATH=/opt/bin", "ZETTEL_STATE_DIR=/s"}
	if !slices.Equal(s.became, []string{"/bin/sh", "-c", "x", "/b/zettel"}) || !slices.Equal(s.becameEnv, env) {
		t.Fatalf("became %v under %v", s.became, s.becameEnv)
	}
	if !slices.Equal(s.checked, []string{"/bin/bash", "/c/build.sh", "--looks-fresh"}) || !slices.Equal(s.checkedEnv, env) {
		t.Fatalf("checked %v under %v", s.checked, s.checkedEnv)
	}
	if _, ok := dlog.FindRecord(s.log.Records(), dlog.RecordQuery{Level: "info", Operation: opStart}); !ok {
		t.Fatalf("records = %+v, want the start recorded", s.log.Records())
	}
}

func TestStartStandsAside(t *testing.T) {
	tests := []struct {
		name  string
		start start
	}{
		{"for a daemon that holds the claim", start{claim: daemonaddr.ErrClaimed, envFile: write(t, envFileText)}},
		{"with no env file recorded", start{}},
		{"for another checkout's daemon", start{recorded: write(t, "a daemon"), envFile: write(t, envFileText)}},
		{"for a daemon whose checkout is gone", start{recorded: "/no/such/zettel", envFile: write(t, envFileText)}},
		{"for a build that is owed", start{envFile: write(t, envFileText), run: scriptrunner.Run{ExitCode: 1, Output: "daemon: worth a build"}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			s := tc.start

			// Act
			err := s.begin(t)

			// Assert
			if err != nil || s.became != nil {
				t.Fatalf("Start = %v, became %v; want it to stand aside", err, s.became)
			}
			if got := s.log.Records(); len(got) != 1 || got[0].Level != "info" || got[0].Operation != opStart {
				t.Fatalf("records = %+v, want one that says why", got)
			}
		})
	}
}

func TestStartRecordsAFailureOnceAndAnswersIt(t *testing.T) {
	cause := errors.New("the cause")
	tests := []struct {
		name   string
		start  start
		became bool
	}{
		{"no name for its own program", start{programErr: cause}, false},
		{"a recorded program it cannot look at", start{recorded: filepath.Join(write(t, "a file"), "zettel")}, false},
		{"an undecided claim", start{claim: cause}, false},
		{"an unreadable record of the env file", start{envFileErr: cause}, false},
		{"an env file that is gone", start{envFile: "/no/such/env"}, false},
		{"an env file that is not one", start{envFile: write(t, "nonsense")}, false},
		{"a check that could not run", start{envFile: write(t, envFileText), checkErr: cause}, false},
		{"a check that ran past its bound", start{envFile: write(t, envFileText), run: scriptrunner.Run{TimedOut: true, ExitCode: -1}}, false},
		{"a check that failed", start{envFile: write(t, envFileText), run: scriptrunner.Run{ExitCode: 2}}, false},
		{"a daemon that could not be run", start{envFile: write(t, envFileText), becomeErr: cause}, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			s := tc.start

			// Act
			err := s.begin(t)

			// Assert
			if err == nil || (s.became != nil) != tc.became {
				t.Fatalf("Start = %v, became %v", err, s.became)
			}
			failures := 0
			for _, r := range s.log.Records() {
				if r.Level == "error" {
					failures++
					if r.Context["step"] == "" || r.Context["error"] == "" {
						t.Fatalf("record = %+v, want the step and the cause", r)
					}
				}
			}
			if failures != 1 {
				t.Fatalf("records = %+v, want one error", s.log.Records())
			}
		})
	}
}
