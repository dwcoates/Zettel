package dlog

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"zettel/logging"
)

// discardFixture is real surfaces with one workspace whose daemon sink has
// been written, so its target and canonical link exist.
type discardFixture struct {
	s       *surfaces
	logsDir string
	dir     string
	id      string
	link    string
	target  string
	// warnings and warningsLink are the target's warnings file and its link.
	warnings     string
	warningsLink string
}

func newDiscardFixture(t *testing.T) discardFixture {
	t.Helper()
	s, runLog := testSurfaces(t)
	s.BindBeforePrune(func(string) {})
	dir := sinkKey(t, t.TempDir())
	log, err := s.Workspace(dir)
	if err != nil {
		t.Fatalf("Workspace: %v", err)
	}
	log.Info("daemon.workspace.opened", "opened", nil)
	link := filepath.Join(dir, ".claude", "emacs", "daemon.log")
	target, err := os.Readlink(link)
	if err != nil {
		t.Fatalf("read the canonical link: %v", err)
	}
	return discardFixture{s: s, logsDir: filepath.Dir(runLog), dir: dir, id: mintedTestID(dir), link: link, target: target,
		warnings: logging.WarningsPath(target), warningsLink: logging.WarningsPath(link)}
}

// present reports whether path names anything, a dangling link included.
func present(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Lstat(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("lstat %s: %v", path, err)
	}
	return err == nil
}

func TestDiscardWorkspaceRemovesItsTargetsAndTheLinksThatNamedThem(t *testing.T) {
	// Arrange.
	f := newDiscardFixture(t)
	info, err := os.Stat(f.target)
	if err != nil {
		t.Fatalf("stat the target: %v", err)
	}

	// Act.
	report, err := f.s.DiscardWorkspace(f.dir, f.id, false)

	// Assert.
	if err != nil {
		t.Fatalf("DiscardWorkspace: %v", err)
	}
	if want := (DiscardedLog{Path: f.target, Bytes: info.Size()}); len(report.Removed) != 2 || !slices.Contains(report.Removed, want) ||
		!slices.Contains(report.Removed, DiscardedLog{Path: f.warnings}) {
		t.Fatalf("Removed = %+v, want %+v and its empty warnings file", report.Removed, want)
	}
	if want := []string{f.link, f.warningsLink}; !slices.Equal(report.Links, want) {
		t.Fatalf("Links = %v, want %v", report.Links, want)
	}
	if present(t, f.target) || present(t, f.link) || present(t, f.warnings) || present(t, f.warningsLink) {
		t.Fatalf("the target or its canonical link is still on disk")
	}
}

func TestDiscardWorkspaceLeavesOtherWorkspacesAndEmacsFilesAlone(t *testing.T) {
	// Arrange: another workspace's target, and this workspace's Emacs file.
	f := newDiscardFixture(t)
	other := filepath.Join(f.logsDir, "zettel-ffffffffffffffff-daemon-1.log")
	emacs := filepath.Join(f.logsDir, "zettel-"+f.id+"-emacs-AbCdEf.log")
	for _, path := range []string{other, emacs} {
		if err := os.WriteFile(path, []byte("x\n"), 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}

	// Act.
	if _, err := f.s.DiscardWorkspace(f.dir, f.id, false); err != nil {
		t.Fatalf("DiscardWorkspace: %v", err)
	}

	// Assert.
	if !present(t, other) || !present(t, emacs) {
		t.Fatalf("a file that is not this workspace's daemon-written log was removed")
	}
}

func TestDiscardWorkspaceRemovesWhatARollCutOffLeft(t *testing.T) {
	// Arrange: a replacement beside its log, and one whose log is gone.
	f := newDiscardFixture(t)
	left := []string{
		createIn(t, f.logsDir, filepath.Base(logging.ReplacementPath(f.target))).Name(),
		createIn(t, f.logsDir, logging.ReplacementPath("zettel-"+f.id+"-shim-1.log")).Name(),
	}

	// Act.
	if _, err := f.s.DiscardWorkspace(f.dir, f.id, false); err != nil {
		t.Fatalf("DiscardWorkspace: %v", err)
	}

	// Assert.
	for _, path := range left {
		if present(t, path) {
			t.Errorf("%s is still on disk", filepath.Base(path))
		}
	}
}

func TestDiscardWorkspaceRemovesItsFilesUnderTheFormerName(t *testing.T) {
	// Arrange: daemon-written files this workspace and another left under the
	// former name, and this workspace's Emacs file.
	f := newDiscardFixture(t)
	mine := []string{"-daemon-1.log", "-shim-2.warn.log", "-webapp-3.log.5"}
	kept := []string{formerLogPrefix + f.id + "-emacs-AbCdEf.log", formerLogPrefix + "ffffffffffffffff-daemon-1.log"}
	for _, tail := range mine {
		createIn(t, f.logsDir, formerLogPrefix+f.id+tail)
	}
	for _, name := range kept {
		createIn(t, f.logsDir, name)
	}

	// Act.
	if _, err := f.s.DiscardWorkspace(f.dir, f.id, false); err != nil {
		t.Fatalf("DiscardWorkspace: %v", err)
	}

	// Assert.
	for _, tail := range mine {
		if present(t, filepath.Join(f.logsDir, formerLogPrefix+f.id+tail)) {
			t.Errorf("the workspace's file %s under the former name is still on disk", tail)
		}
	}
	for _, name := range kept {
		if !present(t, filepath.Join(f.logsDir, name)) {
			t.Errorf("%s was removed, want it left alone", name)
		}
	}
}

func TestDiscardWorkspaceSkipsAFamilyAnotherWriterHolds(t *testing.T) {
	// Arrange: a second descriptor holds the target's shared lock, as a shim
	// that inherited it does.
	f := newDiscardFixture(t)
	holder, err := os.Open(f.target)
	if err != nil {
		t.Fatalf("open the target: %v", err)
	}
	t.Cleanup(func() { holder.Close() })
	holdShared(t, holder)

	// Act.
	report, err := f.s.DiscardWorkspace(f.dir, f.id, false)

	// Assert.
	if err != nil {
		t.Fatalf("DiscardWorkspace: %v", err)
	}
	if len(report.Removed) != 1 || report.Removed[0].Path != f.warnings || !slices.Equal(report.Links, []string{f.warningsLink}) ||
		!slices.Equal(report.Held, []string{f.target}) {
		t.Fatalf("report = %+v, want %s held and only its unheld warnings file removed", report, f.target)
	}
	if !present(t, f.target) || !present(t, f.link) {
		t.Fatalf("a held family or its canonical link was removed")
	}
}

func TestDiscardWorkspaceJudgingOnlyRemovesNothing(t *testing.T) {
	// Arrange.
	f := newDiscardFixture(t)

	// Act.
	report, err := f.s.DiscardWorkspace(f.dir, f.id, true)

	// Assert.
	if err != nil {
		t.Fatalf("DiscardWorkspace: %v", err)
	}
	if len(report.Removed) != 2 || report.Removed[0].Path != f.target || report.Removed[1].Path != f.warnings || len(report.Links) != 2 {
		t.Fatalf("report = %+v, want the target, its warnings file and both links judged removable", report)
	}
	if !present(t, f.target) || !present(t, f.link) {
		t.Fatalf("a judgement removed the target or its canonical link")
	}
}

func TestDiscardWorkspaceSaysWhetherItsFilesWereTallied(t *testing.T) {
	bound := func(string) {}
	cases := []struct {
		name          string
		tally         func(string)
		judgeOnly     bool
		wantUntallied bool
		wantRemoved   bool
	}{
		{name: "the storage sweep's process binds no tally, and its discard goes ahead", wantUntallied: true, wantRemoved: true},
		{name: "a process that binds one", tally: bound, wantRemoved: true},
		{name: "a judgement removes nothing, so leaves nothing untallied", judgeOnly: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			f := newDiscardFixture(t)
			f.s.BindBeforePrune(tc.tally)

			// Act.
			report, err := f.s.DiscardWorkspace(f.dir, f.id, tc.judgeOnly)

			// Assert.
			if err != nil || report.Untallied != tc.wantUntallied || len(report.Removed) != 2 || len(report.Links) != 2 {
				t.Fatalf("DiscardWorkspace = (%+v, %v), want both files and links reported and untallied=%v", report, err, tc.wantUntallied)
			}
			for _, path := range []string{f.target, f.warnings, f.link, f.warningsLink} {
				if present(t, path) == tc.wantRemoved {
					t.Errorf("%s removed = %v, want %v", path, !tc.wantRemoved, tc.wantRemoved)
				}
			}
		})
	}
}

func TestDiscardWorkspaceThatRemovesNothingIsNotUntallied(t *testing.T) {
	// Arrange: a workspace with no file, in a process that binds no tally.
	s, _ := testSurfaces(t)

	// Act.
	report, err := s.DiscardWorkspace(t.TempDir(), "0123456789abcdef", false)

	// Assert.
	if err != nil || len(report.Removed) != 0 || report.Untallied {
		t.Fatalf("DiscardWorkspace = (%+v, %v), want nothing removed and nothing untallied", report, err)
	}
}

func TestDiscardWorkspaceKeepsALinkNamingSomethingElse(t *testing.T) {
	// Arrange: the canonical link is re-pointed at a file that is not removed.
	f := newDiscardFixture(t)
	elsewhere := filepath.Join(t.TempDir(), "kept.log")
	if err := os.WriteFile(elsewhere, nil, 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := replaceLink(f.link, elsewhere); err != nil {
		t.Fatalf("re-point the link: %v", err)
	}

	// Act.
	report, err := f.s.DiscardWorkspace(f.dir, f.id, false)

	// Assert.
	if err != nil {
		t.Fatalf("DiscardWorkspace: %v", err)
	}
	if !slices.Equal(report.Links, []string{f.warningsLink}) || !present(t, f.link) {
		t.Fatalf("Links = %v; a link naming a file that was not removed must stay", report.Links)
	}
}

func TestARecordAfterADiscardOpensAFreshTargetAndLink(t *testing.T) {
	// Arrange.
	f := newDiscardFixture(t)
	if _, err := f.s.DiscardWorkspace(f.dir, f.id, false); err != nil {
		t.Fatalf("DiscardWorkspace: %v", err)
	}

	// Act.
	log, err := f.s.Workspace(f.dir)
	if err != nil {
		t.Fatalf("Workspace: %v", err)
	}
	log.Info("daemon.workspace.later", "later", nil)

	// Assert: only the later record is readable through the link.
	records := workspaceRecords(t, f.dir, "daemon")
	if !hasOperation(records, "daemon.workspace.later") || hasOperation(records, "daemon.workspace.opened") {
		t.Fatalf("records after the discard = %v, want only the later one", records)
	}
}

func TestDiscardWorkspaceOfAGoneDirectoryRemovesItsTargets(t *testing.T) {
	// Arrange: the workspace's directory is removed, as an expired worktree's is.
	f := newDiscardFixture(t)
	if err := os.RemoveAll(f.dir); err != nil {
		t.Fatalf("remove the workspace directory: %v", err)
	}

	// Act.
	report, err := f.s.DiscardWorkspace(f.dir, f.id, false)

	// Assert.
	if err != nil {
		t.Fatalf("DiscardWorkspace: %v", err)
	}
	if len(report.Removed) != 2 || len(report.Links) != 0 || present(t, f.target) || present(t, f.warnings) {
		t.Fatalf("report = %+v, want the target and its warnings file removed and no link named", report)
	}
}

func TestDiscardWorkspaceRefusals(t *testing.T) {
	cases := []struct {
		name    string
		id      string
		arrange func(s *surfaces)
		want    error
	}{
		{name: "no workspace id", id: "", arrange: func(*surfaces) {}},
		{name: "closed surfaces", id: "0123456789abcdef", arrange: func(s *surfaces) { s.Close() }, want: errSurfacesClosed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			s, _ := testSurfaces(t)
			tc.arrange(s)

			// Act.
			_, err := s.DiscardWorkspace(t.TempDir(), tc.id, false)

			// Assert.
			if err == nil || (tc.want != nil && !errors.Is(err, tc.want)) {
				t.Fatalf("DiscardWorkspace = %v, want a refusal (%v)", err, tc.want)
			}
		})
	}
}

func TestDiscardWorkspaceRunsTheBeforePruneFunctionBeforeItRemoves(t *testing.T) {
	tests := []struct {
		name        string
		judgeOnly   bool
		wantReasons []string
	}{
		{name: "a discard tallies its files first", wantReasons: []string{"discard"}},
		{name: "judging only removes nothing, so tallies nothing", judgeOnly: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			f := newDiscardFixture(t)
			var reasons []string
			existed := false
			f.s.BindBeforePrune(func(reason string) {
				reasons = append(reasons, reason)
				existed = present(t, f.target)
				// The function runs with no lock of the surfaces held: it logs.
				f.s.Global().Info("daemon.dlog.test", "tallied", nil)
			})

			// Act.
			if _, err := f.s.DiscardWorkspace(f.dir, f.id, tt.judgeOnly); err != nil {
				t.Fatalf("DiscardWorkspace: %v", err)
			}

			// Assert.
			if !slices.Equal(reasons, tt.wantReasons) || (len(reasons) > 0 && !existed) {
				t.Fatalf("before-prune ran with %v, the target existing %v; want %v, before the target went", reasons, existed, tt.wantReasons)
			}
		})
	}
}
