package census

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// open is a recorder on path, closed when the test ends.
func open(t *testing.T, path string) *Recorder {
	t.Helper()
	r, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := r.Close(); err != nil {
			t.Errorf("close the recorder: %v", err)
		}
	})
	return r
}

// fire is one call a test makes of a recorder.
type fire struct {
	kind     Kind
	site     string
	d        time.Duration
	withdraw bool
}

func apply(t *testing.T, r *Recorder, fires []fire) {
	t.Helper()
	for _, f := range fires {
		call := r.Add
		if f.withdraw {
			call = r.Withdraw
		}
		if err := call(f.kind, f.site, f.d); err != nil {
			t.Fatal(err)
		}
	}
}

func TestReadAnswersWhatWasCounted(t *testing.T) {
	tests := []struct {
		name  string
		fires []fire
		want  []Count
	}{
		{name: "nothing fired"},
		{name: "one fire", fires: []fire{{kind: Timer, site: "a", d: time.Second}},
			want: []Count{{Timer, "a", 1, time.Second, time.Second}}},
		{name: "one site's fires are summed", fires: []fire{{kind: Timer, site: "a", d: time.Second}, {kind: Timer, site: "a", d: 2 * time.Second}},
			want: []Count{{Timer, "a", 2, 3 * time.Second, 2 * time.Second}}},
		{name: "kinds and sites are kept apart, in order",
			fires: []fire{{kind: Timeout, site: "a", d: 1}, {kind: Timer, site: "b", d: 2}, {kind: Timer, site: "a", d: 3}, {kind: Timeout, site: "a", d: 4}},
			want:  []Count{{Timeout, "a", 2, 5, 4}, {Timer, "a", 1, 3, 3}, {Timer, "b", 1, 2, 2}}},
		{name: "a withdrawn fire is taken back", fires: []fire{{kind: Timer, site: "a", d: 5}, {kind: Timer, site: "a", d: 7}, {kind: Timer, site: "a", d: 5, withdraw: true}},
			want: []Count{{Timer, "a", 1, 7, 7}}},
		{name: "the longest wait withdrawn leaves the next longest", fires: []fire{{kind: Timer, site: "a", d: 5}, {kind: Timer, site: "a", d: 7}, {kind: Timer, site: "a", d: 7, withdraw: true}},
			want: []Count{{Timer, "a", 1, 5, 5}}},
		{name: "one of two longest waits withdrawn leaves the other", fires: []fire{{kind: Timer, site: "a", d: 7}, {kind: Timer, site: "a", d: 7}, {kind: Timer, site: "a", d: 7, withdraw: true}},
			want: []Count{{Timer, "a", 1, 7, 7}}},
		{name: "a site left with no fire is left out", fires: []fire{{kind: Timer, site: "a", d: 5}, {kind: Timer, site: "a", d: 5, withdraw: true}}},
		{name: "a wait already over when it was armed took no time", fires: []fire{{kind: Timer, site: "a", d: -time.Second}},
			want: []Count{{Timer, "a", 1, 0, 0}}},
		{name: "a site is any string", fires: []fire{{kind: Ticker, site: "a.(*T).f\"\\\n[...]", d: 1}},
			want: []Count{{Ticker, "a.(*T).f\"\\\n[...]", 1, 1, 1}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			path := filepath.Join(t.TempDir(), "census")
			r := open(t, path)

			// Act
			apply(t, r, tt.fires)
			got, err := Read(path)

			// Assert
			if err != nil || !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("Read = %v, %v; want %v", got, err, tt.want)
			}
		})
	}
}

func TestProcessesShareOneFile(t *testing.T) {
	// Arrange: two recorders on one file are two processes of a unit.
	path := filepath.Join(t.TempDir(), "census")
	one, two := open(t, path), open(t, path)

	// Act: their lines interleave, and each then rewrites its own.
	apply(t, one, []fire{{kind: Timer, site: "a", d: 1}})
	apply(t, two, []fire{{kind: Timer, site: "a", d: 10}})
	apply(t, one, []fire{{kind: Ticker, site: "b", d: 2}, {kind: Timer, site: "a", d: 1}})
	apply(t, two, []fire{{kind: Timer, site: "a", d: 10}, {kind: Ticker, site: "b", d: 20}})
	got, err := Read(path)

	// Assert
	want := []Count{{Ticker, "b", 2, 22, 20}, {Timer, "a", 4, 22, 10}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("Read = %v, %v; want %v", got, err, want)
	}
}

func TestTheFileGrowsWithTheSitesAndNotWithTheFires(t *testing.T) {
	// Arrange
	path := filepath.Join(t.TempDir(), "census")
	r := open(t, path)
	apply(t, r, []fire{{kind: Ticker, site: "a", d: time.Second}})
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	// Act
	for range 1000 {
		apply(t, r, []fire{{kind: Ticker, site: "a", d: time.Hour}})
	}

	// Assert
	after, err := os.Stat(path)
	if err != nil || after.Size() != before.Size() {
		t.Fatalf("the file is %v bytes after 1,000 more ticks (%v), want the %d of one", after.Size(), err, before.Size())
	}
}

func TestAnUnknownKindIsRefused(t *testing.T) {
	// Arrange
	path := filepath.Join(t.TempDir(), "census")
	r := open(t, path)

	// Act
	err := r.Add("nap", "a", time.Second)

	// Assert
	if err == nil || !strings.Contains(err.Error(), `"nap" is no kind of wait`) {
		t.Fatalf("Add = %v, want the kind refused", err)
	}
	if got, err := Read(path); err != nil || got != nil {
		t.Fatalf("Read = %v, %v; want nothing counted", got, err)
	}
}

func TestAFileThatCannotBeWrittenIsAnError(t *testing.T) {
	tests := []struct {
		name string
		// before are fires counted while the file could still be written.
		before []fire
		want   string
	}{
		{name: "a new site", want: "append a to the timer census"},
		{name: "a known site", before: []fire{{kind: Timer, site: "a", d: 1}}, want: "update the timer census for a"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			r, err := Open(filepath.Join(t.TempDir(), "census"))
			if err != nil {
				t.Fatal(err)
			}
			apply(t, r, tt.before)
			if err := r.Close(); err != nil {
				t.Fatal(err)
			}

			// Act
			err = r.Add(Timer, "a", 1)

			// Assert
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Add = %v, want an error containing %q", err, tt.want)
			}
		})
	}
}

func TestReadOfAFileThatIsNoCensus(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	tests := []struct {
		name, path, want string
	}{
		{"a file nobody made holds nothing", filepath.Join(dir, "absent"), ""},
		{"a line that is no JSON", write("text", "hello\n"), "line 1 of"},
		{"a kind outside the vocabulary", write("kind", `{"kind":"nap","site":"a","fires":1}`+"\n"), "counts no timer"},
		{"a line with no site", write("site", `{"kind":"timer","fires":1}`+"\n"), "counts no timer"},
		{"a directory", dir, "read the timer census"},
		{"a path through a file", filepath.Join(write("file", ""), "census"), "open the timer census"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got, err := Read(tt.path)

			// Assert
			if got != nil || (tt.want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tt.want)) {
				t.Fatalf("Read = %v, %v; want an error containing %q", got, err, tt.want)
			}
		})
	}
}

func TestFromEnv(t *testing.T) {
	path := filepath.Join(t.TempDir(), "census")
	tests := []struct {
		name, value         string
		wantNil, wantPanics bool
	}{
		{name: "no file named", wantNil: true},
		{name: "a file named", value: path},
		{name: "a file that cannot be opened", value: filepath.Join(path, "under", "a", "file"), wantNil: true, wantPanics: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			var got *Recorder
			var panicked any

			// Act
			func() {
				defer func() { panicked = recover() }()
				got = FromEnv(func(name string) string { return map[string]string{Env: tt.value}[name] })
			}()

			// Assert
			if (got == nil) != tt.wantNil || (panicked != nil) != tt.wantPanics {
				t.Fatalf("FromEnv = %v, panicked %v; want nil %v, a panic %v", got, panicked, tt.wantNil, tt.wantPanics)
			}
			if got != nil {
				if err := got.Close(); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestOwnFrame(t *testing.T) {
	tests := []struct {
		function string
		want     bool
	}{
		{"zettel/logging/clock.System.NewTimer", true},
		{"zettel/logging/clock.Repeat", true},
		{"zettel/logging/clock/census.Caller", true},
		{"zettel/logging/clock/clocktest.(*Fake).NewTimer", true},
		{"zettel/logging/clock_test.TestX", false},
		{"zettel/logging.(*File).expire", false},
		{"zettel/daemon/internal/merge.(*orchestrator).drain.func1", false},
	}
	for _, tt := range tests {
		t.Run(tt.function, func(t *testing.T) {
			// Act and Assert
			if got := ownFrame(tt.function); got != tt.want {
				t.Fatalf("ownFrame = %v, want %v", got, tt.want)
			}
		})
	}
}
