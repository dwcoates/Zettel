package sourcescan

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"sync"

	"zettel/daemon/reposcans/internal/repofiles"
)

// EVERY GO FILE IS PARSED ONCE A PROCESS. About fifty rules each walk the
// whole daemon's syntax, and each used to parse it again. A tree is shared by
// every rule that asks for its file, so NO RULE CHANGES A TREE.

// files positions the nodes of every tree ParseFile answers.
var files = token.NewFileSet()

// parsed keeps each tree by the file's absolute path and the name its caller
// spelled, since a position reads back the name the file was parsed under.
var parsed sync.Map

// Files is the file set of every tree ParseFile and File.Parse answer.
func Files() *token.FileSet { return files }

// ParseFile parses the Go file at path without its comments or the parser's
// deprecated object resolution. Its nodes are positioned in Files, under path
// as spelled. The tree is shared: it is read, never changed.
func ParseFile(path string) (*ast.File, error) { return parseNamed(path, path) }

// Parse is ParseFile over f, its nodes positioned under f.Name. A File a test
// writes by hand was read from no path, so its own Source is parsed.
func (f File) Parse() (*ast.File, error) {
	if f.path == "" {
		return parseSource(f.Name, f.Source)
	}
	return parseNamed(f.path, f.Name)
}

// Replaced is f with every OLD of its source written NEW. It was read from no
// path: Parse reads the text it holds, so a position in its tree is one in its
// Source, never in the file on disk f came from.
func (f File) Replaced(old, new string) File {
	return File{Name: f.Name, Source: bytes.ReplaceAll(f.Source, []byte(old), []byte(new))}
}

func parseSource(name string, source []byte) (*ast.File, error) {
	return parser.ParseFile(files, name, source, parser.SkipObjectResolution)
}

// parseNamed parses the file at path under name: once a process for a file of
// the checkout, which does not change while the process runs, and afresh for
// any other, which a test may rewrite.
func parseNamed(path, name string) (*ast.File, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	kept, err := repofiles.InCheckout(abs)
	if err != nil {
		return nil, err
	}
	parse := func() (*ast.File, error) {
		source, err := repofiles.ReadFile(abs)
		if err != nil {
			return nil, err
		}
		return parseSource(name, source)
	}
	if !kept {
		return parse()
	}
	type key struct{ abs, name string }
	once, _ := parsed.LoadOrStore(key{abs, name}, sync.OnceValues(parse))
	return once.(func() (*ast.File, error))()
}
