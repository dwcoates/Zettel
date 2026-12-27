package reuse

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"zettel/testrun/internal/confine/confinetest"
	"zettel/testrun/internal/run"
	"zettel/testrun/roster"
)

const lockJSON = `{"packages": {
  "": {"name": "shim"},
  "node_modules/a": {"version": "1.0.0", "resolved": "r/a", "integrity": "sha-a"},
  "node_modules/opt": {"version": "2.0.0", "resolved": "r/o", "integrity": "sha-o", "optional": true}
}}`

// npmRecordCase is one case of testdata/npm-records.json, the rule of what an
// installed tree's record may say, which the npm store's own check
// (tools/build/test-build-frontend.sh) runs too. Record is the record's JSON, its raw
// text when it is a string, or absent from disk when it is null. Mismatch is
// what both say of a record that can be read and does not agree.
type npmRecordCase struct {
	Name     string          `json:"name"`
	Lock     json.RawMessage `json:"lock"`
	Record   json.RawMessage `json:"record"`
	Agree    bool            `json:"agree"`
	Mismatch string          `json:"mismatch"`
}

func TestNodeModulesMismatch(t *testing.T) {
	data, err := os.ReadFile("testdata/npm-records.json")
	if err != nil {
		t.Fatal(err)
	}
	var tests []npmRecordCase
	if err := json.Unmarshal(data, &tests); err != nil {
		t.Fatal(err)
	}
	if len(tests) == 0 {
		t.Fatal("testdata/npm-records.json holds no case")
	}
	for _, tt := range tests {
		t.Run(tt.Name, func(t *testing.T) {
			// Arrange
			files := map[string]string{"pkg/package-lock.json": string(tt.Lock)}
			var text string
			if string(tt.Record) != "null" {
				if err := json.Unmarshal(tt.Record, &text); err != nil {
					text = string(tt.Record)
				}
				files["pkg/node_modules/.package-lock.json"] = text
			}
			root := confinetest.WriteTree(t, files)

			// Act
			got, err := NodeModulesMismatch(root, "pkg/node_modules")

			// Assert
			if agree := err == nil && got == ""; agree != tt.Agree || got != tt.Mismatch {
				t.Fatalf("NodeModulesMismatch = %q, %v; want agree %v, mismatch %q", got, err, tt.Agree, tt.Mismatch)
			}
		})
	}
}

func TestNodeModulesMismatchNeedsBothLocks(t *testing.T) {
	// Arrange
	root := confinetest.WriteTree(t, map[string]string{"pkg/package-lock.json": lockJSON})

	// Act
	_, err := NodeModulesMismatch(root, "pkg/node_modules")

	// Assert
	if err == nil || !strings.Contains(err.Error(), ".package-lock.json") {
		t.Fatalf("err = %v, want the missing installed lock named", err)
	}
}

func TestARunOnAStaleInstallRecordsNothing(t *testing.T) {
	// Arrange
	f := newFixture(t)
	write(t, f.d.Repo, "web/package-lock.json", lockJSON)
	write(t, f.d.Repo, "web/node_modules/.package-lock.json", `{"packages": {}}`)
	s := harnessSuite
	s.Reuse = &roster.Reuse{Generated: []string{"web/node_modules/"}}
	v := f.decide(t, Reusing, s, harnessUnits())

	// Act
	f.record(t, Reusing, run.Passed, v)

	// Assert
	if _, ok, _ := f.d.Store.Lookup("harness", v.Units[0].Key.Digest); ok {
		t.Fatal("a run on packages its key does not name was recorded")
	}
	if len(f.log.errs) != 1 || !strings.Contains(f.log.errs[0], "it ran on packages its key does not name") {
		t.Fatalf("errors = %v", f.log.errs)
	}
}
