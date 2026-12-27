package suites

import (
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"zettel/logging/zettelhome"
	"zettel/testrun/internal/unitout"
	"zettel/testrun/testenv"
)

// The ERT chunk driver (tools/test/runner/ert/driver.el) is run here the way an ERT
// chunk runs it, against a fixture test directory: batch Emacs is the
// driver's own runtime, as it is the ERT suite's.

func ertDriver(t *testing.T) string {
	t.Helper()
	p, err := filepath.Abs(filepath.Join("..", "..", "ert", "driver.el"))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// runDriver runs one chunk of the fixture dir and answers its output and exit status.
func runDriver(t *testing.T, dir string, chunk []string) (string, int) {
	t.Helper()
	return runDriverNamed(t, dir, chunk, nil)
}

// runDriverNamed runs one chunk narrowed to each file's names in NAMES (a
// file with none runs whole), as the suite's chunk builder passes them.
func runDriverNamed(t *testing.T, dir string, chunk []string, names map[string][]string) (string, int) {
	t.Helper()
	form := chunkForm(dir, chunk)
	if byFile := lispNamesByFile(chunk, names); byFile != "" {
		form = strings.TrimSuffix(form, ")") + " " + byFile + ")"
	}
	return runDriverForm(t, dir, form)
}

// runDriverForm evaluates FORM in a batch Emacs with the driver loaded, from
// DIR, and answers its output and exit status.
func runDriverForm(t *testing.T, dir, form string) (string, int) {
	t.Helper()
	return runDriverFormProfiled(t, dir, form, "")
}

// runDriverFormProfiled is runDriverForm with PROFILEDIR as the run's
// profiles directory (testenv.ProfileDir), "" for a run that does not
// profile. The test's own environment never leaks one in, so a test run
// under a profiling run still drives an unprofiled chunk.
func runDriverFormProfiled(t *testing.T, dir, form, profileDir string) (string, int) {
	t.Helper()
	return runDriverFormIn(t, dir, form, testenv.ProfileDir+"="+profileDir, ELNCacheEnv+"="+t.TempDir())
}

// runDriverFormIn is runDriverForm under the driver's two variables as ENV
// sets them; one ENV leaves out is unset.
func runDriverFormIn(t *testing.T, dir, form string, env ...string) (string, int) {
	t.Helper()
	return runEmacsIn(t, dir, []string{"-batch", "-Q", "-l", ertDriver(t), "--eval", form}, env...)
}

// runEmacsIn runs emacs ARGS as runDriverFormIn runs its form.
func runEmacsIn(t *testing.T, dir string, args []string, env ...string) (string, int) {
	t.Helper()
	cmd := exec.Command("emacs", args...)
	cmd.Dir = dir
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, testenv.ProfileDir+"=") && !strings.HasPrefix(kv, ELNCacheEnv+"=") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.CombinedOutput()
	var exitErr *exec.ExitError
	switch {
	case err == nil:
		return string(out), 0
	case errors.As(err, &exitErr):
		return string(out), exitErr.ExitCode()
	}
	t.Fatalf("run emacs: %v\n%s", err, out)
	return "", 0
}

func ertFixture(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	write(t, filepath.Join(dir, "test-helpers.el"), "(ert-deftest fixture-helper-test () (should t))\n", 0o644)
	for name, body := range files {
		write(t, filepath.Join(dir, name), body, 0o644)
	}
	return dir
}

func TestERTDriver(t *testing.T) {
	passing := "(ert-deftest fixture-a-passes () (should t))\n"
	failing := "(ert-deftest fixture-b-fails () (should nil))\n"
	tests := []struct {
		name      string
		files     map[string]string
		chunk     []string
		wantExit  int
		wantItems []string
		wantOut   string
	}{
		{
			name:      "a passing chunk times every file it ran, the helpers included",
			files:     map[string]string{"test-a.el": passing, "test-b.el": failing},
			chunk:     []string{"test-helpers.el", "test-a.el"},
			wantExit:  0,
			wantItems: []string{"test-helpers.el", "test-a.el"},
		},
		{
			name:      "a chunk without the helpers still loads them first and times only its files",
			files:     map[string]string{"test-a.el": passing},
			chunk:     []string{"test-a.el"},
			wantExit:  0,
			wantItems: []string{"test-a.el"},
		},
		{
			name:      "a failing test fails the chunk with exit 1",
			files:     map[string]string{"test-b.el": failing},
			chunk:     []string{"test-b.el"},
			wantExit:  1,
			wantItems: []string{"test-b.el"},
		},
		{
			name: "a test of a file the chunk was not given breaks the run",
			files: map[string]string{
				"test-a.el": passing + "(load (expand-file-name \"stray.el\" (file-name-directory load-file-name)) nil t)\n",
				"stray.el":  "(ert-deftest fixture-stray () (should t))\n",
			},
			chunk:    []string{"test-a.el"},
			wantExit: 2,
			wantOut:  "is defined in",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			dir := ertFixture(t, tt.files)

			// Act
			out, exit := runDriver(t, dir, tt.chunk)

			// Assert
			if exit != tt.wantExit {
				t.Fatalf("exit = %d, want %d\n%s", exit, tt.wantExit, out)
			}
			if tt.wantOut != "" && !strings.Contains(out, tt.wantOut) {
				t.Fatalf("output lacks %q:\n%s", tt.wantOut, out)
			}
			if tt.wantItems == nil {
				return
			}
			if _, err := unitout.ParseItemLines([]byte(out), tt.wantItems); err != nil {
				t.Fatalf("item lines: %v\n%s", err, out)
			}
		})
	}
}

func TestERTDriverRefusesAnInteractiveEmacs(t *testing.T) {
	// Arrange: the driver's guard, evaluated with batch mode masked.
	form := "(let ((noninteractive nil)) (condition-case err (zettel-workspace-testrun-ert \"/\" nil) (user-error (princ (cadr err)) (kill-emacs 0))) (kill-emacs 1))"
	cmd := exec.Command("emacs", "-batch", "-Q", "-l", ertDriver(t), "--eval", form)
	cmd.Env = os.Environ()

	// Act
	out, err := cmd.CombinedOutput()

	// Assert
	if err != nil || !strings.Contains(string(out), "only for use in batch mode") {
		t.Fatalf("err = %v, out = %s", err, out)
	}
}

func TestERTDriverRunsOnlyTheNamedTests(t *testing.T) {
	// Arrange: a file with a passing and a failing test; only the passing one
	// is named.
	dir := ertFixture(t, map[string]string{"test-a.el": "(ert-deftest fixture-a-passes () (should t))\n(ert-deftest fixture-a-fails () (should nil))\n"})

	// Act
	out, exit := runDriverNamed(t, dir, []string{"test-a.el"}, map[string][]string{"test-a.el": {"fixture-a-passes"}})

	// Assert
	if exit != 0 || !strings.Contains(out, "fixture-a-passes") || strings.Contains(out, "fixture-a-fails") {
		t.Fatalf("exit = %d, want 0 with only fixture-a-passes run:\n%s", exit, out)
	}
}

func TestERTDriverRefusesANameNoChunkFileDefines(t *testing.T) {
	// Arrange
	dir := ertFixture(t, map[string]string{"test-a.el": "(ert-deftest fixture-a-passes () (should t))\n"})

	// Act
	out, exit := runDriverNamed(t, dir, []string{"test-a.el"}, map[string][]string{"test-a.el": {"fixture-nope"}})

	// Assert
	if exit != 2 || !strings.Contains(out, "test-a.el defines no test") || !strings.Contains(out, "fixture-nope") {
		t.Fatalf("exit = %d, want 2 naming the missing test:\n%s", exit, out)
	}
}

// twoFileFixture is a fixture of two files, each with a passing and a failing
// test.
func twoFileFixture(t *testing.T) string {
	t.Helper()
	return ertFixture(t, map[string]string{
		"test-a.el": "(ert-deftest fixture-a-passes () (should t))\n(ert-deftest fixture-a-fails () (should nil))\n",
		"test-b.el": "(ert-deftest fixture-b-passes () (should t))\n(ert-deftest fixture-b-fails () (should nil))\n",
	})
}

func TestERTDriverScopesEachFilesNamesToThatFile(t *testing.T) {
	tests := []struct {
		name    string
		names   map[string][]string
		exit    int
		ran     []string
		skipped []string
	}{
		{name: "two named files each run their own names",
			names: map[string][]string{"test-a.el": {"fixture-a-passes"}, "test-b.el": {"fixture-b-passes"}},
			exit:  0, ran: []string{"fixture-a-passes", "fixture-b-passes"}, skipped: []string{"fixture-a-fails", "fixture-b-fails"}},
		{name: "a whole file beside a named one runs whole",
			names: map[string][]string{"test-a.el": {"fixture-a-passes"}},
			exit:  1, ran: []string{"fixture-a-passes", "fixture-b-passes", "fixture-b-fails"}, skipped: []string{"fixture-a-fails"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			dir := twoFileFixture(t)

			// Act
			out, exit := runDriverNamed(t, dir, []string{"test-a.el", "test-b.el"}, tt.names)

			// Assert
			if exit != tt.exit {
				t.Fatalf("exit = %d, want %d:\n%s", exit, tt.exit, out)
			}
			for _, name := range tt.ran {
				if !strings.Contains(out, name) {
					t.Errorf("%s did not run:\n%s", name, out)
				}
			}
			for _, name := range tt.skipped {
				if strings.Contains(out, name) {
					t.Errorf("%s ran, want it left out:\n%s", name, out)
				}
			}
		})
	}
}

func TestERTDriverRefusesNamesOutsideTheirFile(t *testing.T) {
	tests := []struct {
		name  string
		chunk []string
		names map[string][]string
		want  string
	}{
		{name: "a name the other chunk file defines", chunk: []string{"test-a.el", "test-b.el"},
			names: map[string][]string{"test-a.el": {"fixture-b-passes"}}, want: "test-a.el defines no test"},
		{name: "names for a file outside the chunk", chunk: []string{"test-a.el"},
			names: map[string][]string{"test-a.el": {"fixture-a-passes"}, "test-b.el": {"fixture-b-passes"}}, want: "test-b.el, which is not in the chunk"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			dir := twoFileFixture(t)
			form := "(zettel-workspace-testrun-ert " + strconv.Quote(dir+"/") + " " + lispList(tt.chunk) + " " + lispNamesByFile([]string{"test-a.el", "test-b.el"}, tt.names) + ")"

			// Act
			out, exit := runDriverForm(t, dir, form)

			// Assert
			if exit != 2 || !strings.Contains(out, tt.want) {
				t.Fatalf("exit = %d, want 2 saying %q:\n%s", exit, tt.want, out)
			}
		})
	}
}

func TestERTDriverStampsEveryTestsStartForItsCPUShare(t *testing.T) {
	// Arrange
	dir := ertFixture(t, map[string]string{"test-a.el": "(ert-deftest fixture-a-one () (should t))\n(ert-deftest fixture-a-two () (should t))\n"})
	before := time.Now()

	// Act
	out, exit := runDriver(t, dir, []string{"test-helpers.el", "test-a.el"})

	// Assert: every result the runner reads has the start the driver wrote,
	// taken while the chunk ran.
	if exit != 0 {
		t.Fatalf("exit = %d\n%s", exit, out)
	}
	tests, err := unitout.ParseERT("ert", []byte(out), true)
	if err != nil || len(tests) != 3 {
		t.Fatalf("ParseERT = %+v, %v\n%s", tests, err, out)
	}
	after := time.Now()
	for _, tt := range tests {
		if tt.Start.Before(before.Add(-time.Millisecond)) || tt.Start.After(after) {
			t.Fatalf("%s started %v, outside the chunk's run %v..%v\n%s", tt.Name, tt.Start, before, after, out)
		}
	}
}

// chunkForm is the driver call running CHUNK of DIR.
func chunkForm(dir string, chunk []string) string {
	return "(zettel-workspace-testrun-ert " + strconv.Quote(dir+"/") + " " + lispList(chunk) + ")"
}

func TestERTDriverProfilesAChunkIntoItsProfilesDirectory(t *testing.T) {
	// Arrange: a test that spends its time in one named function.
	busy := "(defun fixture-busy-work () (let ((n 0)) (dotimes (i 3000000) (setq n (+ n i))) n))\n" +
		"(ert-deftest fixture-a-busy () (should (fixture-busy-work)))\n"
	dir := ertFixture(t, map[string]string{"test-a.el": busy})
	profiles := t.TempDir()

	// Act
	out, exit := runDriverFormProfiled(t, dir, chunkForm(dir, []string{"test-a.el"}), profiles)

	// Assert: the profile and its top list, which names the busy function.
	if exit != 0 {
		t.Fatalf("exit = %d\n%s", exit, out)
	}
	if _, err := os.Stat(filepath.Join(profiles, "ert.cpu.eprofile")); err != nil {
		t.Fatalf("no ert.cpu.eprofile: %v\n%s", err, out)
	}
	top, err := os.ReadFile(filepath.Join(profiles, "ert.cpu.top.tsv"))
	if err != nil {
		t.Fatalf("no ert.cpu.top.tsv: %v\n%s", err, out)
	}
	if !strings.Contains(string(top), "samples\tshare\tkind\tfunction\n") ||
		!strings.Contains(string(top), "\ttotal\tfixture-busy-work\n") ||
		!strings.Contains(string(top), "\tself\t") {
		t.Fatalf("ert.cpu.top.tsv lacks the header or the busy function's total and self rows:\n%s", top)
	}
}

func TestERTDriverWritesNoProfileOutsideAProfilingRun(t *testing.T) {
	// Arrange
	dir := ertFixture(t, map[string]string{"test-a.el": "(ert-deftest fixture-a-passes () (should t))\n"})

	// Act
	out, exit := runDriverFormProfiled(t, dir, chunkForm(dir, []string{"test-a.el"}), "")

	// Assert: it passes, and nothing was written beside its files.
	if exit != 0 {
		t.Fatalf("exit = %d\n%s", exit, out)
	}
	for _, name := range []string{"ert.cpu.eprofile", "ert.cpu.top.tsv"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s appeared in the chunk's directory (stat: %v)", name, err)
		}
	}
}

func TestERTDriverBreaksARunWhoseProfilesDirectoryIsRelative(t *testing.T) {
	// Arrange
	dir := ertFixture(t, map[string]string{"test-a.el": "(ert-deftest fixture-a-passes () (should t))\n"})

	// Act
	out, exit := runDriverFormProfiled(t, dir, chunkForm(dir, []string{"test-a.el"}), "profiles")

	// Assert: a broken run exits 2 naming the variable.
	if exit != 2 || !strings.Contains(out, testenv.ProfileDir+" names") || !strings.Contains(out, "which is not absolute") {
		t.Fatalf("exit = %d, want 2 naming the relative directory\n%s", exit, out)
	}
}

func TestERTDriverBreaksARunThatCannotWriteItsProfile(t *testing.T) {
	// Arrange: the profiles directory does not exist.
	dir := ertFixture(t, map[string]string{"test-a.el": "(ert-deftest fixture-a-passes () (should t))\n"})
	missing := filepath.Join(t.TempDir(), "absent")

	// Act
	out, exit := runDriverFormProfiled(t, dir, chunkForm(dir, []string{"test-a.el"}), missing)

	// Assert: never a passing run with its profile silently missing.
	if exit != 2 {
		t.Fatalf("exit = %d, want 2 for a profile that could not be written\n%s", exit, out)
	}
}

// A chunk that stubs a built-in function makes Emacs compile a trampoline for
// it; the next chunk loads that one.
func TestERTDriverKeepsTrampolinesForTheNextChunk(t *testing.T) {
	// Arrange
	dir := ertFixture(t, map[string]string{"test-a.el": "(require 'cl-lib)\n(ert-deftest fixture-a-stubs-a-builtin ()\n  (cl-letf (((symbol-function 'kill-process) (lambda (&rest _) 'stubbed))) (should (eq (kill-process) 'stubbed))))\n"})
	form := chunkForm(dir, []string{"test-a.el"})
	cache := filepath.Join(t.TempDir(), "made-by-the-driver")
	trampolines := func() map[string]time.Time {
		t.Helper()
		found, err := filepath.Glob(filepath.Join(cache, "*", "subr--trampoline-*.eln"))
		if err != nil {
			t.Fatal(err)
		}
		at := map[string]time.Time{}
		for _, f := range found {
			info, err := os.Stat(f)
			if err != nil {
				t.Fatal(err)
			}
			at[filepath.Base(f)] = info.ModTime()
		}
		return at
	}

	// Act
	firstOut, firstExit := runDriverFormIn(t, dir, form, ELNCacheEnv+"="+cache)
	first := trampolines()
	secondOut, secondExit := runDriverFormIn(t, dir, form, ELNCacheEnv+"="+cache)
	second := trampolines()

	// Assert
	if firstExit != 0 || secondExit != 0 {
		t.Fatalf("exits %d and %d, want 0:\n%s\n%s", firstExit, secondExit, firstOut, secondOut)
	}
	if len(first) == 0 {
		t.Fatalf("the first chunk kept no trampoline in %s:\n%s", cache, firstOut)
	}
	if !maps.Equal(first, second) {
		t.Fatalf("the second chunk compiled again: %v, then %v", first, second)
	}
}

// imageHelpers is a test-helpers.el that says what its image was asked to do,
// and advises one primitive as it loads.
const imageHelpers = `(message "FIXTURE helpers loaded")
(advice-add 'set-window-buffer :around #'apply)
(defun zettel-workspace-test--prepare-image (primitives)
  (message "FIXTURE prepared %S" (mapcar (lambda (p) (list (car p) (subr-primitive-p (cdr p)))) primitives)))
(defun zettel-workspace-test--adopt-image () (message "FIXTURE adopted"))
(ert-deftest fixture-helper-test () (should t))
(provide 'test-helpers)
`

// othersNativeCode is the setting that puts a directory of native code first on
// every Emacs's load path, as the user's own cache stands there. It has a file
// for each of Emacs's own elisp-mode libraries, and none of them loads, so an
// Emacs that takes one from there breaks.
func othersNativeCode(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	out, exit := runEmacsIn(t, dir, []string{"-batch", "-Q", "--eval", `(let ((to (expand-file-name comp-native-version-dir default-directory))
      (n 0))
  (make-directory to t)
  (dolist (f (directory-files (file-name-directory (locate-library "ert")) t "\\.el\\(\\.gz\\)?\\'"))
    (write-region "no native code" nil (expand-file-name (comp-el-to-eln-rel-filename f) to) nil 'silent)
    (setq n (1+ n)))
  (message "PLANTED %d" n))`})
	if exit != 0 || !strings.Contains(out, "PLANTED ") || strings.Contains(out, "PLANTED 0") {
		t.Fatalf("planting another's native code exited %d:\n%s", exit, out)
	}
	return "EMACSNATIVELOADPATH=" + dir
}

// A chunk's Emacs loads nothing from the user's own native code cache, which
// stands first on the load path until the driver takes it off.
func TestERTDriverTakesNoNativeCodeOfOthers(t *testing.T) {
	// Arrange
	dir := ertFixture(t, map[string]string{"test-a.el": "(ert-deftest fixture-a-passes () (should t))\n"})
	others := othersNativeCode(t)
	if out, exit := runEmacsIn(t, dir, []string{"-batch", "-Q", "-l", "ert"}, others); exit == 0 {
		t.Fatalf("an Emacs that takes the planted code runs all the same, so this test proves nothing:\n%s", out)
	}

	// Act
	out, exit := runDriverFormIn(t, dir, chunkForm(dir, []string{"test-a.el"}), ELNCacheEnv+"="+t.TempDir(), others)

	// Assert
	if exit != 0 {
		t.Fatalf("exit %d, want 0:\n%s", exit, out)
	}
}

func TestAChunkRunsFromTheImageWithoutLoadingTheHelpers(t *testing.T) {
	// Arrange
	dir := ertFixture(t, map[string]string{"test-a.el": "(ert-deftest fixture-a () (should (featurep 'test-helpers)))\n"})
	write(t, filepath.Join(dir, "test-helpers.el"), imageHelpers, 0o644)
	image, eln := filepath.Join(t.TempDir(), "made", "x.pdmp"), ELNCacheEnv+"="+t.TempDir()
	others := othersNativeCode(t)
	files := lispList([]string{"test-helpers.el", "test-a.el"})

	// Act
	made, madeExit := runEmacsIn(t, dir, []string{"-batch", "-Q", "-l", ertDriver(t), "-l", filepath.Join(filepath.Dir(ertDriver(t)), "image.el"),
		"--eval", "(zettel-workspace-testrun-ert-dump " + strconv.Quote(dir+"/") + " " + strconv.Quote(image) + ")"}, others)
	ran, ranExit := runEmacsIn(t, dir, []string{"--dump-file", image, "-batch", "-Q",
		"--eval", "(zettel-workspace-testrun-ert " + strconv.Quote(dir+"/") + " " + files + ")"}, eln, others)

	// Assert
	if madeExit != 0 || !strings.Contains(made, "FIXTURE helpers loaded") || !strings.Contains(made, "FIXTURE prepared ((set-window-buffer t))") {
		t.Fatalf("making the image exited %d:\n%s", madeExit, made)
	}
	if ranExit != 0 || strings.Contains(ran, "FIXTURE helpers loaded") || !strings.Contains(ran, "FIXTURE adopted") {
		t.Fatalf("the chunk exited %d, want it to adopt the image and load no helpers:\n%s", ranExit, ran)
	}
	for _, want := range []string{"fixture-helper-test", "fixture-a", "TESTRUN-ITEM test-helpers.el", "TESTRUN-ITEM test-a.el"} {
		if !strings.Contains(ran, want) {
			t.Errorf("the chunk's output lacks %s:\n%s", want, ran)
		}
	}
}

func TestAnImageThatCannotBePreparedBreaksItsUnit(t *testing.T) {
	// Arrange
	dir := ertFixture(t, nil)
	write(t, filepath.Join(dir, "test-helpers.el"), strings.Replace(imageHelpers, `(message "FIXTURE prepared`, `(error "FIXTURE stuck path`, 1), 0o644)
	image := filepath.Join(t.TempDir(), "x.pdmp")

	// Act
	out, exit := runEmacsIn(t, dir, []string{"-batch", "-Q", "-l", ertDriver(t), "-l", filepath.Join(filepath.Dir(ertDriver(t)), "image.el"),
		"--eval", "(zettel-workspace-testrun-ert-dump " + strconv.Quote(dir+"/") + " " + strconv.Quote(image) + ")"})

	// Assert
	if exit != 2 || !strings.Contains(out, "FIXTURE stuck path") {
		t.Fatalf("exit %d, want 2 naming the cause:\n%s", exit, out)
	}
	if _, err := os.Stat(image); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("an image was left behind: %v", err)
	}
}

func TestERTDriverBreaksARunWhoseNativeCodeCacheIsNotNamed(t *testing.T) {
	tests := []struct {
		name string
		env  []string
	}{
		{name: "unset"},
		{name: "empty", env: []string{ELNCacheEnv + "="}},
		{name: "relative", env: []string{ELNCacheEnv + "=eln"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			dir := ertFixture(t, map[string]string{"test-a.el": "(ert-deftest fixture-a-passes () (should t))\n"})
			form := chunkForm(dir, []string{"test-a.el"})

			// Act
			out, exit := runDriverFormIn(t, dir, form, tt.env...)

			// Assert
			if exit != 2 || !strings.Contains(out, "which is not an absolute directory") {
				t.Fatalf("exit %d, want 2 naming the directory:\n%s", exit, out)
			}
		})
	}
}

func TestELNCache(t *testing.T) {
	tests := []struct {
		name, override, home, want string
		wantErr                    bool
	}{
		{name: "beneath Zettel's home", home: "/z", want: "/z/test-eln-cache"},
		{name: "the runner's own variable wins", override: "/elsewhere", home: "/z", want: "/elsewhere"},
		{name: "a home that cannot be resolved fails", home: "relative", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			t.Setenv(ELNCacheEnv, tt.override)
			t.Setenv(zettelhome.Env, tt.home)

			// Act
			got, err := ELNCache()

			// Assert
			if got != tt.want || (err != nil) != tt.wantErr {
				t.Fatalf("ELNCache() = %q, %v; want %q, error %v", got, err, tt.want, tt.wantErr)
			}
		})
	}
}
