package main

import (
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
)

// importBlock is the imports of one file, in the blocks blank lines part them
// into.
type importBlock struct {
	blocks [][]importEntry
	// from and to are the bytes of the file the imports take up.
	from, to int
}

// importEntry is one import: its path, its name in the file, and its text with
// the comments on it.
type importEntry struct{ path, name, text string }

// kept reports whether the file wants the import whatever its code names.
func (e importEntry) kept() bool { return e.name == "_" || e.name == "." }

// readImports finds the imports of SYNTAX, parsed from BODY.
func readImports(fset *token.FileSet, syntax *ast.File, body string) importBlock {
	at := func(pos token.Pos) int { return fset.Position(pos).Offset }
	line := func(pos token.Pos) int { return fset.Position(pos).Line }
	found := importBlock{from: at(syntax.Name.End())}
	found.to = found.from
	for _, decl := range syntax.Decls {
		group, ok := decl.(*ast.GenDecl)
		if !ok || group.Tok != token.IMPORT {
			continue
		}
		if len(found.blocks) == 0 {
			found.from = at(start(group.Doc, group.Pos()))
		}
		found.to = at(group.End())
		last := -1
		for _, spec := range group.Specs {
			s := spec.(*ast.ImportSpec)
			begin, end := start(s.Doc, s.Pos()), s.End()
			if s.Doc == nil && !group.Lparen.IsValid() {
				begin = s.Pos()
			}
			if s.Comment != nil {
				end = s.Comment.End()
			}
			full, _ := strconv.Unquote(s.Path.Value)
			entry := importEntry{path: full, name: path.Base(full), text: body[at(begin):at(end)]}
			if s.Name != nil {
				entry.name = s.Name.Name
			}
			if last < 0 || line(begin) > last+1 {
				found.blocks = append(found.blocks, nil)
			}
			found.blocks[len(found.blocks)-1] = append(found.blocks[len(found.blocks)-1], entry)
			last = line(end)
			found.to = max(found.to, at(end))
		}
	}
	return found
}

// with answers the imports a file needs that uses USED, path to name: those it
// has and still uses, and the rest added to the block of their kind.
func (b importBlock) with(used map[string]string) (importBlock, bool) {
	next, changed := importBlock{from: b.from, to: b.to}, false
	have := map[string]bool{}
	for _, block := range b.blocks {
		var kept []importEntry
		for _, entry := range block {
			if _, still := used[entry.path]; !still && !entry.kept() {
				changed = true
				continue
			}
			have[entry.path] = have[entry.path] || !entry.kept()
			kept = append(kept, entry)
		}
		if len(kept) > 0 {
			next.blocks = append(next.blocks, kept)
		}
	}
	for _, full := range slices.Sorted(maps.Keys(used)) {
		if have[full] {
			continue
		}
		changed = true
		entry := importEntry{path: full, name: used[full], text: strconv.Quote(full)}
		if path.Base(full) != entry.name {
			entry.text = entry.name + " " + entry.text
		}
		at := slices.IndexFunc(next.blocks, func(block []importEntry) bool { return kindOf(block[0].path) == kindOf(full) })
		switch {
		case at >= 0:
			next.blocks[at] = append(next.blocks[at], entry)
		case kindOf(full) == standard:
			next.blocks = slices.Insert(next.blocks, 0, []importEntry{entry})
		default:
			next.blocks = append(next.blocks, []importEntry{entry})
		}
	}
	return next, changed
}

// The kinds of import a file keeps in blocks of their own.
const (
	standard = iota
	outside
	ours
)

func kindOf(full string) int {
	first, _, _ := strings.Cut(full, "/")
	switch {
	case first == "zettel":
		return ours
	case strings.Contains(first, "."):
		return outside
	}
	return standard
}

func (b importBlock) String() string {
	if len(b.blocks) == 0 {
		return ""
	}
	var blocks []string
	for _, block := range b.blocks {
		var lines []string
		for _, entry := range block {
			lines = append(lines, "\t"+entry.text+"\n")
		}
		blocks = append(blocks, strings.Join(lines, ""))
	}
	return "import (\n" + strings.Join(blocks, "\n") + ")\n"
}

// reimport gives BODY, the text of the file NAME, the imports that USED names,
// and formats it.
func reimport(name, body string, used map[string]string) ([]byte, error) {
	fset := token.NewFileSet()
	syntax, err := parser.ParseFile(fset, name, body, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	imports, changed := readImports(fset, syntax, body).with(used)
	if changed {
		body = body[:imports.from] + "\n\n" + imports.String() + body[imports.to:]
	}
	formatted, err := format.Source([]byte(body))
	if err != nil {
		return nil, fmt.Errorf("format %s: %w", name, err)
	}
	return formatted, nil
}

// spent reports whether BODY, the text of the file NAME, holds nothing worth a
// file: no declaration, no comment, and no import there for its effect.
func spent(name, body string) (bool, error) {
	fset := token.NewFileSet()
	syntax, err := parser.ParseFile(fset, name, body, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return false, err
	}
	for _, decl := range syntax.Decls {
		if group, ok := decl.(*ast.GenDecl); !ok || group.Tok != token.IMPORT {
			return false, nil
		}
	}
	for _, block := range readImports(fset, syntax, body).blocks {
		if slices.ContainsFunc(block, importEntry.kept) {
			return false, nil
		}
	}
	return len(syntax.Comments) == 0, nil
}
