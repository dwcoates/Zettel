package discover

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"

	"zettel/shim-claude-sidecar/internal/disk/disktest"
	"zettel/shim-claude-sidecar/internal/logging"
	"zettel/shim-claude-sidecar/internal/readmeter/readmetertest"
)

// watch puts d on a watched disk under a settled clock (disktest.Settled).
func watch(d *Discoverer) *disktest.Watched {
	disk := disktest.Watch()
	d.files, d.now = disk, disktest.Settled
	return disk
}

// globScan is the full scan as it was before listings were kept: every shape
// globbed under every root on every pass. It is the ORACLE of what Scan finds,
// in which order, and of which directories it makes probe candidates.
func globScan(d *Discoverer) []Target {
	var out []Target
	seen := map[string]bool{}
	add := func(t Target, ok bool) {
		if ok && !seen[t.Path] {
			seen[t.Path] = true
			out = append(out, t)
		}
	}
	for _, root := range d.configRoots {
		projects := filepath.Join(root, "projects")
		d.registerDir(projects)
		entries, _ := os.ReadDir(projects)
		for _, entry := range entries {
			if entry.IsDir() {
				d.registerDir(filepath.Join(projects, entry.Name()))
			}
		}
		for _, pattern := range []string{
			filepath.Join(projects, "*", "*.jsonl"),
			filepath.Join(projects, "*", "*", "subagents", "agent-*.jsonl"),
			filepath.Join(projects, "*", "*", "subagents", "workflows", "wf_*", "journal.jsonl"),
			filepath.Join(projects, "*", "*", "subagents", "workflows", "wf_*", "agent-*.jsonl"),
		} {
			matches, _ := filepath.Glob(pattern)
			for _, match := range matches {
				d.registerAncestors(filepath.Dir(Normalize(match)), projects)
				add(d.Classify(match))
			}
		}
	}
	pattern := filepath.Join(d.spoolRoot, "*", "*", "tasks", "*.output")
	if uidDirs, _ := filepath.Glob(filepath.Join(d.spoolRoot, "claude-*")); len(uidDirs) > 0 || isSystemTemp(d.spoolRoot) {
		pattern = filepath.Join(d.spoolRoot, "claude-*", "*", "*", "tasks", "*.output")
	}
	matches, _ := filepath.Glob(pattern)
	for _, match := range matches {
		d.registerSpool(Normalize(match))
		add(d.Classify(match))
	}
	return out
}

// everyShape is a tree holding each shape under both roots, and beside them
// what is no target.
var everyShape = []string{
	"config-a/projects/proj/sess-1.jsonl",
	"config-a/projects/proj/sess-2.jsonl",
	"config-a/projects/proj/.jsonl",
	"config-a/projects/proj/notes.txt",
	"config-a/projects/proj/memory/index.md",
	"config-a/projects/proj/sess-1/tool-results/x.txt",
	"config-a/projects/proj/sess-1/subagents/agent-a1.jsonl",
	"config-a/projects/proj/sess-1/subagents/agent-a1.meta.json",
	"config-a/projects/proj/sess-1/subagents/agent-held.jsonl",
	"config-a/projects/proj/sess-1/subagents/other.jsonl",
	"config-a/projects/proj/sess-1/subagents/workflows/wf_1/journal.jsonl",
	"config-a/projects/proj/sess-1/subagents/workflows/wf_1/agent-w1.jsonl",
	"config-a/projects/proj/sess-1/subagents/workflows/wf_1/agent-w1.meta.json",
	"config-a/projects/proj/sess-1/subagents/workflows/other/journal.jsonl",
	"config-a/projects/alpha/sess-9.jsonl",
	"config-b/projects/proj/sess-3.jsonl",
	"config-b/projects/proj/sess-3/subagents/agent-b1.jsonl",
	"config-b/projects/proj/sess-3/subagents/agent-b1.meta.json",
}

// uidParentSpools and uidDirSpools are the two spellings of the spool root.
var (
	uidParentSpools = []string{
		"spool/claude-501/slug/run-1/tasks/b1.output",
		"spool/claude-501/slug/run-1/tasks/zz.output",
		"spool/claude-501/slug/run-1/tasks/b1.txt",
		"spool/claude-501/slug/run-1/other/b2.output",
		"spool/claude-502/slug/run-2/tasks/w1.output",
		"spool/elsewhere/slug/run-3/tasks/b3.output",
	}
	uidDirSpools = []string{
		"spool/slug/run-1/tasks/b1.output",
		"spool/slug/run-2/tasks/a1.output",
	}
)

// sameScan states that d answers what the oracle answers, over the same tree,
// and has the same probe candidates.
func sameScan(t *testing.T, d, oracle *Discoverer) []Target {
	t.Helper()
	got, want := d.Scan(), globScan(oracle)
	if !reflect.DeepEqual(pathsOf(got), pathsOf(want)) {
		t.Fatalf("scan answered\n%s\nthe globs answer\n%s", strings.Join(pathsOf(got), "\n"), strings.Join(pathsOf(want), "\n"))
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("scan answered targets %+v, the globs answer %+v", got, want)
	}
	if got, want := sortedDirs(d.probed), sortedDirs(oracle.probed); !slices.Equal(got, want) {
		t.Fatalf("the probe's candidates are\n%s\nthe globs' are\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	return got
}

func pathsOf(targets []Target) []string {
	out := []string{}
	for _, target := range targets {
		out = append(out, target.Path)
	}
	return out
}

// oracleOf is a second Discoverer over d's roots.
func oracleOf(d *Discoverer) *Discoverer {
	return New(d.configRoots, d.spoolRoot, logging.New(io.Discard, io.Discard).With(logging.Context{Component: "oracle"}))
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestScanFindsWhatTheGlobsFound(t *testing.T) {
	for name, spools := range map[string][]string{"the uid dir's parent": uidParentSpools, "the uid dir itself": uidDirSpools} {
		t.Run(name, func(t *testing.T) {
			// Arrange.
			d, _, _, _ := fixture(t, append(slices.Clone(everyShape), spools...)...)

			// Act and Assert.
			got := sameScan(t, d, oracleOf(d))
			if len(got) < len(spools) {
				t.Fatalf("the tree holds only %d targets, so it compares nothing", len(got))
			}
		})
	}
}

// TestScanFindsAChangeAsTheGlobsDo is the authority Scan keeps: after a first
// pass whose every listing is trusted, one change of each kind at each level
// is found by the very next pass.
func TestScanFindsAChangeAsTheGlobsDo(t *testing.T) {
	const proj, sess = "config-a/projects/proj/", "config-a/projects/proj/sess-1/"
	add := func(path string) func(*testing.T, string) {
		return func(t *testing.T, base string) { write(t, filepath.Join(base, path)) }
	}
	remove := func(path string) func(*testing.T, string) {
		return func(t *testing.T, base string) { must(t, os.RemoveAll(filepath.Join(base, path))) }
	}
	rename := func(from, to string) func(*testing.T, string) {
		return func(t *testing.T, base string) {
			must(t, os.Rename(filepath.Join(base, from), filepath.Join(base, to)))
		}
	}
	tests := []struct {
		name string
		// before arranges beside the common tree, and change is what the second
		// pass must find.
		before, change func(t *testing.T, base string)
		// unchanged says the change leaves the answer as it was.
		unchanged bool
	}{
		{name: "nothing", change: func(*testing.T, string) {}, unchanged: true},

		{name: "a new config root's projects", before: remove("config-b/projects"), change: add("config-b/projects/p/s.jsonl")},
		{name: "a new project", change: add("config-a/projects/new/s.jsonl")},
		{name: "a new session transcript", change: add(proj + "sess-new.jsonl")},
		{name: "a new session directory", change: add(proj + "sess-2/subagents/agent-n.jsonl")},
		{name: "a new subagent transcript", change: add(sess + "subagents/agent-n.jsonl")},
		{name: "a new workflow", change: add(sess + "subagents/workflows/wf_2/journal.jsonl")},
		{name: "a new workflow agent", change: add(sess + "subagents/workflows/wf_1/agent-n.jsonl")},
		{name: "a first subagents directory", before: remove(sess + "subagents"), change: add(sess + "subagents/agent-n.jsonl")},
		{name: "a new uid dir", change: add("spool/claude-9/slug/run/tasks/b9.output")},
		{name: "a new slug", change: add("spool/claude-501/new/run/tasks/b9.output")},
		{name: "a new spool session", change: add("spool/claude-501/slug/run-9/tasks/b9.output")},
		{name: "a new spool", change: add("spool/claude-501/slug/run-1/tasks/b9.output")},
		{name: "a first uid dir turns the root into a parent", before: remove("spool"), change: add("spool/claude-1/s/r/tasks/b.output")},

		{name: "a removed projects directory", change: remove("config-a/projects")},
		{name: "a removed project", change: remove("config-a/projects/proj")},
		{name: "a removed session transcript", change: remove(proj + "sess-2.jsonl")},
		{name: "a removed session directory", change: remove(proj + "sess-1")},
		{name: "a removed subagents directory", change: remove(sess + "subagents")},
		{name: "a removed subagent transcript", change: remove(sess + "subagents/agent-a1.jsonl")},
		{name: "a removed workflow", change: remove(sess + "subagents/workflows/wf_1")},
		{name: "a removed spool", change: remove("spool/claude-501/slug/run-1/tasks/b1.output")},
		{name: "a removed uid dir", change: remove("spool/claude-501")},

		{name: "a renamed project", change: rename("config-a/projects/proj", "config-a/projects/zeta")},
		{name: "a renamed session transcript", change: rename(proj+"sess-2.jsonl", proj+"sess-7.jsonl")},
		{name: "a renamed session directory", change: rename(proj+"sess-1", proj+"sess-7")},
		{name: "a renamed workflow", change: rename(sess+"subagents/workflows/wf_1", sess+"subagents/workflows/wf_7")},
		{name: "a renamed spool", change: rename("spool/claude-501/slug/run-1/tasks/b1.output", "spool/claude-501/slug/run-1/tasks/a7.output")},
		{name: "a renamed spool session", change: rename("spool/claude-501/slug/run-1", "spool/claude-501/slug/run-7")},
		{
			name:   "a directory replaced by another of its name",
			before: add("elsewhere/agent-other.jsonl"),
			change: func(t *testing.T, base string) {
				remove(sess+"subagents")(t, base)
				rename("elsewhere", sess+"subagents")(t, base)
			},
		},
		{
			name: "a directory replaced by a file",
			change: func(t *testing.T, base string) {
				remove(proj+"sess-1")(t, base)
				writeRaw(t, filepath.Join(base, proj, "sess-1"), []byte("x"))
			},
		},

		{
			name:   "a file added under a restored mtime",
			change: addUnderRestoredTime(sess+"subagents", "agent-n.jsonl"),
		},

		{name: "a meta that appears releases its transcript", change: add(sess + "subagents/agent-held.meta.json")},
		{name: "a meta that goes holds its transcript", change: remove(sess + "subagents/agent-a1.meta.json")},
		{
			name: "a meta rewritten in place",
			change: func(t *testing.T, base string) {
				writeRaw(t, filepath.Join(base, sess, "subagents/agent-a1.meta.json"), []byte(metaBody("toolu_zz")))
			},
		},
		{
			name: "a meta that names no call gains its call when the parent does",
			before: func(t *testing.T, base string) {
				skillSpawn(t, base)
			},
			change: func(t *testing.T, base string) {
				skillSpawn(t, base, "toolu_skill")
			},
		},

		{name: "a symlinked spool whose target appears", before: linkSpool("late"), change: add(sess + "subagents/agent-late.jsonl")},
		{name: "a symlinked spool whose target goes", before: linkSpool("a1"), change: remove(sess + "subagents/agent-a1.jsonl")},
		{name: "a symlinked project whose target appears", before: linkProject("late"), change: add("late/s.jsonl"), unchanged: true},
		{
			name: "a symlinked session directory that is pointed elsewhere",
			before: func(t *testing.T, base string) {
				link(t, filepath.Join(base, sess), filepath.Join(base, proj, "sess-link"))
			},
			change: func(t *testing.T, base string) {
				remove(proj+"sess-link")(t, base)
				link(t, filepath.Join(base, "config-b/projects/proj/sess-3"), filepath.Join(base, proj, "sess-link"))
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			d, base, _, _ := fixture(t, append(slices.Clone(everyShape), uidParentSpools...)...)
			if tt.before != nil {
				tt.before(t, base)
			}
			oracle := oracleOf(d)
			disk := watch(d)
			before := sameScan(t, d, oracle)
			disk.Forget()

			// Act.
			tt.change(t, base)
			after := sameScan(t, d, oracle)

			// Assert.
			if same := reflect.DeepEqual(before, after); same != tt.unchanged {
				t.Fatalf("the change left the answer unchanged = %t, want %t", same, tt.unchanged)
			}
		})
	}
}

// addUnderRestoredTime adds a file and puts its directory's mtime back, as an
// archive being unpacked does.
func addUnderRestoredTime(dir, name string) func(*testing.T, string) {
	return func(t *testing.T, base string) {
		restore := holdDir(t, filepath.Join(base, dir))
		write(t, filepath.Join(base, dir, name))
		restore()
	}
}

func link(t *testing.T, target, at string) {
	t.Helper()
	must(t, os.MkdirAll(filepath.Dir(at), 0o755))
	must(t, os.Symlink(target, at))
}

// linkSpool links an a* spool to the sidechain transcript of the same agent.
func linkSpool(agent string) func(*testing.T, string) {
	return func(t *testing.T, base string) {
		link(t, filepath.Join(base, "config-a/projects/proj/sess-1/subagents/agent-"+agent+".jsonl"),
			filepath.Join(base, "spool/claude-501/slug/run-1/tasks/a"+agent+".output"))
	}
}

func linkProject(target string) func(*testing.T, string) {
	return func(t *testing.T, base string) {
		link(t, filepath.Join(base, target), filepath.Join(base, "config-a/projects/linked"))
	}
}

func TestAnUnchangedTreeIsNeitherListedNorRead(t *testing.T) {
	// Arrange: a tree with a link and a subagent whose call is read out of its
	// parent.
	d, base, _, _ := fixture(t, append(slices.Clone(everyShape), uidParentSpools...)...)
	linkSpool("a1")(t, base)
	skillSpawn(t, base, "toolu_skill")
	disk := watch(d)
	first := d.Scan()
	disk.Forget()

	// Act.
	second := d.Scan()

	// Assert.
	if len(disk.Listed) != 0 || len(disk.Read) != 0 {
		t.Fatalf("a pass over an unchanged tree listed %v and read %v, want neither", disk.Listed, disk.Read)
	}
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("the unchanged tree's second answer %+v is not its first %+v", second, first)
	}
}

func TestOnlyAChangedDirectoryIsListed(t *testing.T) {
	// Arrange.
	d, base, _, _ := fixture(t, everyShape...)
	disk := watch(d)
	d.Scan()
	disk.Forget()
	project := filepath.Join(base, "config-a/projects/proj")
	write(t, filepath.Join(project, "sess-new.jsonl"))

	// Act.
	d.Scan()

	// Assert.
	if want := []string{Normalize(project)}; !slices.Equal(disk.Listed, want) {
		t.Fatalf("the pass listed %v, want only the directory that changed %v", disk.Listed, want)
	}
}

// TestAChangeInTheListingsOwnTickIsFound is the one change a stamp cannot
// show: the directory is changed after it is listed and its stamp does not
// move, because the filesystem's clock had not ticked.
func TestAChangeInTheListingsOwnTickIsFound(t *testing.T) {
	// Arrange.
	d, base, _, _ := fixture(t, "config-a/projects/proj/sess-1.jsonl")
	disk := watch(d)
	project := Normalize(filepath.Join(base, "config-a/projects/proj"))
	d.now = disk.Freeze(t, project)
	d.Scan()
	write(t, filepath.Join(project, "sess-2.jsonl"))

	// Act.
	got := d.Scan()

	// Assert.
	find(t, got, "sess-2.jsonl")
}

func TestADirectoryThatCannotBeReadKeepsItsTargets(t *testing.T) {
	const project = "config-a/projects/proj"
	tests := []struct {
		name string
		// at is the directory refused, and refused where its refusal goes.
		at      string
		refused func(disk *disktest.Watched) map[string]error
	}{
		{name: "a project that cannot be stat'ed", at: project, refused: func(d *disktest.Watched) map[string]error { return d.RefuseStat }},
		{name: "a changed project that cannot be listed", at: project, refused: func(d *disktest.Watched) map[string]error { return d.RefuseList }},
		{name: "a changed subagents directory that cannot be listed", at: project + "/sess-1/subagents", refused: func(d *disktest.Watched) map[string]error { return d.RefuseList }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: a file lands in the directory as it stops being readable.
			d, base, _, logs := fixture(t, everyShape...)
			disk := watch(d)
			before := d.Scan()
			dir := Normalize(filepath.Join(base, tt.at))
			write(t, filepath.Join(dir, "agent-new.jsonl"))
			tt.refused(disk)[dir] = syscall.ENFILE

			// Act: two passes under one condition, then one that can read again.
			d.Scan()
			during := d.Scan()
			clear(tt.refused(disk))
			after := d.Scan()

			// Assert.
			if !reflect.DeepEqual(during, before) {
				t.Fatalf("while unreadable the scan answered %v, want the last listing's %v", pathsOf(during), pathsOf(before))
			}
			stated := requireOnceIn(t, parseLogLines(t, logs.Lines()), "discover-scan", "warn")
			if got := ctxString(t, stated, "path"); got != dir {
				t.Fatalf("the failure names %q, want %q", got, dir)
			}
			requireOnceIn(t, parseLogLines(t, logs.Lines()), "discover-scan", "info")
			find(t, after, "agent-new.jsonl")
		})
	}
}

// TestAFailedDirectoryThatGoesEndsItsFailure: it is its parent's listing that
// shows it gone, and one that comes back unreadable is stated again.
func TestAFailedDirectoryThatGoesEndsItsFailure(t *testing.T) {
	// Arrange.
	d, base, _, logs := fixture(t, everyShape...)
	disk := watch(d)
	session := Normalize(filepath.Join(base, "config-a/projects/proj/sess-1"))
	disk.RefuseStat[filepath.Join(session, "subagents")] = syscall.EACCES
	d.Scan()
	must(t, os.Rename(session, session+"-away"))

	// Act.
	d.Scan()
	ended := opsAt(parseLogLines(t, logs.Lines()), "discover-scan", "info")
	must(t, os.Rename(session+"-away", session))
	d.Scan()

	// Assert.
	if len(ended) != 1 {
		t.Fatalf("the end of a gone directory's failure was stated %d time(s), want once", len(ended))
	}
	if got := opsAt(parseLogLines(t, logs.Lines()), "discover-scan", "warn"); len(got) != 2 {
		t.Fatalf("a directory unreadable twice over was stated %d time(s), want twice", len(got))
	}
}

func TestAFailureUnderAFailedDirectoryStands(t *testing.T) {
	// Arrange: a directory fails, and then the one above it does.
	d, base, _, logs := fixture(t, everyShape...)
	disk := watch(d)
	session := Normalize(filepath.Join(base, "config-a/projects/proj/sess-1"))
	disk.RefuseStat[filepath.Join(session, "subagents")] = syscall.EACCES
	d.Scan()
	disk.RefuseStat[session] = syscall.EACCES
	d.Scan()
	delete(disk.RefuseStat, session)

	// Act.
	d.Scan()

	// Assert: each was stated once, and only the upper one ended.
	records := parseLogLines(t, logs.Lines())
	if got := opsAt(records, "discover-scan", "warn"); len(got) != 2 {
		t.Fatalf("two unreadable directories were stated %d time(s), want once each", len(got))
	}
	if ended := requireOnceIn(t, records, "discover-scan", "info"); ctxString(t, ended, "path") != session {
		t.Fatalf("the failure of %q ended, want %q's", ctxString(t, ended, "path"), session)
	}
}

// TestAFailureBehindALinkStandsWhileTheLinkCannotBeAskedAbout: the directory a
// link leads to lies nowhere under the directory that holds the link.
func TestAFailureBehindALinkStandsWhileTheLinkCannotBeAskedAbout(t *testing.T) {
	// Arrange: the linked directory fails, and then the link's own does.
	d, base, _, logs := fixture(t, "config-a/projects/proj/sess-1.jsonl", "away/subagents/agent-x.jsonl")
	link(t, filepath.Join(base, "away"), filepath.Join(base, "config-a/projects/proj/sess-link"))
	disk := watch(d)
	away := Normalize(filepath.Join(base, "away"))
	project := Normalize(filepath.Join(base, "config-a/projects/proj"))
	disk.RefuseStat[away] = syscall.EACCES
	d.Scan()
	disk.RefuseStat[project] = syscall.EACCES
	d.Scan()
	delete(disk.RefuseStat, project)

	// Act.
	d.Scan()

	// Assert: each was stated once, and only the project's ended.
	records := parseLogLines(t, logs.Lines())
	if got := opsAt(records, "discover-scan", "warn"); len(got) != 2 {
		t.Fatalf("two unreadable directories were stated %d time(s), want once each", len(got))
	}
	if ended := requireOnceIn(t, records, "discover-scan", "info"); ctxString(t, ended, "path") != project {
		t.Fatalf("the failure of %q ended, want %q's", ctxString(t, ended, "path"), project)
	}
}

func TestALinkThatCannotBeFollowedLeadsWhereItLastLed(t *testing.T) {
	tests := []struct {
		name string
		// at is the link, and target what it leads to.
		at, target string
	}{
		{name: "a spool", at: "spool/claude-501/slug/run-1/tasks/aa1.output", target: "config-a/projects/proj/sess-1/subagents/agent-a1.jsonl"},
		{name: "a session directory", at: "config-a/projects/proj/sess-link", target: "config-b/projects/proj/sess-3"},
		{name: "a tree's root", at: "config-a/projects", target: "config-b/projects"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			d, base, _, _ := fixture(t, append(slices.Clone(everyShape), uidParentSpools...)...)
			at := filepath.Join(base, tt.at)
			must(t, os.RemoveAll(at))
			link(t, filepath.Join(base, tt.target), at)
			disk := watch(d)
			before := d.Scan()
			refused := filepath.Join(Normalize(filepath.Dir(at)), filepath.Base(at))
			disk.RefuseFollow[refused] = syscall.EACCES
			disk.Forget()

			// Act.
			during := d.Scan()

			// Assert.
			if !slices.Contains(disk.Followed, refused) {
				t.Fatalf("the scan followed %v, not %s, so nothing was refused", disk.Followed, refused)
			}
			if !reflect.DeepEqual(during, before) {
				t.Fatalf("while the link cannot be followed the scan answered %v, want %v", pathsOf(during), pathsOf(before))
			}
		})
	}
}

func TestAChangedReadFailureIsStatedAgain(t *testing.T) {
	// Arrange.
	d, base, _, logs := fixture(t, everyShape...)
	disk := watch(d)
	dir := Normalize(filepath.Join(base, "config-a/projects"))
	disk.RefuseStat[dir] = syscall.ENFILE
	d.Scan()
	disk.RefuseStat[dir] = syscall.EACCES

	// Act.
	d.Scan()

	// Assert.
	if got := opsAt(parseLogLines(t, logs.Lines()), "discover-scan", "warn"); len(got) != 2 {
		t.Fatalf("two different failures were stated %d times, want twice", len(got))
	}
}

func TestAVanishedDirectoryIsNoFailure(t *testing.T) {
	// Arrange.
	d, base, _, logs := fixture(t, everyShape...)
	watch(d)
	d.Scan()
	must(t, os.RemoveAll(filepath.Join(base, "config-a/projects")))

	// Act.
	d.Scan()

	// Assert.
	if got := opsAt(parseLogLines(t, logs.Lines()), "discover-scan", "warn"); len(got) != 0 {
		t.Fatalf("a directory the vendor deleted was stated as a failure: %+v", got)
	}
}

func TestOnlyTheUIDDirsOfTheSpoolRootAreTouched(t *testing.T) {
	// Arrange.
	d, _, spool, _ := fixture(t, uidParentSpools...)
	disk := watch(d)

	// Act.
	d.Scan()

	// Assert.
	other := filepath.Join(Normalize(spool), "elsewhere")
	for _, path := range slices.Concat(disk.Statted, disk.Listed, disk.Followed) {
		if strings.HasPrefix(path, other) {
			t.Fatalf("the scan touched %s, an entry of the spool root that is no uid dir", path)
		}
	}
}

// TestASpawningCallIsReadAgainOnlyWhenItsEvidenceChanges: the parent is read
// whole, so it is read again only when it, a meta or the transcript changed.
func TestASpawningCallIsReadAgainOnlyWhenItsEvidenceChanges(t *testing.T) {
	const sess = "config-a/projects/proj/sess-1"
	appendTo := func(path string) func(*testing.T, string) {
		return func(t *testing.T, base string) {
			full := filepath.Join(base, path)
			body, err := os.ReadFile(full)
			must(t, err)
			writeRaw(t, full, append(body, []byte("{}\n")...))
		}
	}
	tests := []struct {
		name   string
		calls  []string
		change func(*testing.T, string)
		again  bool
		// names is the call the second pass names, when the case is about it.
		names string
	}{
		{name: "an unchanged answer", calls: []string{"toolu_skill"}, change: func(*testing.T, string) {}},
		{name: "an unchanged refusal", calls: []string{"toolu_a", "toolu_b"}, change: func(*testing.T, string) {}},
		{name: "a parent that grew", calls: []string{"toolu_skill"}, change: appendTo(sess + ".jsonl"), again: true},
		{name: "a transcript that grew", calls: []string{"toolu_skill"}, change: appendTo(sess + "/subagents/agent-abc.jsonl"), again: true},
		{
			// The sibling claims one of the two calls, which leaves the other.
			name: "a sibling's new meta", calls: []string{"toolu_def", "toolu_skill"}, again: true, names: "toolu_skill",
			change: func(t *testing.T, base string) { write(t, filepath.Join(base, sess, "subagents/agent-def.meta.json")) },
		},
		{
			name: "a sibling's meta rewritten", calls: []string{"toolu_skill"}, again: true,
			change: func(t *testing.T, base string) {
				writeRaw(t, filepath.Join(base, sess, "subagents/agent-old.meta.json"), []byte(metaBody("toolu_other")))
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			d, base, _, _ := fixture(t, sess+"/subagents/agent-old.meta.json")
			skillSpawn(t, base, tt.calls...)
			disk := watch(d)
			d.Scan()
			disk.Forget()
			tt.change(t, base)

			// Act.
			got := d.Scan()

			// Assert.
			if call := find(t, got, "agent-abc.jsonl").AgentID; tt.names != "" && call != tt.names {
				t.Fatalf("the transcript is attributed to %q, want %q", call, tt.names)
			}
			if again := slices.Contains(disk.Read, Normalize(filepath.Join(base, sess+".jsonl"))); again != tt.again {
				t.Fatalf("the parent transcript was read again = %t, want %t (read %v)", again, tt.again, disk.Read)
			}
		})
	}
}

func TestASpawningCallAFailedReadRefusedIsReadAgain(t *testing.T) {
	// Arrange: the metas could not be listed, so no call could be named.
	d, base, _, _ := fixture(t)
	skillSpawn(t, base, "toolu_skill")
	disk := watch(d)
	path := Normalize(filepath.Join(base, "config-a/projects/proj/sess-1/subagents/agent-abc.jsonl"))
	disk.RefuseList[filepath.Dir(path)] = syscall.ENFILE
	if _, err := d.spawningCall(path); !errors.Is(err, syscall.ENFILE) {
		t.Fatalf("spawningCall = %v, want the refused listing", err)
	}
	clear(disk.RefuseList)

	// Act.
	call, err := d.spawningCall(path)

	// Assert.
	if err != nil || call != "toolu_skill" {
		t.Fatalf("spawningCall = %q, %v, want toolu_skill once the metas can be listed", call, err)
	}
}

func TestAGoneFilesKeptAnswersAreForgotten(t *testing.T) {
	// Arrange.
	d, base, _, _ := fixture(t)
	skillSpawn(t, base, "toolu_skill")
	watch(d)
	d.Scan()
	if len(d.metas) != 1 || len(d.spawnCalls) != 1 {
		t.Fatalf("kept %d metas and %d calls, want one of each", len(d.metas), len(d.spawnCalls))
	}
	must(t, os.RemoveAll(filepath.Join(base, "config-a/projects/proj")))

	// Act.
	d.Scan()

	// Assert.
	if len(d.metas) != 0 || len(d.spawnCalls) != 0 {
		t.Fatalf("still kept %d metas and %d calls of files that are gone", len(d.metas), len(d.spawnCalls))
	}
}

func TestWhatASpawningCallReadsIsCounted(t *testing.T) {
	// Arrange.
	d, base, _, _ := fixture(t)
	skillSpawn(t, base, "toolu_skill")
	watch(d)
	want := 0
	for _, path := range []string{"sess-1.jsonl", "sess-1/subagents/agent-abc.jsonl"} {
		info, err := os.Stat(filepath.Join(base, "config-a/projects/proj", path))
		must(t, err)
		want += int(info.Size())
	}

	// Act: the first pass reads the transcript and its parent, the second
	// neither.
	first := readmetertest.Counted(t, "transcript", func() { d.Scan() })
	second := readmetertest.Counted(t, "transcript", func() { d.Scan() })

	// Assert.
	if first != want || second != 0 {
		t.Fatalf("%d then %d byte(s) counted, want both files' %d and then none", first, second, want)
	}
}
