package layout

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type contract struct {
	File          string              `json:"file"`
	InstalledFile string              `json:"installed_file"`
	Entries       map[string][]string `json:"entries"`
	Cases         []struct {
		Name    string `json:"name"`
		Layout  string `json:"layout"`
		Group   string `json:"group"`
		Entry   string `json:"entry"`
		Path    string `json:"path"`
		Refused bool   `json:"refused"`
	} `json:"cases"`
	InstalledCases []struct {
		Name    string  `json:"name"`
		Record  *string `json:"record"`
		Daemon  string  `json:"daemon"`
		Refused bool    `json:"refused"`
	} `json:"installed_cases"`
}

func readContract(t *testing.T) contract {
	t.Helper()
	body, err := os.ReadFile("../../../proto/vocab/layout.json")
	if err != nil {
		t.Fatalf("read the contract: %v", err)
	}
	var c contract
	if err := json.Unmarshal(body, &c); err != nil {
		t.Fatalf("decode the contract: %v", err)
	}
	return c
}

func write(t *testing.T, root, rel, body string) {
	t.Helper()
	file := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatalf("make %s: %v", filepath.Dir(file), err)
	}
	if err := os.WriteFile(file, []byte(body), 0o644); err != nil {
		t.Fatalf("write %s: %v", file, err)
	}
}

func TestTheFilesAreTheContracts(t *testing.T) {
	c := readContract(t)
	if File != c.File || InstalledFile != c.InstalledFile {
		t.Fatalf("files = %s and %s, contract names %s and %s", File, InstalledFile, c.File, c.InstalledFile)
	}
}

func TestTheContractsCases(t *testing.T) {
	for _, tc := range readContract(t).Cases {
		t.Run(tc.Name, func(t *testing.T) {
			// Arrange
			root := t.TempDir()
			write(t, root, File, tc.Layout)

			// Act
			got, err := entry(root, tc.Group, tc.Entry)

			// Assert
			if tc.Refused {
				if err == nil || !strings.Contains(err.Error(), filepath.Join(root, ".zettel", "layout.json")) {
					t.Fatalf("got %q, %v; want a refusal naming the file", got, err)
				}
				return
			}
			if want := filepath.Join(root, filepath.FromSlash(tc.Path)); err != nil || got != want {
				t.Fatalf("got %q, %v; want %q", got, err, want)
			}
		})
	}
}

func TestEveryListedEntryOfThisCheckoutResolves(t *testing.T) {
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	for group, names := range readContract(t).Entries {
		for _, name := range names {
			t.Run(group+"/"+name, func(t *testing.T) {
				if _, err := entry(root, group, name); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

func TestAnAbsentLayoutFileIsRefusedByName(t *testing.T) {
	// Arrange
	root := t.TempDir()

	// Act
	_, sourceErr := SourcePath(root, Vocab)
	_, targetsErr := Targets(root)

	// Assert
	for _, err := range []error{sourceErr, targetsErr} {
		if err == nil || !strings.Contains(err.Error(), filepath.Join(root, ".zettel", "layout.json")) {
			t.Fatalf("got %v; want a refusal naming the file", err)
		}
	}
}

func TestHoldsNamesACheckoutByItsLayoutFile(t *testing.T) {
	root := t.TempDir()
	if Holds(root) {
		t.Fatal("an empty directory holds no layout")
	}
	write(t, root, File, "{}")
	if !Holds(root) {
		t.Fatal("a directory with the layout file is a checkout")
	}
}

const full = `{"sources": {}, "artifacts": {"daemon": "d/zettel", "shim": "s/main.js", "webapp": "w/dist"}}`

func TestTheContractsInstalledCases(t *testing.T) {
	for _, tc := range readContract(t).InstalledCases {
		t.Run(tc.Name, func(t *testing.T) {
			// Arrange
			root := t.TempDir()
			write(t, root, File, full)
			if tc.Record != nil {
				write(t, root, InstalledFile, *tc.Record)
			}

			// Act
			got, err := Installed(root)

			// Assert
			if tc.Refused {
				if err == nil || !strings.Contains(err.Error(), filepath.Join(root, ".zettel", "installed.json")) {
					t.Fatalf("got %+v, %v; want a refusal naming the record", got, err)
				}
				return
			}
			if want := filepath.Join(root, filepath.FromSlash(tc.Daemon)); err != nil || got.Daemon != want {
				t.Fatalf("daemon = %q, %v; want %q", got.Daemon, err, want)
			}
		})
	}
}

func TestAWrittenRecordOutlivesTheLayoutsMove(t *testing.T) {
	// Arrange
	root := t.TempDir()
	write(t, root, File, full)
	before, err := Targets(root)
	if err != nil {
		t.Fatal(err)
	}

	// Act
	if err := WriteInstalled(root, before); err != nil {
		t.Fatal(err)
	}
	write(t, root, File, `{"artifacts": {"daemon": "n/zettel", "shim": "n/main.js", "webapp": "n/dist"}}`)
	got, err := Installed(root)

	// Assert
	if err != nil || got != before {
		t.Fatalf("installed = %+v, %v; want %+v", got, err, before)
	}
}

func TestAnArtifactOutsideTheCheckoutIsNotRecorded(t *testing.T) {
	// Arrange
	root := t.TempDir()
	write(t, root, File, full)

	// Act
	err := WriteInstalled(root, Places{Daemon: "/elsewhere/zettel", Shim: filepath.Join(root, "s"), Webapp: filepath.Join(root, "w")})

	// Assert
	if err == nil {
		t.Fatal("want a refusal")
	}
	if _, statErr := os.Stat(filepath.Join(root, ".zettel", "installed.json")); !os.IsNotExist(statErr) {
		t.Fatalf("a record was written: %v", statErr)
	}
}

func TestARecordIsNotWrittenWhereNoZettelDirectoryStands(t *testing.T) {
	root := t.TempDir()
	at := filepath.Join(root, "x")
	if err := WriteInstalled(root, Places{Daemon: at, Shim: at, Webapp: at}); err == nil {
		t.Fatal("want the write's failure")
	}
}

func TestArtifactEntryIsTheLayoutsPathAsWritten(t *testing.T) {
	tests := []struct {
		name, body, want, wantErr string
	}{
		{name: "the entry", body: `{"artifacts":{"daemon":"src/daemon/bin/zettel"}}`, want: "src/daemon/bin/zettel"},
		{name: "not JSON", body: `{`, wantErr: "is not a JSON object"},
		{name: "no group", body: `{}`, wantErr: `holds no "artifacts" object`},
		{name: "no entry", body: `{"artifacts":{}}`, wantErr: `has no "daemon" entry`},
		{name: "not a string", body: `{"artifacts":{"daemon":7}}`, wantErr: "is not a string"},
		{name: "not clean", body: `{"artifacts":{"daemon":"/abs"}}`, wantErr: "is not a clean path"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			root := t.TempDir()
			file := filepath.Join(root, ".zettel", "layout.json")
			if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, []byte(tc.body), 0o644); err != nil {
				t.Fatal(err)
			}

			// Act
			parsed, parseErr := ParseArtifactEntry([]byte(tc.body), file, Daemon)
			read, readErr := ArtifactEntry(root, Daemon)

			// Assert
			for _, got := range []struct {
				entry string
				err   error
			}{{parsed, parseErr}, {read, readErr}} {
				if tc.wantErr == "" && (got.err != nil || got.entry != tc.want) {
					t.Errorf("entry = %q, %v; want %q", got.entry, got.err, tc.want)
				}
				if tc.wantErr != "" && (got.err == nil || !strings.Contains(got.err.Error(), tc.wantErr) || !strings.Contains(got.err.Error(), file)) {
					t.Errorf("entry = %q, %v; want an error naming %s and %q", got.entry, got.err, file, tc.wantErr)
				}
			}
		})
	}
}

func TestArtifactEntryOfACheckoutWithNoLayoutIsAnError(t *testing.T) {
	// Arrange
	root := t.TempDir()

	// Act
	got, err := ArtifactEntry(root, Daemon)

	// Assert
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("ArtifactEntry = %q, %v; want the missing file", got, err)
	}
}
