package handovercheck

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"zettel/daemon/internal/childproc"
	"zettel/logging/clock/clocktest"
)

// The test binary stands in for every program the check runs (git, go and
// both builds' probes): run with helperEnv set, TestMain acts out the
// program its arguments name, as the scenario in scenarioEnv says, and exits.
// No real git or go runs.
const (
	helperEnv   = "HANDOVERCHECK_HELPER"
	scenarioEnv = "HANDOVERCHECK_SCENARIO"
	// hanging is what a build that never ends says once it runs.
	hanging = "the build hangs"
)

// TestMain acts out a program when run as one, and runs the tests
// otherwise. A run whose first argument is no test flag was started as a
// program: without helperEnv it would run every test again, each of which
// starts more programs, so it refuses instead (2026-12-05: a build that
// dropped the commander's environment forked about 7,000 test binaries).
func TestMain(m *testing.M) {
	asProgram := len(os.Args) > 1 && !strings.HasPrefix(os.Args[1], "-test.")
	switch {
	case os.Getenv(helperEnv) == "1":
		os.Exit(actOut(os.Getenv(scenarioEnv), os.Args[1:]))
	case asProgram:
		fmt.Fprintf(os.Stderr, "handovercheck test binary started as the program %q without %s; refusing to run the tests again\n", os.Args[1], helperEnv)
		os.Exit(97)
	}
	os.Exit(m.Run())
}

// actOut plays the program ARGS[0] in SCENARIO and answers its exit code.
func actOut(scenario string, args []string) int {
	program, args := filepath.Base(args[0]), args[1:]
	fail := func(step string) bool { return scenario == step }
	switch program {
	case "git":
		switch args[0] {
		case "cat-file":
			if fail("no probe") {
				return 128
			}
		case "show":
			version := "go 1.24.0\n\n"
			if fail("no go version") {
				version = ""
			}
			fmt.Print("module zettel/daemon\n\n" + version + "replace zettel/proto => ../proto/gen/go\nreplace example.com/x => example.com/y v1.0.0\n")
		case "archive":
			if fail("archive") {
				fmt.Fprintln(os.Stderr, "fatal: not a tree")
				return 128
			}
			tw := tar.NewWriter(os.Stdout)
			name := "daemon/go.mod"
			if fail("archive escapes") {
				name = "../outside"
			}
			if fail("workspace") {
				name = "go.work/taken"
			}
			tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: 2, Typeflag: tar.TypeReg})
			tw.Write([]byte("x\n"))
			tw.Close()
		}
	case "go":
		out := args[slices.Index(args, "-o")+1]
		if temp := os.Getenv("GOTMPDIR"); temp != filepath.Join(filepath.Dir(out), "gotmp") {
			fmt.Fprintf(os.Stderr, "the build's temporary directory is %q, outside the check's own\n", temp)
			return 1
		} else if _, err := os.Stat(temp); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		dir, _ := os.Getwd()
		tip := strings.Contains(dir, string(filepath.Separator)+"tip"+string(filepath.Separator))
		// Both sides build in the workspace of the checkout they stand in.
		work, _ := filepath.EvalSymlinks(filepath.Dir(os.Getenv("GOWORK")))
		if os.Getenv("GOMAXPROCS") != "2" || os.Getenv("GODEBUG") != "goindex=0" || filepath.Join(work, "daemon") != dir {
			fmt.Fprintln(os.Stderr, "the build ran without its pinned environment")
			return 1
		}
		if tip {
			said, _ := os.ReadFile(os.Getenv("GOWORK"))
			if string(said) != "go 1.24.0\nuse ./daemon\nuse ./proto/gen/go\n" {
				fmt.Fprintf(os.Stderr, "the tip's workspace says %q\n", said)
				return 1
			}
		}
		if (tip && fail("tip build")) || (!tip && fail("branch build")) {
			fmt.Fprintln(os.Stderr, "undefined: wsm.SeedCorpus")
			return 1
		}
		if fail("hang with a compiler") {
			// The compiler reads a pipe it holds both ends of, so nothing but
			// a kill ends it. The test's pipe, descriptor 3, says it runs, and
			// closes once this process and the compiler are both gone.
			alive := os.NewFile(3, "alive")
			r, w, err := os.Pipe()
			if err != nil {
				return 1
			}
			compiler := exec.Command("/bin/cat")
			compiler.Stdin, compiler.ExtraFiles = r, []*os.File{alive, w}
			if err := compiler.Start(); err != nil {
				return 1
			}
			alive.Write([]byte("x"))
		}
		if fail("hang saying so") {
			os.NewFile(3, "alive").Write([]byte("x"))
		}
		if fail("hang") || fail("hang saying so") || fail("hang with a compiler") {
			// A build that never ends: blocked on a signal nobody sends,
			// until the check's bound kills it.
			never := make(chan os.Signal, 1)
			signal.Notify(never, syscall.SIGUSR1)
			fmt.Fprintln(os.Stderr, hanging)
			<-never
		}
		os.WriteFile(out, nil, 0o755)
	case "tip-probe":
		if fail("seed") {
			fmt.Fprintln(os.Stderr, "write a held prompt: no such table")
			return 1
		}
		fmt.Println("ready 245")
		if _, err := bufio.NewReader(os.Stdin).ReadString('\n'); err != nil {
			return 1
		}
		if fail("incumbent") {
			fmt.Fprintln(os.Stderr, "wsm: read ListWorkspaces: a workspace leads at most one space")
			return 1
		}
	case "branch-probe":
		switch args[0] {
		case "join":
			if args[2] != "245" {
				return 2
			}
			if fail("breaking") {
				fmt.Println("breaking: the steps from layout 245 to 246 include a breaking step")
				return probeExitBreaking
			}
			if fail("join") {
				fmt.Fprintln(os.Stderr, "migrate step 246: no such column")
				return 1
			}
		case "successor":
			if fail("successor") {
				fmt.Fprintln(os.Stderr, "wsm: read Sessions: unknown terminal")
				return 1
			}
		}
	}
	return 0
}

// helperCommander runs every program as the test binary acting it out in
// SCENARIO.
func helperCommander(scenario string) Commander {
	return func(ctx context.Context, dir, name string, args ...string) *exec.Cmd {
		cmd := exec.CommandContext(ctx, os.Args[0], append([]string{name}, args...)...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), helperEnv+"=1", scenarioEnv+"="+scenario)
		return cmd
	}
}

func request(t *testing.T) (Request, *bytes.Buffer) {
	t.Helper()
	log := &bytes.Buffer{}
	repo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, "daemon"), 0o755); err != nil {
		t.Fatal(err)
	}
	return Request{Repo: repo, Tip: "0123456789abcdef", WorkDir: t.TempDir(), Log: log}, log
}

func TestCheckVerdicts(t *testing.T) {
	tests := []struct {
		scenario string
		want     Verdict
		// wantIn is text the verdict's one set field must hold.
		wantIn string
	}{
		{scenario: "pass", want: Verdict{}},
		{scenario: "no probe", wantIn: "carries no state probe"},
		{scenario: "breaking", wantIn: "include a breaking step"},
		{scenario: "branch build", wantIn: "the branch's state probe does not build"},
		{scenario: "seed", wantIn: "could not seed the tip's corpus"},
		{scenario: "join", wantIn: "the branch could not join the tip's file (its additive steps from layout 245)"},
		{scenario: "incumbent", wantIn: "a workspace leads at most one space"},
		{scenario: "successor", wantIn: "the branch could not read what the tip's incumbent wrote"},
	}
	for _, tc := range tests {
		t.Run(tc.scenario, func(t *testing.T) {
			// Arrange
			req, _ := request(t)

			// Act
			v, err := New(helperCommander(tc.scenario), time.Minute).Check(context.Background(), req)

			// Assert
			if err != nil {
				t.Fatalf("Check: %v", err)
			}
			got := v.Skipped + v.Exempt + v.Failed
			if tc.wantIn == "" && v != tc.want {
				t.Fatalf("verdict = %+v, want a pass", v)
			}
			if !strings.Contains(got, tc.wantIn) {
				t.Fatalf("verdict = %+v, want it to hold %q", v, tc.wantIn)
			}
		})
	}
}

func TestEachVerdictSetsItsOwnField(t *testing.T) {
	tests := []struct {
		scenario string
		field    func(Verdict) string
	}{
		{scenario: "no probe", field: func(v Verdict) string { return v.Skipped }},
		{scenario: "breaking", field: func(v Verdict) string { return v.Exempt }},
		{scenario: "incumbent", field: func(v Verdict) string { return v.Failed }},
	}
	for _, tc := range tests {
		t.Run(tc.scenario, func(t *testing.T) {
			// Arrange
			req, _ := request(t)

			// Act
			v, err := New(helperCommander(tc.scenario), time.Minute).Check(context.Background(), req)

			// Assert
			if err != nil || tc.field(v) == "" || len(v.Skipped)+len(v.Exempt)+len(v.Failed) != len(tc.field(v)) {
				t.Fatalf("verdict = %+v, %v; want only its own field set", v, err)
			}
		})
	}
}

func TestCheckErrorsTheBranchCannotRepair(t *testing.T) {
	tests := []struct {
		scenario string
		want     string
	}{
		{scenario: "archive", want: "archive the tip"},
		{scenario: "archive escapes", want: "lands outside"},
		{scenario: "workspace", want: "write the tip's workspace"},
		{scenario: "no go version", want: "the tip's daemon go.mod names no Go version"},
		{scenario: "tip build", want: "build the tip's state probe"},
	}
	for _, tc := range tests {
		t.Run(tc.scenario, func(t *testing.T) {
			// Arrange
			req, _ := request(t)

			// Act
			v, err := New(helperCommander(tc.scenario), time.Minute).Check(context.Background(), req)

			// Assert
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Check = %+v, %v; want the error %q", v, err, tc.want)
			}
		})
	}
}

// writes is a writer that hands each write to a function.
type writes func(p []byte)

func (w writes) Write(p []byte) (int, error) { w(p); return len(p), nil }

// hungPastItsBound is a checker whose build never ends and whose bound passes
// once that build says it runs, and the request it checks.
func hungPastItsBound(t *testing.T) (*Checker, Request) {
	t.Helper()
	req, _ := request(t)
	fake := clocktest.NewFake(t, time.Unix(0, 0))
	c := New(helperCommander("hang"), Bound)
	c.clock = fake
	req.Log = writes(func(p []byte) {
		if bytes.Contains(p, []byte(hanging)) {
			fake.Advance(Bound)
		}
	})
	return c, req
}

// pastBound is what a check cut by its bound says.
var pastBound = fmt.Sprintf("ran past its %s bound", Bound)

// TestACheckPastItsBoundFails is a check whose build never ends: the bound,
// the subject here, cuts it and the check fails naming it.
func TestACheckPastItsBoundFails(t *testing.T) {
	// Arrange
	c, req := hungPastItsBound(t)

	// Act
	_, err := c.Check(context.Background(), req)

	// Assert
	if err == nil || !strings.Contains(err.Error(), pastBound) {
		t.Fatalf("Check of a hung build = %v, want the bound named", err)
	}
}

// killWait bounds how long a killed build's processes may take to be gone: a
// kill lands at once, so it ends only a wait for one that was never killed.
const killWait = 5 * time.Second

// errUnwanted is why a test cancels its check.
var errUnwanted = errors.New("nobody wants it")

// cancelledInItsBuild runs a check whose build acts out SCENARIO, one that
// says it runs, with KILLGROUP in place of the group kill when given, and
// cancels it once the build runs. It answers how the check ended and the pipe
// every process of the build holds open until it is gone.
func cancelledInItsBuild(t *testing.T, scenario string, killGroup groupKill) (Verdict, *os.File, error) {
	t.Helper()
	req, _ := request(t)
	alive, held, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { alive.Close() })
	helper := helperCommander(scenario)
	checker := New(func(ctx context.Context, dir, name string, args ...string) *exec.Cmd {
		cmd := helper(ctx, dir, name, args...)
		if name == "go" {
			cmd.ExtraFiles = []*os.File{held}
		}
		return cmd
	}, time.Minute)
	if killGroup != nil {
		checker.killGroup = killGroup
	}
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	type end struct {
		v   Verdict
		err error
	}
	ended := make(chan end, 1)
	go func() {
		v, err := checker.Check(ctx, req)
		// Only the build's own processes hold the pipe now, so a build that
		// never ran ends the read below.
		held.Close()
		ended <- end{v, err}
	}()
	if _, err := alive.Read(make([]byte, 1)); err != nil {
		t.Fatalf("the build never said it runs: %v", err)
	}
	cancel(errUnwanted)
	got := <-ended
	return got.v, alive, got.err
}

// TestACancelledCheckEndsWithItsWholeProcessGroup is a check cancelled in its
// build: it answers an error, never a verdict of the branch, and neither the
// build nor the compiler it started outlives it.
func TestACancelledCheckEndsWithItsWholeProcessGroup(t *testing.T) {
	// Act
	v, alive, err := cancelledInItsBuild(t, "hang with a compiler", nil)

	// Assert
	var unkilled *UnkilledError
	if !errors.Is(err, errUnwanted) || errors.As(err, &unkilled) || v != (Verdict{}) {
		t.Fatalf("Check = %+v, %v; want the cancellation alone as an error and no verdict", v, err)
	}
	if err := alive.SetReadDeadline(time.Now().Add(killWait)); err != nil {
		t.Fatal(err)
	}
	if _, err := alive.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("the build's processes outlived the check: %v", err)
	}
}

// TestKillAndAwait covers how a group kill ends: after a kill that failed the
// group's leader is killed and the group waited for, in that order, and only one
// still there after that is left unkilled.
func TestKillAndAwait(t *testing.T) {
	outlived := errors.New("group 7 still had live members after 64 kills")
	stuck := errors.New("await member 7: deadline exceeded")
	tests := []struct {
		name   string
		kill   error
		leader error
		await  error
		steps  []string
		want   []error
	}{
		{name: "the group is gone at its kill", steps: []string{"group"}},
		{name: "the group had ended already", kill: os.ErrProcessDone, steps: []string{"group"}, want: []error{os.ErrProcessDone}},
		{name: "the group's exits come after its kills", kill: outlived, steps: []string{"group", "leader", "wait"}},
		{name: "the group never goes", kill: outlived, await: stuck, steps: []string{"group", "leader", "wait"}, want: []error{outlived, stuck}},
		{name: "the group never goes though its leader had ended", kill: outlived, leader: os.ErrProcessDone, await: stuck, steps: []string{"group", "leader", "wait"}, want: []error{outlived, stuck}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			var steps []string
			step := func(name string, answer error) error {
				steps = append(steps, name)
				return answer
			}

			// Act
			got := killAndAwait(7, func() error { return step("leader", tt.leader) },
				func(int) error { return step("group", tt.kill) }, func(int) error { return step("wait", tt.await) })

			// Assert
			if (got == nil) != (len(tt.want) == 0) {
				t.Fatalf("killAndAwait = %v, want %v", got, tt.want)
			}
			for _, want := range tt.want {
				if !errors.Is(got, want) {
					t.Errorf("killAndAwait = %v, want it to hold %v", got, want)
				}
			}
			if errors.Is(got, os.ErrProcessDone) != errors.Is(tt.kill, os.ErrProcessDone) {
				t.Errorf("killAndAwait = %v, which must say the group had ended only when its kill did", got)
			}
			if !slices.Equal(steps, tt.steps) {
				t.Errorf("steps = %v, want %v", steps, tt.steps)
			}
		})
	}
}

// TestACheckWhoseGroupCannotBeKilledStillEnds covers a group kill that fails:
// the command itself is killed, so the check ends, and it answers the kill
// that failed beside why it was cut.
func TestACheckWhoseGroupCannotBeKilledStillEnds(t *testing.T) {
	// Arrange
	refused := errors.New("list the group: operation not permitted")
	stuck := errors.New("await member 7: operation not permitted")

	// Act
	v, _, err := cancelledInItsBuild(t, "hang saying so", func(pid int, killLeader func() error) error {
		return killAndAwait(pid, killLeader, func(int) error { return refused }, func(int) error { return stuck })
	})

	// Assert
	var unkilled *UnkilledError
	if !errors.Is(err, errUnwanted) || !errors.As(err, &unkilled) || !errors.Is(unkilled, refused) || !errors.Is(unkilled, stuck) || v != (Verdict{}) {
		t.Fatalf("Check = %+v, %v; want the cancellation and the failed kill as an error and no verdict", v, err)
	}
}

// TestACheckPastItsBoundWhoseGroupCannotBeKilledSaysBoth is the same failed
// kill in a check its bound cut.
func TestACheckPastItsBoundWhoseGroupCannotBeKilledSaysBoth(t *testing.T) {
	// Arrange
	refused := errors.New("list the group: operation not permitted")
	stuck := errors.New("await member 7: operation not permitted")
	checker, req := hungPastItsBound(t)
	checker.killGroup = func(pid int, killLeader func() error) error {
		return killAndAwait(pid, killLeader, func(int) error { return refused }, func(int) error { return stuck })
	}

	// Act
	v, err := checker.Check(context.Background(), req)

	// Assert
	var unkilled *UnkilledError
	if err == nil || !strings.Contains(err.Error(), pastBound) || !errors.As(err, &unkilled) || !errors.Is(unkilled, refused) || v != (Verdict{}) {
		t.Fatalf("Check = %+v, %v; want its bound and the failed kill as an error and no verdict", v, err)
	}
}

func TestABuildWithNowhereForItsTemporaryFilesDoesNotStart(t *testing.T) {
	// Arrange
	req, log := request(t)
	if err := os.WriteFile(filepath.Join(req.WorkDir, "gotmp"), nil, 0o644); err != nil {
		t.Fatal(err)
	}

	// Act
	err := New(helperCommander("pass"), time.Minute).build(context.Background(), req, req.Repo, "daemon", filepath.Join(req.WorkDir, "probe"))

	// Assert
	if err == nil || !strings.Contains(err.Error(), "make the build's temporary directory") || log.Len() != 0 {
		t.Fatalf("build = %v with the log %q, want it refused before go runs", err, log)
	}
}

func TestTheLogHoldsEveryCommandAndItsOutput(t *testing.T) {
	// Arrange
	req, log := request(t)

	// Act
	v, err := New(helperCommander("incumbent"), time.Minute).Check(context.Background(), req)
	if err != nil || v.Failed == "" {
		t.Fatalf("Check = %+v, %v; want the incumbent's failure", v, err)
	}

	// Assert
	for _, want := range []string{"git cat-file -e 0123456789abcdef:", "go build -trimpath -gcflags=all=-dwarf=false -buildvcs=false -p 2", "incumbent", "ready 245", "join", "a workspace leads at most one space"} {
		if !strings.Contains(log.String(), want) {
			t.Errorf("the log lacks %q:\n%s", want, log)
		}
	}
}

// TestTheBuildKeepsTheCommandersEnvironment pins that the probe build adds
// its pins to the environment the commander gave, never replacing it: the
// helper acting out go only does so with the commander's helperEnv, and fails
// the build unless the pins arrived too.
func TestTheBuildKeepsTheCommandersEnvironment(t *testing.T) {
	// Arrange
	req, _ := request(t)
	c := New(helperCommander("pass"), time.Minute)

	// Act
	err := c.build(context.Background(), req, req.Repo, "daemon", filepath.Join(req.WorkDir, "probe"))

	// Assert
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if _, err := os.Stat(filepath.Join(req.WorkDir, "probe")); err != nil {
		t.Fatalf("the build wrote no probe: %v", err)
	}
}

func TestLocalReplacements(t *testing.T) {
	// Arrange
	goMod := []byte("module m\n\nreplace a => ../a\nreplace (\n\tb => ./b\n\tc => example.com/c v1.0.0\n)\nreplace d v1.0.0 => ../../d\n")

	// Act
	got := localReplacements(goMod)

	// Assert
	if want := []string{"../a", "./b", "../../d"}; !slices.Equal(got, want) {
		t.Fatalf("localReplacements = %v, want %v", got, want)
	}
}

func TestNewRefusesAMissingCommanderOrBound(t *testing.T) {
	for name, build := range map[string]func(){
		"no commander": func() { New(nil, time.Minute) },
		"no bound":     func() { New(childproc.CommandContext, 0) },
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatalf("New did not refuse")
				}
			}()
			build()
		})
	}
}
