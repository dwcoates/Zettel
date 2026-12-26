package discover

import (
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"
)

// THE DIRECTORY MTIMES THESE SUBJECTS DEPEND ON ARE SET EXPLICITLY, never left
// to the filesystem's own clock. The probe's whole decision is "did this
// directory's mtime move since I last enumerated it", and a filesystem whose
// timestamp granularity swallowed a write inside one tick would make a subject
// about the CHANGED arm pass or fail on the host's clock rather than on the
// code. bumpDir states the change the subject is about; holdDir states the
// absence of one.
func bumpDir(t *testing.T, dir string, by time.Duration) {
	t.Helper()
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("stat %s: %v", dir, err)
	}
	stamp := info.ModTime().Add(by)
	if err := os.Chtimes(dir, stamp, stamp); err != nil {
		t.Fatalf("stamping %s: %v", dir, err)
	}
}

// holdDir restores a directory to the mtime it had before, which is what a
// filesystem whose granularity did not notice the write looks like — and the
// exact condition the "unchanged directory is not re-enumerated" subject needs.
func holdDir(t *testing.T, dir string) func() {
	t.Helper()
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("stat %s: %v", dir, err)
	}
	stamp := info.ModTime()
	return func() {
		t.Helper()
		if err := os.Chtimes(dir, stamp, stamp); err != nil {
			t.Fatalf("restoring the mtime of %s: %v", dir, err)
		}
	}
}

// probeAll looks at every candidate directory, and enumerates the ones whose
// mtime moved: what becomes of a directory nothing reports.
func probeAll(d *Discoverer) []ChangedDir {
	dirs := map[string]bool{}
	for _, dir := range d.Dirs() {
		dirs[dir] = false
	}
	changed, _ := d.ScanChanged(dirs)
	return changed
}

// reported enumerates the directories the kernel named.
func reported(d *Discoverer, dirs ...string) []ChangedDir {
	named := map[string]bool{}
	for _, dir := range dirs {
		named[Normalize(dir)] = true
	}
	changed, _ := d.ScanChanged(named)
	return changed
}

// paths names the targets of one enumeration, relative to base.
func paths(t *testing.T, base string, targets []Target) []string {
	t.Helper()
	out := []string{}
	for _, target := range targets {
		rel, err := filepath.Rel(Normalize(base), target.Path)
		if err != nil {
			t.Fatalf("naming %s under %s: %v", target.Path, base, err)
		}
		out = append(out, rel)
	}
	return out
}

// probed flattens one probe's changed directories into the targets they held.
func probed(changed []ChangedDir) []Target {
	var out []Target
	for _, dir := range changed {
		out = append(out, dir.Targets...)
	}
	return out
}

func TestChangeProbeFindsANewFileInAKnownProjectDirectory(t *testing.T) {
	// Arrange: one scan has already enumerated the project directory, so it is
	// a probe candidate at the mtime it had then.
	d, base, _, _ := fixture(t, "config-a/projects/proj/sess-1.jsonl")
	d.Scan()
	project := filepath.Join(base, "config-a", "projects", "proj")
	write(t, filepath.Join(project, "sess-2.jsonl"))
	bumpDir(t, project, time.Second)

	// Act: one look, with no rescan in between.
	got := find(t, probed(probeAll(d)), "sess-2.jsonl")

	// Assert.
	if got.SessionID != "sess-2" {
		t.Fatalf("target = %+v, want the newly written transcript identified sess-2", got)
	}
}

func TestChangeProbeFindsATranscriptInABrandNewProjectDirectory(t *testing.T) {
	// Arrange: the fresh-workspace case the realtest caught — the project
	// directory itself did not exist when the last scan ran.
	d, base, _, _ := fixture(t, "config-a/projects/proj/sess-1.jsonl")
	d.Scan()
	projects := filepath.Join(base, "config-a", "projects")
	write(t, filepath.Join(projects, "fresh", "sess-9.jsonl"))
	bumpDir(t, projects, time.Second)

	// Act.
	got := find(t, probed(probeAll(d)), "sess-9.jsonl")

	// Assert.
	if got.SessionID != "sess-9" {
		t.Fatalf("target = %+v, want the fresh workspace's first transcript", got)
	}
}

func TestChangeProbeDoesNotEnumerateAnUnchangedDirectory(t *testing.T) {
	// Arrange: a file appears, but the directory's mtime does not move — which
	// is the only fact the probe is allowed to act on. A probe that re-globbed
	// regardless would find it, and would be the blanket per-second rescan this
	// design exists to avoid.
	d, base, _, _ := fixture(t, "config-a/projects/proj/sess-1.jsonl")
	d.Scan()
	project := filepath.Join(base, "config-a", "projects", "proj")
	restore := holdDir(t, project)
	write(t, filepath.Join(project, "sess-2.jsonl"))
	restore()

	// Act.
	changed := probeAll(d)

	// Assert.
	if len(changed) != 0 {
		t.Fatalf("the probe enumerated %d unchanged director(ies): %+v", len(changed), changed)
	}
}

func TestChangeProbeSkipsAVanishedDirectoryWithoutAnErrorRecord(t *testing.T) {
	// Arrange: a spool tree is scanned, then deleted — which is what a reaped
	// task looks like, and is ordinary rather than a fault.
	d, base, _, logs := fixture(t, "spool/claude-501/proj/sess-1/tasks/b1.output")
	d.Scan()
	if err := os.RemoveAll(filepath.Join(base, "spool", "claude-501")); err != nil {
		t.Fatalf("removing the spool tree: %v", err)
	}

	// Act.
	probeAll(d)

	// Assert: the vanishing states nothing at all.
	records := parseLogLines(t, logs.Lines())
	for _, level := range []string{"warn", "error"} {
		if got := opsAt(records, "discover-change", level); len(got) != 0 {
			t.Fatalf("a vanished directory wrote %d discover-change record(s) at %s: %+v", len(got), level, got)
		}
	}
}

func TestChangeProbeForgetsAVanishedDirectory(t *testing.T) {
	// Arrange.
	d, base, _, _ := fixture(t, "spool/claude-501/proj/sess-1/tasks/b1.output")
	d.Scan()
	tasks := Normalize(filepath.Join(base, "spool", "claude-501", "proj", "sess-1", "tasks"))
	if err := os.RemoveAll(tasks); err != nil {
		t.Fatalf("removing the tasks directory: %v", err)
	}

	// Act.
	probeAll(d)

	// Assert: a directory that is gone stops costing a stat every poll.
	if _, known := d.probed[tasks]; known {
		t.Fatalf("the vanished tasks directory is still a probe candidate")
	}
}

func TestChangeProbeForgetsADirectoryWhoseParentIsAFileNow(t *testing.T) {
	// Arrange.
	d, base, _, logs := fixture(t, "config-a/projects/proj/sess-1/subagents/agent-a0.jsonl")
	d.Scan()
	session := Normalize(filepath.Join(base, "config-a/projects/proj/sess-1"))
	must(t, os.RemoveAll(session))
	must(t, os.WriteFile(session, nil, 0o644))

	// Act.
	_, unread := d.ScanChanged(map[string]bool{filepath.Join(session, "subagents"): true})

	// Assert: it is gone like any other, and not a directory nobody may read.
	if len(unread) != 0 || d.IsCandidate(filepath.Join(session, "subagents")) {
		t.Fatalf("%v is to be looked at again, want the directory forgotten", unread)
	}
	if got := opsAt(parseLogLines(t, logs.Lines()), "discover-change", "warn"); len(got) != 0 {
		t.Fatalf("a directory that is gone was stated: %+v", got)
	}
}

func TestChangeProbeFindsANewSpoolInAKnownTasksDirectory(t *testing.T) {
	// Arrange.
	d, base, _, _ := fixture(t, "spool/claude-501/proj/sess-1/tasks/b1.output")
	d.Scan()
	tasks := filepath.Join(base, "spool", "claude-501", "proj", "sess-1", "tasks")
	write(t, filepath.Join(tasks, "b2.output"))
	bumpDir(t, tasks, time.Second)

	// Act.
	got := find(t, probed(probeAll(d)), "b2.output")

	// Assert.
	if got.TaskID != "b2" {
		t.Fatalf("target = %+v, want the newly written spool b2", got)
	}
}

func TestChangeProbeStatesEveryTickAtDebug(t *testing.T) {
	// Arrange: a probe that found nothing at all.
	d, _, _, logs := fixture(t, "config-a/projects/proj/sess-1.jsonl")
	d.Scan()
	logs.Reset()

	// Act.
	probeAll(d)

	// Assert: the per-tick record exists and is debug, so a 1Hz probe never
	// contributes a line to a normal-verbosity log.
	got := opsAt(parseLogLines(t, logs.Lines()), "discover-change", "")
	if len(got) != 1 {
		t.Fatalf("one probe wrote %d discover-change record(s), want exactly one", len(got))
	}
	if got[0].Level != "debug" {
		t.Fatalf("the per-tick probe record is level %q, want debug", got[0].Level)
	}
}

func TestChangeProbeStatesAnUnreadableDirectoryOnce(t *testing.T) {
	// Arrange: a directory that is REAL and cannot be read is not a vanishing:
	// every file under it waits, which is a fault an operator has to see, stated
	// once rather than once per look.
	if os.Geteuid() == 0 {
		t.Skip("root reads a 0o000 directory, so the refusal this subject needs cannot be staged")
	}
	d, base, _, logs := fixture(t, "config-a/projects/proj/sess-1.jsonl")
	d.Scan()
	project := filepath.Join(base, "config-a", "projects", "proj")
	if err := os.Chmod(project, 0o000); err != nil {
		t.Fatalf("chmod %s: %v", project, err)
	}
	t.Cleanup(func() { _ = os.Chmod(project, 0o755) })
	bumpDir(t, project, time.Second)

	// Act: two ticks of the same standing condition.
	probeAll(d)
	probeAll(d)

	// Assert.
	rec := requireOnceIn(t, parseLogLines(t, logs.Lines()), "discover-change", "warn")
	if got := ctxString(t, rec, "path"); got != Normalize(project) {
		t.Fatalf("the refusal names path %q, want the unreadable directory %q", got, Normalize(project))
	}
}

func TestAReportedDirectoryThatCannotBeReadIsAnsweredUnread(t *testing.T) {
	// Arrange: a reported directory with a new file in it that nobody may read.
	if os.Geteuid() == 0 {
		t.Skip("root reads a 0o000 directory, so the refusal this subject needs cannot be staged")
	}
	d, base, _, _ := fixture(t, "config-a/projects/proj/sess-1.jsonl")
	d.NoteScanned(d.Scan())
	project := filepath.Join(base, "config-a", "projects", "proj")
	if err := os.WriteFile(filepath.Join(project, "sess-2.jsonl"), nil, 0o644); err != nil {
		t.Fatalf("writing the new transcript: %v", err)
	}
	if err := os.Chmod(project, 0o000); err != nil {
		t.Fatalf("chmod %s: %v", project, err)
	}
	t.Cleanup(func() { _ = os.Chmod(project, 0o755) })
	named := map[string]bool{Normalize(project): true}

	// Act: one look while it is unreadable, and one after.
	refused, unread := d.ScanChanged(named)
	if err := os.Chmod(project, 0o755); err != nil {
		t.Fatalf("chmod %s: %v", project, err)
	}
	read, stillUnread := d.ScanChanged(named)

	// Assert.
	if len(refused) != 0 || !slices.Equal(unread, []string{Normalize(project)}) {
		t.Fatalf("the unreadable directory answered %v with %v unread, want nothing found and itself unread", refused, unread)
	}
	if got := paths(t, project, probed(read)); !slices.Equal(got, []string{"sess-2.jsonl"}) || len(stillUnread) != 0 {
		t.Fatalf("once readable it answered %v with %v unread, want its new transcript and none", got, stillUnread)
	}
}

func TestScanRegistersTheProjectsRootItself(t *testing.T) {
	// Arrange: a config root whose projects directory holds nothing yet. It has
	// no match to be registered from, and it is precisely where a fresh
	// workspace's first directory appears.
	d, base, _, _ := fixture(t)
	projects := filepath.Join(base, "config-a", "projects")
	if err := os.MkdirAll(projects, 0o755); err != nil {
		t.Fatalf("creating %s: %v", projects, err)
	}

	// Act.
	d.Scan()

	// Assert.
	if _, known := d.probed[Normalize(projects)]; !known {
		t.Fatalf("the projects root is not a probe candidate; candidates were %v", sortedDirs(d.probed))
	}
}

func TestScanDoesNotRestampADirectoryTheProbeHasNotEnumerated(t *testing.T) {
	// Arrange: a file appears after the scan globbed the directory. The rescan
	// that runs next must not overwrite the probe's memory with the mtime the
	// change already moved to — that would erase the very change the probe
	// exists to notice.
	d, base, _, _ := fixture(t, "config-a/projects/proj/sess-1.jsonl")
	d.Scan()
	project := filepath.Join(base, "config-a", "projects", "proj")
	write(t, filepath.Join(project, "sess-2.jsonl"))
	bumpDir(t, project, time.Second)

	// Act: a second full scan, then the probe.
	d.Scan()
	got := find(t, probed(probeAll(d)), "sess-2.jsonl")

	// Assert.
	if got.SessionID != "sess-2" {
		t.Fatalf("target = %+v, want the transcript the intervening scan must not have hidden", got)
	}
}

func TestAReportedDirectoryIsEnumeratedWhateverItsMtime(t *testing.T) {
	// Arrange: a write the filesystem's timestamps did not notice.
	d, base, _, _ := fixture(t, "config-a/projects/proj/sess-1.jsonl")
	d.Scan()
	project := filepath.Join(base, "config-a", "projects", "proj")
	restore := holdDir(t, project)
	write(t, filepath.Join(project, "sess-2.jsonl"))
	restore()

	// Act.
	got := find(t, probed(reported(d, project)), "sess-2.jsonl")

	// Assert.
	if got.SessionID != "sess-2" {
		t.Fatalf("target = %+v, want the transcript the kernel reported", got)
	}
}

// TestAReportedDirectoryAnswersOnlyWhatIsNewInIt pins what an enumeration
// classifies. Each row's directory is reported after the row's change to it.
func TestAReportedDirectoryAnswersOnlyWhatIsNewInIt(t *testing.T) {
	const project = "config-a/projects/proj"
	tests := []struct {
		name   string
		change func(t *testing.T, d *Discoverer, dir string)
		want   []string
	}{
		{
			name:   "nothing new",
			change: func(*testing.T, *Discoverer, string) {},
			want:   []string{},
		},
		{
			name: "one new file beside the scanned one",
			change: func(t *testing.T, _ *Discoverer, dir string) {
				write(t, filepath.Join(dir, "sess-2.jsonl"))
			},
			want: []string{project + "/sess-2.jsonl"},
		},
		{
			name: "a name no target can have",
			change: func(t *testing.T, _ *Discoverer, dir string) {
				write(t, filepath.Join(dir, "notes.txt"))
			},
			want: []string{},
		},
		{
			name: "a directory made and filled at once",
			change: func(t *testing.T, _ *Discoverer, dir string) {
				write(t, filepath.Join(dir, "sess-1", "subagents", "agent-a1.meta.json"))
				write(t, filepath.Join(dir, "sess-1", "subagents", "agent-a1.jsonl"))
			},
			want: []string{project + "/sess-1/subagents/agent-a1.jsonl"},
		},
		{
			name: "a name used again after an enumeration saw it gone",
			change: func(t *testing.T, d *Discoverer, dir string) {
				if err := os.Remove(filepath.Join(dir, "sess-1.jsonl")); err != nil {
					t.Fatalf("removing the transcript: %v", err)
				}
				reported(d, dir)
				write(t, filepath.Join(dir, "sess-1.jsonl"))
			},
			want: []string{project + "/sess-1.jsonl"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			d, base, _, _ := fixture(t, project+"/sess-1.jsonl")
			d.NoteScanned(d.Scan())
			dir := filepath.Join(base, project)
			tt.change(t, d, dir)

			// Act.
			got := paths(t, base, probed(reported(d, dir)))

			// Assert.
			if !slices.Equal(got, tt.want) {
				t.Fatalf("targets = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestADirectoryNoEnumerationKnowsIsNotEnumerated(t *testing.T) {
	// Arrange.
	d, base, _, _ := fixture(t, "config-a/projects/proj/sess-1.jsonl")
	d.Scan()
	stranger := filepath.Join(base, "elsewhere")
	write(t, filepath.Join(stranger, "sess-2.jsonl"))

	// Act.
	changed := reported(d, stranger)

	// Assert.
	if len(changed) != 0 {
		t.Fatalf("changed = %+v, want nothing of a directory that is no candidate", changed)
	}
}

// TestNoteScannedNamesTheDirectoriesWhoseChangeNothingLookedAt pins the finding
// the rescan warns of: a file in a directory enumerated before, which no
// enumeration saw.
func TestNoteScannedNamesTheDirectoriesWhoseChangeNothingLookedAt(t *testing.T) {
	const project = "config-a/projects/proj"
	tests := []struct {
		name  string
		after func(t *testing.T, d *Discoverer, dir string)
		want  bool
	}{
		{name: "the same files again", after: func(*testing.T, *Discoverer, string) {}},
		{
			name: "a new file no enumeration saw",
			after: func(t *testing.T, _ *Discoverer, dir string) {
				write(t, filepath.Join(dir, "sess-2.jsonl"))
			},
			want: true,
		},
		{
			name: "a new file an enumeration saw",
			after: func(t *testing.T, d *Discoverer, dir string) {
				write(t, filepath.Join(dir, "sess-2.jsonl"))
				reported(d, dir)
			},
		},
		{
			name: "a new transcript held for its meta file",
			after: func(t *testing.T, _ *Discoverer, dir string) {
				write(t, filepath.Join(dir, "sess-1", "subagents", "agent-a1.jsonl"))
			},
		},
		{
			name: "a forgotten file that is back and no enumeration saw",
			after: func(_ *testing.T, d *Discoverer, dir string) {
				d.Forget(filepath.Join(Normalize(dir), "sess-1.jsonl"))
			},
			want: true,
		},
		{
			name: "a forgotten file that is back and an enumeration saw",
			after: func(_ *testing.T, d *Discoverer, dir string) {
				d.Forget(filepath.Join(Normalize(dir), "sess-1.jsonl"))
				reported(d, dir)
			},
		},
		{
			name: "a forgotten link that still leads nowhere",
			after: func(t *testing.T, d *Discoverer, dir string) {
				at := filepath.Join(Normalize(dir), "sess-2.jsonl")
				link(t, at+".away", at)
				reported(d, dir)
				d.Forget(at)
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			d, base, _, _ := fixture(t, project+"/sess-1.jsonl")
			first := d.NoteScanned(d.Scan())
			dir := filepath.Join(base, project)
			tt.after(t, d, dir)

			// Act.
			unseen := d.NoteScanned(d.Scan())

			// Assert.
			if len(first) != 0 {
				t.Fatalf("the first scan named %v; no directory had been enumerated before it", first)
			}
			want := []string{}
			if tt.want {
				want = append(want, Normalize(dir))
			}
			if !slices.Equal(unseen, want) {
				t.Fatalf("unseen = %v, want %v", unseen, want)
			}
		})
	}
}

// TestAForgottenNameIsClassifiedAgain: the file was found gone and is back before
// its directory was enumerated without it.
func TestAForgottenNameIsClassifiedAgain(t *testing.T) {
	// Arrange.
	const project = "config-a/projects/proj"
	d, base, _, _ := fixture(t, project+"/sess-1.jsonl", project+"/sess-2.jsonl")
	d.NoteScanned(d.Scan())
	dir := Normalize(filepath.Join(base, project))
	if got := probed(reported(d, dir)); len(got) != 0 {
		t.Fatalf("the enumeration answered %v before anything was forgotten, want nothing", got)
	}

	// Act.
	d.Forget(filepath.Join(dir, "sess-2.jsonl"))
	first, second := probed(reported(d, dir)), probed(reported(d, dir))

	// Assert: its neighbor is not, and it is not either from then on.
	if got := paths(t, dir, first); !slices.Equal(got, []string{"sess-2.jsonl"}) {
		t.Fatalf("the enumeration answered %v, want the forgotten transcript alone", got)
	}
	if len(second) != 0 {
		t.Fatalf("the enumeration after it answered %v, want nothing", second)
	}
}

// TestForgettingANameNoEnumerationKnowsTeachesNothing: what takes the name is a
// change like any other.
func TestForgettingANameNoEnumerationKnowsTeachesNothing(t *testing.T) {
	// Arrange.
	const project = "config-a/projects/proj"
	d, base, _, _ := fixture(t, project+"/sess-1.jsonl")
	dir := Normalize(filepath.Join(base, project))
	at := filepath.Join(dir, "sess-2.jsonl")

	// Act: before its directory was listed at all, and after.
	d.Forget(at)
	d.NoteScanned(d.Scan())
	d.Forget(at)

	// Assert: a link that leads nowhere is the one thing a forgotten name excuses.
	link(t, at+".away", at)
	if unseen := d.NoteScanned(d.Scan()); !slices.Equal(unseen, []string{dir}) {
		t.Fatalf("the scan named %v, want the directory whose new file nothing looked at", unseen)
	}
}

// TestALinkToAHeldTranscriptIsClassifiedOnce: the transcript waits for its meta
// file by its own name, and when it goes the link's directory has not changed.
func TestALinkToAHeldTranscriptIsClassifiedOnce(t *testing.T) {
	// Arrange: a spool beside the link has its directory be a candidate.
	const transcript = "config-a/projects/proj/sess-1/subagents/agent-a1.jsonl"
	const tasks = "spool/claude-501/slug/run-1/tasks"
	d, base, _, _ := fixture(t, transcript, tasks+"/b1.output")
	d.NoteScanned(d.Scan())
	linkSpool("a1")(t, base)
	dir := filepath.Join(base, tasks)
	if got := probed(reported(d, dir)); len(got) != 1 || !got[0].MetaMissing {
		t.Fatalf("the enumeration answered %+v, want the held transcript the link leads to", got)
	}

	// Act.
	again := probed(reported(d, dir))
	must(t, os.Remove(filepath.Join(base, transcript)))
	unseen := d.NoteScanned(d.Scan())

	// Assert.
	if len(again) != 0 {
		t.Fatalf("the enumeration answered %+v again, want nothing", again)
	}
	if len(unseen) != 0 {
		t.Fatalf("the scan named %v, want nothing: no directory gained a name", unseen)
	}
}

// TestAScanThatCouldNotReadADirectoryTeachesNothingOfIt: it answers what the
// directory held when it was last listed, and an enumeration has seen it since.
func TestAScanThatCouldNotReadADirectoryTeachesNothingOfIt(t *testing.T) {
	// Arrange: a transcript is deleted and the directory enumerated, and then
	// the scan cannot list it.
	const project = "config-a/projects/proj"
	d, base, _, _ := fixture(t, project+"/sess-1.jsonl", project+"/sess-2.jsonl")
	disk := watch(d)
	d.NoteScanned(d.Scan())
	dir := Normalize(filepath.Join(base, project))
	reported(d, dir)
	deleted := filepath.Join(dir, "sess-2.jsonl")
	must(t, os.Remove(deleted))
	reported(d, dir)
	disk.RefuseList[dir] = syscall.ENFILE

	// Act.
	unseen := d.NoteScanned(d.Scan())

	// Assert: no change is owed, and the name is new when it is used again.
	if len(unseen) != 0 {
		t.Fatalf("the scan named %v, want nothing of a directory it could not read", unseen)
	}
	write(t, deleted)
	if got := paths(t, dir, probed(reported(d, dir))); !slices.Equal(got, []string{"sess-2.jsonl"}) {
		t.Fatalf("the enumeration answered %v, want the transcript made again", got)
	}
}

func TestUnreadIsEverythingUnderADirectoryTheLastScanCouldNotRead(t *testing.T) {
	// Arrange.
	d, base, _, _ := fixture(t, everyShape...)
	disk := watch(d)
	project := Normalize(filepath.Join(base, "config-a/projects/proj"))
	tests := []struct {
		name string
		path string
		want bool
	}{
		{name: "a file in it", path: filepath.Join(project, "new.jsonl"), want: true},
		{name: "a file in a directory under it that no scan met", path: filepath.Join(project, "new", "subagents", "agent-x.jsonl"), want: true},
		{name: "a file beside it", path: project + "-2/new.jsonl"},
	}
	disk.RefuseStat[project] = syscall.ENFILE
	d.Scan()
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act, Assert.
			if got := d.Unread(tt.path); got != tt.want {
				t.Fatalf("Unread(%s) = %t, want %t", tt.path, got, tt.want)
			}
		})
	}
	clear(disk.RefuseStat)
	d.Scan()
	if path := tests[0].path; d.Unread(path) {
		t.Fatalf("Unread(%s) after a scan that read everything", path)
	}
}

// heldSubagent lays down a subagent's transcript in a directory already
// enumerated, reports the directory, and answers the transcript's path.
func heldSubagent(t *testing.T, d *Discoverer, base string) string {
	t.Helper()
	dir := filepath.Join(base, "config-a/projects/proj/sess-1/subagents")
	write(t, filepath.Join(dir, "agent-a1.jsonl"))
	got := find(t, probed(reported(d, dir)), "agent-a1.jsonl")
	if !got.MetaMissing {
		t.Fatalf("target = %+v, want it held for its meta file", got)
	}
	return got.Path
}

func TestAHoldFoundAtOnceIsNotStated(t *testing.T) {
	// Arrange.
	d, base, _, logs := fixture(t, "config-a/projects/proj/sess-1/subagents/agent-a0.jsonl",
		"config-a/projects/proj/sess-1/subagents/agent-a0.meta.json")
	d.Scan()

	// Act.
	path := heldSubagent(t, d, base)

	// Assert: it waits for its meta file by name, and nobody is warned.
	if got := opsAt(parseLogLines(t, logs.Lines()), "discover-meta", "warn"); len(got) != 0 {
		t.Fatalf("a hold found at once was stated: %+v", got)
	}
	meta := filepath.Join(filepath.Dir(path), "agent-a1.meta.json")
	if got := d.UnstatedHolds()[meta]; got != path {
		t.Fatalf("UnstatedHolds()[%s] = %q, want %q", meta, got, path)
	}
}

func TestAHeldTranscriptIsAnsweredOnceItsMetaFileIsThere(t *testing.T) {
	tests := []struct {
		name string
		find func(d *Discoverer, path string) []Target
	}{
		{name: "by its directory's report", find: func(d *Discoverer, path string) []Target { return probed(reported(d, filepath.Dir(path))) }},
		{name: "by a second look", find: func(d *Discoverer, _ string) []Target { return d.RecheckHolds() }},
		{name: "by the meta file's own report", find: func(d *Discoverer, path string) []Target {
			target, ok := d.LookAt(path)
			if !ok {
				return nil
			}
			return []Target{target}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			d, base, _, logs := fixture(t, "config-a/projects/proj/sess-1/subagents/agent-a0.jsonl",
				"config-a/projects/proj/sess-1/subagents/agent-a0.meta.json")
			d.Scan()
			path := heldSubagent(t, d, base)
			write(t, filepath.Join(filepath.Dir(path), "agent-a1.meta.json"))

			// Act.
			got := find(t, tt.find(d, path), "agent-a1.jsonl")

			// Assert: it is readable, under its meta file's identity, and the
			// ordinary start of a subagent was no news.
			if got.MetaMissing || got.AgentID != "toolu_a1" {
				t.Fatalf("target = %+v, want it readable as toolu_a1", got)
			}
			if len(d.UnstatedHolds()) != 0 {
				t.Fatalf("holds = %v, want none left", d.UnstatedHolds())
			}
			for _, level := range []string{"info", "warn", "error"} {
				if got := opsAt(parseLogLines(t, logs.Lines()), "discover-meta", level); len(got) != 0 {
					t.Fatalf("discover-meta at %s = %+v, want none", level, got)
				}
			}
		})
	}
}

func TestAHoldASecondLookFindsStandingIsStatedOnce(t *testing.T) {
	// Arrange.
	d, base, _, logs := fixture(t, "config-a/projects/proj/sess-1/subagents/agent-a0.jsonl",
		"config-a/projects/proj/sess-1/subagents/agent-a0.meta.json")
	d.Scan()
	path := heldSubagent(t, d, base)

	// Act: the second look, then a rescan and another report of the same hold.
	released := d.RecheckHolds()
	d.Scan()
	reported(d, filepath.Dir(path))
	d.RecheckHolds()

	// Assert.
	if len(released) != 0 {
		t.Fatalf("released = %+v, want the transcript still held", released)
	}
	rec := requireOnceIn(t, parseLogLines(t, logs.Lines()), "discover-meta", "warn")
	if got := ctxString(t, rec, "path"); got != path {
		t.Fatalf("the hold names %q, want %q", got, path)
	}
}

func TestAHeldTranscriptThatWentBeforeItsHoldWasStatedSaysNothing(t *testing.T) {
	// Arrange.
	d, base, _, logs := fixture(t, "config-a/projects/proj/sess-1/subagents/agent-a0.jsonl",
		"config-a/projects/proj/sess-1/subagents/agent-a0.meta.json")
	d.Scan()
	path := heldSubagent(t, d, base)
	if err := os.Remove(path); err != nil {
		t.Fatalf("removing the transcript: %v", err)
	}

	// Act.
	released := d.RecheckHolds()

	// Assert.
	if len(released) != 0 || len(d.UnstatedHolds()) != 0 {
		t.Fatalf("released = %+v, holds = %v, want the transcript forgotten", released, d.UnstatedHolds())
	}
	if got := opsAt(parseLogLines(t, logs.Lines()), "discover-meta", "warn"); len(got) != 0 {
		t.Fatalf("a transcript that is gone was stated as held: %+v", got)
	}
}
