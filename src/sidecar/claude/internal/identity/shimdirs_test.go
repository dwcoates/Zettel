package identity

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"zettel/logging/repeats/repeatstest"
	"zettel/shim-claude-sidecar/internal/disk/disktest"
)

const otherKey = "deadbeef"

// watched is an index over stateDir on a watched disk under a settled clock.
func watched(t *testing.T, stateDir string) (*Index, *disktest.Watched, *repeatstest.Capture) {
	t.Helper()
	idx, logs := index(t, stateDir)
	disk := disktest.Watch()
	idx.files, idx.now = disk, disktest.Settled
	return idx, disk, logs
}

// twoWorkspaces is a state root whose first workspace has a rotated id and
// whose second has none.
func twoWorkspaces(t *testing.T) string {
	t.Helper()
	stateDir := t.TempDir()
	writeAgentID(t, stateDir, wsKey, original)
	writeVendorLink(t, stateDir, wsKey, rotated, original)
	writeAgentID(t, stateDir, otherKey, stranger)
	return stateDir
}

func keyDir(stateDir, key string) string { return filepath.Join(stateDir, "shim", key) }

func remove(t *testing.T, path string) {
	t.Helper()
	if err := os.RemoveAll(path); err != nil {
		t.Fatal(err)
	}
}

// answers is everything an index says about the three fixture ids.
func answers(idx *Index) map[string]Resolution {
	out := map[string]Resolution{}
	for _, id := range []string{original, rotated, stranger} {
		out[id] = idx.Lookup(id)
	}
	return out
}

func sameAnswers(a, b map[string]Resolution) bool {
	for id := range a {
		if a[id] != b[id] {
			return false
		}
	}
	return len(a) == len(b)
}

func TestALookOverUnchangedRecordsReadsNone(t *testing.T) {
	// Arrange.
	idx, disk, _ := watched(t, twoWorkspaces(t))
	idx.Refresh()
	disk.Forget()

	// Act.
	idx.RefreshKeepingMisses()

	// Assert: one stat of the root and two per workspace, and nothing else.
	if len(disk.Listed) != 0 || len(disk.Read) != 0 || len(disk.Statted) != 5 {
		t.Fatalf("listed %v, read %v, stat'ed %v; want no listing, no read and 5 stats", disk.Listed, disk.Read, disk.Statted)
	}
}

// TestALookFindsAChangeAsAFullReadDoes: the kept records answer what an index
// that has just read everything answers, and only what moved is read.
func TestALookFindsAChangeAsAFullReadDoes(t *testing.T) {
	tests := []struct {
		name   string
		change func(t *testing.T, stateDir string)
		// read is the workspaces whose records are read again.
		read []string
	}{
		{name: "a workspace that is gone", change: func(t *testing.T, s string) { remove(t, keyDir(s, wsKey)) }},
		{name: "every workspace gone", change: func(t *testing.T, s string) { remove(t, filepath.Join(s, "shim")) }},
		{name: "a new workspace", read: []string{"cafe"}, change: func(t *testing.T, s string) { writeAgentID(t, s, "cafe", original) }},
		{name: "a rebound workspace", read: []string{otherKey}, change: func(t *testing.T, s string) {
			remove(t, filepath.Join(keyDir(s, otherKey), "agent-id.json"))
			writeAgentID(t, s, otherKey, original)
		}},
		{name: "a record removed", change: func(t *testing.T, s string) { remove(t, filepath.Join(keyDir(s, otherKey), "agent-id.json")) }},
		{name: "a new link", read: []string{otherKey}, change: func(t *testing.T, s string) {
			writeVendorLink(t, s, otherKey, "44444444-4444-4444-8444-444444444444", stranger)
		}},
		{name: "a link removed", read: []string{wsKey}, change: func(t *testing.T, s string) {
			remove(t, filepath.Join(keyDir(s, wsKey), "vendor-id", rotated+".json"))
		}},
		{name: "a workspace's links removed", read: []string{wsKey}, change: func(t *testing.T, s string) { remove(t, filepath.Join(keyDir(s, wsKey), "vendor-id")) }},
		{name: "a file among the workspaces", change: func(t *testing.T, s string) { mustWrite(t, filepath.Join(s, "shim", "notes"), "x") }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			stateDir := twoWorkspaces(t)
			idx, disk, _ := watched(t, stateDir)
			idx.Refresh()
			tt.change(t, stateDir)
			disk.Forget()
			whole, _ := index(t, stateDir)
			whole.Refresh()

			// Act.
			idx.RefreshKeepingMisses()

			// Assert.
			if got, want := answers(idx), answers(whole); !sameAnswers(got, want) {
				t.Fatalf("the look answers %+v, a full read %+v", got, want)
			}
			var read []string
			for _, path := range disk.Read {
				key := strings.Split(strings.TrimPrefix(path, filepath.Join(stateDir, "shim")+"/"), "/")[0]
				if _, err := os.Stat(path); err == nil && !slices.Contains(read, key) {
					read = append(read, key)
				}
			}
			if !slices.Equal(read, tt.read) {
				t.Fatalf("read the records of %v again, want %v (reads %v)", read, tt.read, disk.Read)
			}
		})
	}
}

// TestRereadReadsOnlyTheNamedDirectory: a caller that was told which directory
// changed gets what a full refresh would, for the reads of that one.
func TestRereadReadsOnlyTheNamedDirectory(t *testing.T) {
	const linked = "44444444-4444-4444-8444-444444444444"
	tests := []struct {
		name   string
		change func(t *testing.T, stateDir string)
		// named is the directory handed over, under `<state>/shim`.
		named string
		ask   string
		want  Resolution
	}{
		{
			name: "a workspace's record", named: otherKey, ask: linked,
			change: func(t *testing.T, s string) { writeAgentID(t, s, otherKey, linked) },
			want:   Resolution{Original: linked, Source: SourceAgentIDRecord, WorkspaceKey: otherKey},
		},
		{
			name: "a workspace's links", named: wsKey + "/vendor-id", ask: linked,
			change: func(t *testing.T, s string) { writeVendorLink(t, s, wsKey, linked, original) },
			want:   Resolution{Original: original, Source: SourceVendorLink, WorkspaceKey: wsKey},
		},
		{
			name: "a removed link", named: wsKey + "/vendor-id", ask: rotated,
			change: func(t *testing.T, s string) {
				remove(t, filepath.Join(keyDir(s, wsKey), "vendor-id", rotated+".json"))
			},
			want: Resolution{Original: rotated, Source: SourceUnrecorded},
		},
		{
			name: "a workspace that is gone", named: otherKey, ask: stranger,
			change: func(t *testing.T, s string) { remove(t, keyDir(s, otherKey)) },
			want:   Resolution{Original: stranger, Source: SourceUnrecorded},
		},
		{
			name: "the list of workspaces, one gone", named: "", ask: stranger,
			change: func(t *testing.T, s string) { remove(t, keyDir(s, otherKey)) },
			want:   Resolution{Original: stranger, Source: SourceUnrecorded},
		},
		{
			name: "the list of workspaces, one new", named: "", ask: linked,
			change: func(t *testing.T, s string) { writeAgentID(t, s, "cafe", linked) },
			want:   Resolution{Original: linked, Source: SourceAgentIDRecord, WorkspaceKey: "cafe"},
		},
		{
			name: "a workspace no listing has named", named: "cafe", ask: linked,
			change: func(t *testing.T, s string) { writeAgentID(t, s, "cafe", linked) },
			want:   Resolution{Original: linked, Source: SourceAgentIDRecord, WorkspaceKey: "cafe"},
		},
		{
			name: "a workspace that is not there", named: "cafe", ask: linked,
			change: func(*testing.T, string) {},
			want:   Resolution{Original: linked, Source: SourceUnrecorded},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: a third workspace nothing names.
			stateDir := twoWorkspaces(t)
			writeAgentID(t, stateDir, "bystander", "55555555-5555-4555-8555-555555555555")
			idx, disk, _ := watched(t, stateDir)
			idx.Refresh()
			tt.change(t, stateDir)
			disk.Forget()

			// Act.
			idx.Reread(filepath.Join(stateDir, "shim", tt.named))

			// Assert.
			if got := idx.Lookup(tt.ask); got != tt.want {
				t.Fatalf("Lookup = %+v, want %+v", got, tt.want)
			}
			for _, path := range disk.Read {
				if strings.Contains(path, "bystander") {
					t.Fatalf("rereading %q read %s", tt.named, path)
				}
			}
		})
	}
}

func TestRereadDropsAMissItsLinkFalsifies(t *testing.T) {
	// Arrange: a remembered miss, then the link that makes it wrong.
	stateDir := t.TempDir()
	writeAgentID(t, stateDir, wsKey, original)
	idx, _, _ := watched(t, stateDir)
	idx.Refresh()
	idx.Resolve(rotated)
	writeVendorLink(t, stateDir, wsKey, rotated, original)

	// Act.
	idx.Reread(filepath.Join(keyDir(stateDir, wsKey), "vendor-id"))

	// Assert.
	if len(idx.unlinked) != 0 {
		t.Fatalf("%d miss(es) still remembered, want none", len(idx.unlinked))
	}
}

func TestRereadsChangeIsReportedByTheNextRefreshIfMoved(t *testing.T) {
	// Arrange.
	stateDir := twoWorkspaces(t)
	idx, _, _ := watched(t, stateDir)
	idx.Refresh()
	remove(t, keyDir(stateDir, wsKey))
	idx.Reread(keyDir(stateDir, wsKey))

	// Act.
	first, second := idx.RefreshIfMoved(), idx.RefreshIfMoved()

	// Assert.
	if !first || second {
		t.Fatalf("RefreshIfMoved = %t then %t, want the change reported once", first, second)
	}
}

func TestRereadOfNoRecordDirectoryPanics(t *testing.T) {
	stateDir := twoWorkspaces(t)
	for _, path := range []string{
		stateDir, filepath.Dir(stateDir), filepath.Join(stateDir, "shim-other"),
		filepath.Join(keyDir(stateDir, wsKey), "logs"), filepath.Join(keyDir(stateDir, wsKey), "vendor-id", "x"),
	} {
		t.Run(strings.TrimPrefix(path, stateDir), func(t *testing.T) {
			idx, _, _ := watched(t, stateDir)
			defer func() {
				if recover() == nil {
					t.Fatalf("Reread(%s) took a path that holds no identity record", path)
				}
			}()
			idx.Reread(path)
		})
	}
}

// TestAWriteInTheReadsOwnTickIsFound is the one change a stamp cannot show: the
// record lands after its directory is read and the stamp does not move.
func TestAWriteInTheReadsOwnTickIsFound(t *testing.T) {
	// Arrange.
	stateDir := twoWorkspaces(t)
	idx, disk, _ := watched(t, stateDir)
	idx.now = disk.Freeze(t, keyDir(stateDir, otherKey))
	idx.Refresh()
	writeAgentID(t, stateDir, otherKey, rotated)

	// Act.
	idx.RefreshKeepingMisses()

	// Assert.
	if got := idx.Workspaces()[otherKey]; got != rotated {
		t.Fatalf("%s is bound to %q, want the record written in the read's own tick", otherKey, got)
	}
}

func TestADirectoryThatCannotBeReadKeepsItsRecords(t *testing.T) {
	tests := []struct {
		name string
		// at is the directory refused, under the state root.
		at     string
		listed bool
	}{
		{name: "the root cannot be stat'ed", at: "shim"},
		{name: "the changed root cannot be listed", at: "shim", listed: true},
		{name: "a workspace cannot be stat'ed", at: "shim/" + wsKey},
		{name: "a workspace's links cannot be stat'ed", at: "shim/" + wsKey + "/vendor-id"},
		{name: "a workspace's changed links cannot be listed", at: "shim/" + wsKey + "/vendor-id", listed: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: an entry lands in the directory as it stops being readable.
			stateDir := twoWorkspaces(t)
			idx, disk, logs := watched(t, stateDir)
			idx.Refresh()
			before := answers(idx)
			at := filepath.Join(stateDir, tt.at)
			mustWrite(t, filepath.Join(at, "touch"), "")
			refused := disk.RefuseStat
			if tt.listed {
				refused = disk.RefuseList
			}
			refused[at] = syscall.ENFILE

			// Act: two looks under one condition, a full refresh, then recovery.
			idx.RefreshKeepingMisses()
			idx.RefreshKeepingMisses()
			idx.Refresh()
			during := answers(idx)
			clear(refused)
			idx.RefreshKeepingMisses()

			// Assert.
			if !sameAnswers(during, before) {
				t.Fatalf("while unreadable the index answered %+v, want the last read's %+v", during, before)
			}
			records := parseLogLines(t, logs.Lines())
			if stated := requireOnceIn(t, records, "identity-refresh", "warn"); !strings.Contains(stated.Message, at) {
				t.Fatalf("the failure %q does not name %s", stated.Message, at)
			}
			requireOnceIn(t, records, "identity-refresh", "info")
			if !sameAnswers(answers(idx), before) {
				t.Fatalf("after recovery the index answered %+v, want %+v", answers(idx), before)
			}
		})
	}
}

// TestARecordFileThatCannotBeRead: what was last read from it stands, and it is
// read again on the next look though nothing moves when it can be.
func TestARecordFileThatCannotBeRead(t *testing.T) {
	const linked = "44444444-4444-4444-8444-444444444444"
	tests := []struct {
		name, file string
		// before says the record was read before it became unreadable.
		before bool
	}{
		{name: "an agent id read before", file: otherKey + "/agent-id.json", before: true},
		{name: "a link read before", file: wsKey + "/vendor-id/" + rotated + ".json", before: true},
		{name: "an agent id never read", file: otherKey + "/agent-id.json"},
		{name: "a link never read", file: wsKey + "/vendor-id/" + rotated + ".json"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: its workspace is due a read, and the file is refused.
			stateDir := twoWorkspaces(t)
			whole, _ := index(t, stateDir)
			whole.Refresh()
			all := answers(whole)
			idx, disk, logs := watched(t, stateDir)
			if tt.before {
				idx.Refresh()
			}
			writeVendorLink(t, stateDir, strings.Split(tt.file, "/")[0], linked, original)
			disk.RefuseRead[filepath.Join(stateDir, "shim", tt.file)] = syscall.ENFILE

			// Act.
			idx.RefreshKeepingMisses()
			during := answers(idx)
			beside := idx.Lookup(linked)
			clear(disk.RefuseRead)
			idx.RefreshKeepingMisses()

			// Assert.
			if kept := sameAnswers(during, all); kept != tt.before {
				t.Fatalf("while unreadable the index answered %+v; that is every record = %t, want %t", during, kept, tt.before)
			}
			if beside.Original != original {
				t.Fatalf("the link beside the unreadable file resolved to %+v, want %s", beside, original)
			}
			if got := answers(idx); !sameAnswers(got, all) {
				t.Fatalf("once readable the index answered %+v, want %+v", got, all)
			}
			requireOnceIn(t, parseLogLines(t, logs.Lines()), "identity-record", "warn")
		})
	}
}

// TestARecordFileWhoseDirectoryIsAFileNowIsAbsent: its workspace was replaced
// between the listing and the read, so what was read from it before is gone too.
func TestARecordFileWhoseDirectoryIsAFileNowIsAbsent(t *testing.T) {
	// Arrange: the link was read before, and its workspace is due a read.
	stateDir := twoWorkspaces(t)
	idx, disk, logs := watched(t, stateDir)
	idx.Refresh()
	writeVendorLink(t, stateDir, wsKey, "44444444-4444-4444-8444-444444444444", original)
	disk.RefuseRead[filepath.Join(keyDir(stateDir, wsKey), "vendor-id", rotated+".json")] = syscall.ENOTDIR

	// Act.
	idx.RefreshKeepingMisses()

	// Assert.
	if got := idx.Lookup(rotated); got.Source != SourceUnrecorded {
		t.Fatalf("the absent link still answers %+v, want unrecorded", got)
	}
	for _, rec := range parseLogLines(t, logs.Lines()) {
		if rec.Level == "warn" || rec.Level == "error" {
			t.Errorf("an absent record produced %q at %q: %s", rec.Operation, rec.Level, rec.Message)
		}
	}
}

// TestUnread pins what has to be looked at again though nothing will say that it
// changed, and that a record which is only of no use is not among it.
func TestUnread(t *testing.T) {
	record := filepath.Join("shim", otherKey, "agent-id.json")
	link := filepath.Join("shim", wsKey, "vendor-id", rotated+".json")
	tests := []struct {
		name string
		// spoil has something refused or broken.
		spoil func(t *testing.T, disk *disktest.Watched, stateDir string)
		want  bool
	}{
		{name: "everything was read", spoil: func(*testing.T, *disktest.Watched, string) {}},
		{name: "the root could not be listed", want: true, spoil: func(_ *testing.T, disk *disktest.Watched, stateDir string) {
			disk.RefuseList[filepath.Join(stateDir, "shim")] = syscall.ENFILE
		}},
		{name: "a directory could not be read", want: true, spoil: func(_ *testing.T, disk *disktest.Watched, stateDir string) {
			disk.RefuseStat[keyDir(stateDir, otherKey)] = syscall.EACCES
		}},
		{name: "an agent id could not be read", want: true, spoil: func(_ *testing.T, disk *disktest.Watched, stateDir string) {
			disk.RefuseRead[filepath.Join(stateDir, record)] = syscall.ENFILE
		}},
		{name: "a link could not be read", want: true, spoil: func(_ *testing.T, disk *disktest.Watched, stateDir string) {
			disk.RefuseRead[filepath.Join(stateDir, link)] = syscall.ENFILE
		}},
		{name: "a record is of no use", spoil: func(t *testing.T, _ *disktest.Watched, stateDir string) {
			mustWrite(t, filepath.Join(stateDir, record), "{")
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			stateDir := twoWorkspaces(t)
			idx, disk, _ := watched(t, stateDir)
			tt.spoil(t, disk, stateDir)

			// Act.
			idx.Refresh()
			during := idx.Unread()
			clear(disk.RefuseList)
			clear(disk.RefuseStat)
			clear(disk.RefuseRead)
			idx.RefreshIfMoved()

			// Assert.
			if during != tt.want {
				t.Fatalf("Unread = %v, want %v", during, tt.want)
			}
			if idx.Unread() {
				t.Fatal("Unread is still true once everything could be read")
			}
		})
	}
}

func TestAnUnreadableDirectoryThatGoesEndsItsFailure(t *testing.T) {
	// Arrange.
	stateDir := twoWorkspaces(t)
	idx, disk, logs := watched(t, stateDir)
	disk.RefuseStat[keyDir(stateDir, otherKey)] = syscall.EACCES
	idx.Refresh()
	remove(t, keyDir(stateDir, otherKey))

	// Act.
	idx.RefreshKeepingMisses()

	// Assert.
	requireOnceIn(t, parseLogLines(t, logs.Lines()), "identity-refresh", "info")
	if len(idx.failures) != 0 {
		t.Fatalf("failures still kept: %v", idx.failures)
	}
}

func TestRefreshReadsEveryRecordWhateverItsStamp(t *testing.T) {
	// Arrange.
	idx, disk, _ := watched(t, twoWorkspaces(t))
	idx.Refresh()
	disk.Forget()

	// Act.
	idx.Refresh()

	// Assert.
	if len(disk.Read) != 3 {
		t.Fatalf("a full refresh read %v, want all three records", disk.Read)
	}
}
