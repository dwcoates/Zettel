package main

import (
	"errors"
	"fmt"
	"go/ast"
	"go/scanner"
	"go/token"
	"go/types"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// verify builds the tree OUT would leave, tests included and without writing
// it, and holds it to the one it comes from: every declaration is where the
// moves put it, with every literal and operator it had, and every name in it
// still names what it named. A move that would lose, capture or repoint
// anything is refused here, whatever the reason.
func (p *planner) verify(out changes) error {
	dir, err := os.MkdirTemp("", "movedecls")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	overlay, err := out.overlay(dir)
	if err != nil {
		return err
	}
	touched := map[string]bool{}
	for _, pkg := range p.pkgs {
		touched[pkg.path] = true
	}
	if !p.repointing {
		for _, target := range p.wanted {
			touched[target] = true
		}
	}
	after, err := load(p.root, func(path string) bool { return touched[path] }, &out, overlay)
	if err != nil {
		text := err.Error()
		for i, name := range slices.Sorted(maps.Keys(out.files)) {
			if real, err := filepath.Rel(p.root, name); err == nil {
				text = strings.ReplaceAll(text, stagedAt(dir, i), "the planned "+real)
			}
		}
		return fmt.Errorf("nothing was changed: the planned tree does not build: %s", text)
	}
	was, is := p.reads(p.module, after), p.reads(after, after)
	var found []string
	for text, places := range was.declared {
		if extra := len(places) - len(is.declared[text]); extra > 0 {
			found = append(found, fmt.Sprintf("%s: would not mean the same, or be lost", places[0]))
		}
	}
	for text, places := range is.declared {
		if len(places) > len(was.declared[text]) {
			found = append(found, fmt.Sprintf("%s in the planned tree is no declaration of this one", places[0]))
		}
	}
	for effect, place := range was.effects {
		if is.effects[effect] == "" {
			found = append(found, fmt.Sprintf("%s: the import for its effect would be lost", place))
		}
	}
	// A comment may take a new name, so comments are counted, and named only when
	// the count is off.
	if len(was.comments) != len(is.comments) {
		for _, comment := range was.comments {
			if !slices.ContainsFunc(is.comments, func(c said) bool { return c.text == comment.text }) {
				found = append(found, fmt.Sprintf("%s: this comment would be lost, or stands on what would be: %s", comment.at, comment.text))
			}
		}
		found = append(found, fmt.Sprintf("the tree holds %d comments and the planned one %d", len(was.comments), len(is.comments)))
	}
	if len(found) > 0 {
		slices.Sort(found)
		return errors.New("nothing was changed: the planned tree is not this one with its declarations moved:\n  " + strings.Join(found, "\n  "))
	}
	return nil
}

// reading is what a tree says, whatever file and package its text stands in.
type reading struct {
	*planner
	// tree is the one read, and after the one that has seen the moves.
	tree, after *module
	// declared holds the places each declaration's meaning is written at.
	declared map[string][]string
	// effects holds the imports made for their effect, by package.
	effects map[string]string
	// comments holds every line of them.
	comments []said
}

// said is a comment and where it stands.
type said struct{ at, text string }

func (p *planner) reads(tree, after *module) *reading {
	r := &reading{planner: p, tree: tree, after: after, declared: map[string][]string{}, effects: map[string]string{}}
	for _, pkg := range tree.pkgs {
		for _, file := range pkg.files {
			r.read(file)
		}
	}
	return r
}

// moved reports whether the tree read has seen the moves.
func (r *reading) moved() bool { return r.tree == r.after }

// final is where D is once the moves are made, any alias followed.
func (r *reading) final(d declaration) declaration {
	if target := r.wanted[d]; target != "" && !r.moved() {
		d = declaration{pkg: target, name: r.newName(d)}
	}
	for {
		original, ok := r.after.aliases[d]
		if !ok {
			return d
		}
		d = original
	}
}

// leftBehind reports whether D, declared in FILE, is the alias a move left.
func (r *reading) leftBehind(file *source, d declaration) bool {
	if base := filepath.Base(file.path); !r.moved() || r.repointing || base != aliasFile && base != testAliasFile {
		return false
	}
	target := r.wanted[d]
	return target != "" && r.after.aliases[d] == declaration{pkg: target, name: r.newName(d)}
}

// read notes everything FILE says.
func (r *reading) read(file *source) {
	home, test := file.pkg.home(), strings.HasSuffix(file.path, "_test.go")
	for _, spec := range file.syntax.Imports {
		if spec.Name != nil && spec.Name.Name == "_" {
			r.effects[home+" "+spec.Path.Value] = r.tree.at(spec.Pos())
		}
	}
	for _, group := range file.syntax.Comments {
		for _, comment := range group.List {
			r.comments = append(r.comments, said{at: r.tree.at(comment.Pos()), text: comment.Text})
		}
	}
	words := r.words(file)
	note := func(name string, keyword token.Token, doc *ast.CommentGroup, from, to token.Pos, value string) {
		d := declaration{pkg: home, name: name}
		if r.leftBehind(file, d) {
			return
		}
		tokens, lands := []string{keyword.String()}, home
		if target := r.wanted[d]; target != "" && !r.moved() && !r.repointing {
			lands = target
		}
		if doc != nil {
			for _, comment := range doc.List {
				if strings.HasPrefix(comment.Text, "//go:") {
					tokens = append(tokens, comment.Text)
				}
			}
		}
		for _, w := range words {
			if from <= w.pos && w.pos < to {
				tokens = append(tokens, w.text)
			}
		}
		text := fmt.Sprintf("%s test=%t %s %s", lands, test, strings.Join(numbered(tokens), " "), value)
		r.declared[text] = append(r.declared[text], r.tree.at(from))
	}
	for _, decl := range file.syntax.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			name := d.Name.Name
			if d.Recv != nil {
				name = receiver(d.Recv.List[0].Type)
			}
			note(name, token.FUNC, d.Doc, d.Pos(), d.End(), "")
		case *ast.GenDecl:
			if d.Tok == token.IMPORT {
				continue
			}
			for _, spec := range d.Specs {
				doc, _ := specComments(spec)
				if doc == nil {
					doc = d.Doc
				}
				note(specNames(spec)[0], d.Tok, doc, spec.Pos(), spec.End(), constants(file, spec))
			}
		}
	}
}

// constants is the values of the constants SPEC declares, which one of an iota
// group takes from its place.
func constants(file *source, spec ast.Spec) string {
	value, ok := spec.(*ast.ValueSpec)
	if !ok {
		return ""
	}
	var values []string
	for _, name := range value.Names {
		if constant, ok := file.pkg.info.Defs[name].(*types.Const); ok {
			values = append(values, constant.Val().ExactString())
		}
	}
	return strings.Join(values, ",")
}

// word is one token of a file, spelled by what it means.
type word struct {
	pos  token.Pos
	text string
}

// localWord stands for a local name until numbered counts it.
const localWord = "local "

// words answers the tokens of FILE. A name is spelled by the declaration it
// names, without the package it is reached through, a local one by the object
// it names, and the semicolons a line's end stands for are left out.
func (r *reading) words(file *source) []word {
	named := map[token.Pos]types.Object{}
	// beside holds what a name says besides: the embedded fields a member is
	// reached through, and the name an embedded type gives its field.
	beside := map[token.Pos]string{}
	ast.Inspect(file.syntax, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.SelectorExpr:
			if selection := file.pkg.info.Selections[n]; selection != nil {
				through := selection.Index()
				beside[n.Sel.Pos()] = fmt.Sprint(" through ", through[:len(through)-1])
			}
		case *ast.Ident:
			defined := file.pkg.info.Defs[n]
			if named[n.Pos()] = file.pkg.info.Uses[n]; named[n.Pos()] == nil {
				named[n.Pos()] = defined
			} else if defined != nil {
				beside[n.Pos()] = " as " + defined.Name()
			}
		}
		return true
	})
	var out []word
	fset := token.NewFileSet()
	var s scanner.Scanner
	s.Init(fset.AddFile(file.path, -1, len(file.body)), file.body, nil, 0)
	qualifier := false
	for {
		pos, tok, literal := s.Scan()
		if tok == token.EOF {
			return out
		}
		if tok == token.SEMICOLON {
			continue
		}
		if qualifier { // the period behind a package's name
			qualifier = false
			continue
		}
		here := file.syntax.FileStart + token.Pos(fset.Position(pos).Offset)
		text := tok.String()
		if tok.IsLiteral() {
			text = literal
		}
		if tok == token.IDENT {
			object := named[here]
			if _, isPackage := object.(*types.PkgName); isPackage {
				qualifier = true
				continue
			}
			text = r.meaning(file, literal, object) + beside[here]
		}
		out = append(out, word{pos: here, text: text})
	}
}

// meaning spells what a name is.
func (r *reading) meaning(file *source, literal string, object types.Object) string {
	if object == nil || literal == "_" {
		return literal
	}
	if object.Pkg() == nil {
		return "builtin." + object.Name()
	}
	if object.Parent() == object.Pkg().Scope() {
		within, ours := strings.CutPrefix(bare(object.Pkg().Path()), r.path+"/")
		if !ours {
			return within + "." + object.Name()
		}
		return "at " + r.final(declaration{pkg: within, name: object.Name()}).String()
	}
	if isMember(object) {
		if !r.moved() && !ast.IsExported(object.Name()) && object.Pkg() == file.pkg.types {
			if owner := r.owner(file, object); owner != "" {
				return "." + strings.TrimPrefix(r.newName(declaration{pkg: file.pkg.home(), name: owner + "." + object.Name()}), owner+".")
			}
		}
		return "." + object.Name()
	}
	return fmt.Sprintf("%s%p", localWord, object)
}

// isMember reports whether OBJECT is a field or a method.
func isMember(object types.Object) bool {
	switch o := object.(type) {
	case *types.Var:
		return o.IsField()
	case *types.Func:
		return o.Type().(*types.Signature).Recv() != nil
	}
	return false
}

// numbered replaces each local name of a declaration by its place among them,
// which is the same wherever the declaration stands.
func numbered(words []string) []string {
	places := map[string]string{}
	for i, w := range words {
		if !strings.HasPrefix(w, localWord) {
			continue
		}
		if places[w] == "" {
			places[w] = fmt.Sprintf("%s%d", localWord, len(places))
		}
		words[i] = places[w]
	}
	return words
}
