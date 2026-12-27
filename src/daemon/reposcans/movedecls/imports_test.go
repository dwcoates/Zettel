package main

import "testing"

func TestReimport(t *testing.T) {
	const text = `package p

import (
	"os" // the system
	str "strings"

	// Kept for its effect.
	_ "embed"

	"github.com/x/y"

	"zettel/a"
)

import "sort"

var V int
`
	tests := []struct {
		name string
		body string
		used map[string]string
		want string
	}{
		{
			name: "nothing changes, and neither does the file",
			body: text,
			used: map[string]string{"os": "os", "strings": "str", "github.com/x/y": "y", "zettel/a": "a", "sort": "sort"},
			want: text,
		},
		{
			name: "one leaves and one of each kind joins its own",
			body: text,
			used: map[string]string{"os": "os", "github.com/x/y": "y", "sort": "sort", "zettel/a": "a", "bytes": "bytes", "github.com/x/z": "zed", "zettel/b": "b"},
			want: `package p

import (
	"bytes"
	"os" // the system

	// Kept for its effect.
	_ "embed"

	"github.com/x/y"
	zed "github.com/x/z"

	"zettel/a"
	"zettel/b"

	"sort"
)

var V int
`,
		},
		{
			name: "all but the one kept for its effect leave",
			body: text,
			want: "package p\n\nimport (\n\t// Kept for its effect.\n\t_ \"embed\"\n)\n\nvar V int\n",
		},
		{
			name: "a file without imports takes its first, the standard ones above",
			body: "// Package p is p.\npackage p\n\nvar V int\n",
			used: map[string]string{"zettel/a": "a", "os": "os"},
			want: "// Package p is p.\npackage p\n\nimport (\n\t\"os\"\n\n\t\"zettel/a\"\n)\n\nvar V int\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := reimport("p.go", tt.body, tt.used)

			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tt.want {
				t.Errorf("the file is\n%s\nwant\n%s", got, tt.want)
			}
		})
	}
}

func TestReimportRefusesTextThatDoesNotParse(t *testing.T) {
	if _, err := reimport("p.go", "package p\n\nfunc {", nil); err == nil {
		t.Error("a broken file was given its imports")
	}
	if _, err := spent("p.go", "package p\n\nfunc {"); err == nil {
		t.Error("a broken file was called spent")
	}
}
