package reuse

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"zettel/testrun/internal/confine"
	"zettel/testrun/internal/run"
	"zettel/testrun/internal/suites"
)

// readsBatch is a batch of two files of pkg/: a.test.ts, which declares
// nothing of its own, and b.test.ts, which declares data/b.json, the trees
// data/deep and pkg/__snapshots__ and the listing of data/names. Both read
// pkg/shared.ts and the tree src, of whose documents b.test.ts alone declares
// src/AGENTS.md and the Markdown of src/briefs.
func readsBatch(t *testing.T) UnitVerdict {
	t.Helper()
	a, b, all := confine.NewInputSet(), confine.NewInputSet(), confine.NewInputSet()
	for _, err := range []error{
		a.AddFile("pkg/a.test.ts"), a.AddFile("pkg/shared.ts"),
		b.AddFile("pkg/b.test.ts"), b.AddFile("pkg/shared.ts"),
		a.AddAbsent("pkg/tsconfig.json"), b.AddAbsent("data/tsconfig.json"),
		a.AddAbsent("pkg/node_modules"), b.AddAbsent("data/node_modules"),
		b.AddFile("data/b.json"), b.AddTree("data/deep"), b.AddDir("data/names"), b.AddTree("pkg/__snapshots__"),
		a.AddTree("src"), b.AddTree("src"), b.AddFile("src/AGENTS.md"), b.AddMarkdown("src/briefs"),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	all.AddAll(a)
	all.AddAll(b)
	return UnitVerdict{Unit: Unit{Suite: "webapp", Name: "batch", Set: all, Members: []string{"a.test.ts", "b.test.ts"},
		MemberSets: map[string]*confine.InputSet{"a.test.ts": a, "b.test.ts": b}},
		Keyed: true, Profile: "batch.sb", Members: []MemberVerdict{{File: "a.test.ts"}, {File: "b.test.ts"}}}
}

// started is the line vitest's look for FILE's snapshots leaves as FILE starts.
func started(file string) string {
	return readLine(file, "stat", "pkg/__snapshots__/"+file+".snap")
}

func readLine(file, kind, path string) string {
	return `{"file":"/repo/pkg/` + file + `","kind":"` + kind + `","path":"/repo/` + path + `"}` + "\n"
}

func TestABatchFileIsHeldToItsOwnInputs(t *testing.T) {
	tests := []struct {
		name   string
		record string
		// want is what the error says, "" for a record that passes.
		want string
	}{
		{name: "a run whose files only looked for their own snapshots", record: ""},
		{name: "a file reads its batch-mate's snapshots", record: readLine("a.test.ts", "read", "pkg/__snapshots__/b.test.ts.snap"), want: "a.test.ts reads pkg/__snapshots__/b.test.ts.snap (read)"},
		{name: "a file reads what it declares", record: readLine("b.test.ts", "read", "data/b.json") + readLine("a.test.ts", "read", "pkg/shared.ts")},
		{name: "a file reads beneath its own subtree", record: readLine("b.test.ts", "read", "data/deep/x/y.json") + readLine("b.test.ts", "list", "data/deep/x")},
		{name: "a file lists the directory it declares", record: readLine("b.test.ts", "list", "data/names")},
		{name: "a file looks up a directory above its own input", record: readLine("b.test.ts", "stat", "data") + readLine("a.test.ts", "stat", "pkg")},
		{name: "a read no file declares was refused by the profile", record: readLine("a.test.ts", "read", "data/other.json")},
		{name: "a file reads what only its batch-mate declares", record: readLine("a.test.ts", "read", "data/b.json"), want: "a.test.ts reads data/b.json (read)"},
		{name: "a file reads beneath its batch-mate's subtree", record: readLine("a.test.ts", "read", "data/deep/x.json"), want: "a.test.ts reads data/deep/x.json (read)"},
		{name: "a file lists what only its batch-mate lists", record: readLine("a.test.ts", "list", "data/names"), want: "a.test.ts reads data/names (list)"},
		{name: "a file asks whether its batch-mate's input exists", record: readLine("a.test.ts", "stat", "data/b.json"), want: "a.test.ts reads data/b.json (stat)"},
		{name: "a listing is no leave to read its entries' contents", record: readLine("b.test.ts", "read", "data/names")},
		{name: "a file looks for a package in its batch-mate's subtree", record: readLine("a.test.ts", "stat", "data/deep/node_modules/@x/y/index.d.ts")},
		{name: "a directory only named like an install", record: readLine("a.test.ts", "stat", "data/deep/node_modules.md"), want: "a.test.ts reads data/deep/node_modules.md (stat)"},
		{name: "a file looks for what its own inputs say is absent", record: readLine("a.test.ts", "stat", "pkg/tsconfig.json")},
		{name: "a file looks for what only its batch-mate's inputs say is absent", record: readLine("a.test.ts", "stat", "data/tsconfig.json"), want: "a.test.ts reads data/tsconfig.json (stat)"},
		{name: "a file looks for a package where its own inputs say none is installed", record: readLine("a.test.ts", "stat", "pkg/node_modules/x/package.json")},
		{name: "a file looks for a package where only its batch-mate's inputs say none is installed", record: readLine("a.test.ts", "stat", "data/node_modules/x/package.json"), want: "a.test.ts reads data/node_modules/x/package.json (stat)"},
		{name: "a file reads the document it declares", record: readLine("b.test.ts", "read", "src/AGENTS.md") + readLine("b.test.ts", "read", "src/briefs/x.md")},
		{name: "a file reads a document of its own subtree that only its batch-mate declares", record: readLine("a.test.ts", "read", "src/AGENTS.md"), want: "a.test.ts reads src/AGENTS.md (read)"},
		{name: "a file reads Markdown of its own subtree that is data to its batch-mate alone", record: readLine("a.test.ts", "read", "src/briefs/x.md"), want: "a.test.ts reads src/briefs/x.md (read)"},
		{name: "a file reads a document no file declares, which the profile refused", record: readLine("a.test.ts", "read", "src/README.md")},
		{name: "a file looks at what a document of its own subtree is", record: readLine("a.test.ts", "stat", "src/AGENTS.md")},
		{name: "a file of no batch", record: readLine("c.test.ts", "read", "data/b.json"), want: "/repo/pkg/c.test.ts, which is none of its files"},
		{name: "a kind no recorder writes", record: readLine("a.test.ts", "write", "data/b.json"), want: `the unknown kind "write"`},
		{name: "a path outside the checkout", record: `{"file":"/repo/pkg/a.test.ts","kind":"read","path":"/elsewhere/x"}`, want: "is not a path inside the checkout"},
		{name: "a line that is no JSON", record: "{\n", want: `the line "{"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			record := filepath.Join(t.TempDir(), "reads")
			if err := os.WriteFile(record, []byte(started("a.test.ts")+started("b.test.ts")+tt.record), 0o644); err != nil {
				t.Fatal(err)
			}

			// Act
			err := checkBatchReads("/repo", "/repo/pkg", record, readsBatch(t), []string{"a.test.ts", "b.test.ts"})

			// Assert
			switch {
			case tt.want == "" && err != nil:
				t.Fatalf("err = %v, want none", err)
			case tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)):
				t.Fatalf("err = %v, want it to say %q", err, tt.want)
			}
		})
	}
}

func TestARefusalNamesEveryFileAtFaultHoweverMuchOneReads(t *testing.T) {
	// Arrange: a.test.ts reads more than a refusal names, and b.test.ts one file.
	var lines strings.Builder
	for i := range maxReadsNamed + 3 {
		lines.WriteString(readLine("a.test.ts", "read", fmt.Sprintf("data/deep/%02d.json", i)))
	}
	lines.WriteString(readLine("b.test.ts", "read", "pkg/a.test.ts"))
	record := filepath.Join(t.TempDir(), "reads")
	if err := os.WriteFile(record, []byte(lines.String()), 0o644); err != nil {
		t.Fatal(err)
	}

	// Act
	err := checkBatchReads("/repo", "/repo/pkg", record, readsBatch(t), []string{"a.test.ts", "b.test.ts"})

	// Assert
	if err == nil {
		t.Fatal("the record passes, want both files refused")
	}
	for _, want := range []string{"2 files of", "a.test.ts reads data/deep/00.json (read), ", "data/deep/11.json (read) and 3 more\n", "b.test.ts reads pkg/a.test.ts (read)"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want it to say %q", err, want)
		}
	}
}

func TestABatchWithNoRecordOfItsReadsFails(t *testing.T) {
	// Act
	err := checkBatchReads("/repo", "/repo/pkg", filepath.Join(t.TempDir(), "absent"), readsBatch(t), []string{"a.test.ts"})

	// Assert
	if err == nil || !strings.Contains(err.Error(), "kept no record of what its files read") {
		t.Fatalf("err = %v, want the missing record named", err)
	}
}

func TestConfineChecksTheReadsOfABatchThatRecordsThem(t *testing.T) {
	batch := readsBatch(t)
	batch.Specs = []string{"webapp/batch"}
	alone := UnitVerdict{Unit: Unit{Suite: "webapp", Specs: []string{"webapp/batch"}, Set: batch.Set}, Keyed: true, Profile: "x.sb"}
	tests := []struct {
		name   string
		unit   UnitVerdict
		reads  string
		checks bool
	}{
		{name: "a batch whose harness records reads", unit: batch, reads: "/work/reads", checks: true},
		{name: "a batch whose harness records none", unit: batch},
		{name: "a unit that is no batch", unit: alone, reads: "/work/reads"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			su := SuiteUnits{Units: []Unit{tt.unit.Unit}}
			u := suites.Units{Splits: []suites.Split{{Group: "webapp/batch", Chunk: func(id string, items []string) run.Spec {
				sp := specChunk(id, items)
				sp.Dir, sp.Reads = "/repo/pkg", tt.reads
				return sp
			}}}}

			// Act
			got := Confine("/bin/testrun", "/repo", SuiteVerdict{SuiteUnits: su, Confined: true, Units: []UnitVerdict{tt.unit}}, u)

			// Assert
			sp := got.Splits[0].Chunk("webapp/batch#00", []string{"a.test.ts"})
			if (sp.CheckReads != nil) != tt.checks {
				t.Fatalf("CheckReads set = %v, want %v", sp.CheckReads != nil, tt.checks)
			}
			if tt.checks {
				if err := sp.CheckReads(); err == nil || !strings.Contains(err.Error(), tt.reads) {
					t.Fatalf("CheckReads = %v, want it to read %s", err, tt.reads)
				}
			}
		})
	}
}

// A recorder that no longer sees which file vitest is on records nothing, and
// would otherwise pass every batch.
func TestABatchFileThatRanAndRecordedNothingFails(t *testing.T) {
	both := []string{"a.test.ts", "b.test.ts"}
	tests := []struct {
		name   string
		ran    []string
		record string
		want   string
	}{
		{name: "no file recorded a line", ran: both, want: "no line for a.test.ts, which it ran"},
		{name: "one file recorded none", ran: both, record: started("a.test.ts"), want: "no line for b.test.ts, which it ran"},
		{name: "a file this process did not run", ran: []string{"b.test.ts"}, record: started("b.test.ts")},
		{name: "a file with no test to run", ran: both, record: started("a.test.ts") + `{"file":"/repo/pkg/b.test.ts","kind":"idle"}` + "\n"},
		{name: "a process that names no file", record: started("a.test.ts"), want: "names none of its files"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			record := filepath.Join(t.TempDir(), "reads")
			if err := os.WriteFile(record, []byte(tt.record), 0o644); err != nil {
				t.Fatal(err)
			}

			// Act
			err := checkBatchReads("/repo", "/repo/pkg", record, readsBatch(t), tt.ran)

			// Assert
			switch {
			case tt.want == "" && err != nil:
				t.Fatalf("err = %v, want none", err)
			case tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)):
				t.Fatalf("err = %v, want it to say %q", err, tt.want)
			}
		})
	}
}

// The plan cuts a long batch into several processes, each with a record of its
// own files alone (webapp-rules ran so in 69 of 178 gates).
func TestABatchCutIntoSeveralProcessesHoldsEachToItsOwnFiles(t *testing.T) {
	// Arrange
	batch := readsBatch(t)
	batch.Specs = []string{"webapp/batch"}
	dir := t.TempDir()
	record := func(id string) string { return filepath.Join(dir, strings.ReplaceAll(id, "/", "_")) }
	chunk := func(id string, items []string) run.Spec {
		sp := specChunk(id, items)
		sp.Dir, sp.Reads = "/repo/pkg", record(id)
		return sp
	}
	u := suites.Units{Splits: []suites.Split{{Group: "webapp/batch", Chunk: chunk,
		Named: func(id string, items []string, _ map[string][]string) run.Spec { return chunk(id, items) }}}}
	split := Confine("/bin/testrun", "/repo", SuiteVerdict{SuiteUnits: SuiteUnits{Units: []Unit{batch.Unit}}, Confined: true, Units: []UnitVerdict{batch}}, u).Splits[0]
	for id, file := range map[string]string{"webapp/batch#00": "a.test.ts", "webapp/batch#01": "b.test.ts"} {
		t.Run(id, func(t *testing.T) {
			if err := os.WriteFile(record(id), []byte(started(file)), 0o644); err != nil {
				t.Fatal(err)
			}

			// Act
			chunk, named := split.Chunk(id, []string{file}).CheckReads(), split.Named(id, []string{file}, nil).CheckReads()

			// Assert
			if chunk != nil || named != nil {
				t.Fatalf("CheckReads = %v, and of named tests %v, want a process held to the file it ran", chunk, named)
			}
		})
	}
}
