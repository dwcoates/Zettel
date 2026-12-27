package main

import (
	"cmp"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// piece is a run of one source file that moves: a whole declaration, or one
// spec of a group, with the comment that documents it.
type piece struct {
	extent
	target  string
	keyword string // of the group a lone spec leaves, "" for a whole declaration
}

// edit replaces [from, to) of a file.
type edit struct {
	from, to token.Pos
	text     string
}

// planner holds what a plan is worked out from.
type planner struct {
	*module
	wanted  moveSet
	renames map[declaration]string
	// repointing marks a plan that moves nothing and has uses of an alias name
	// its original, which wanted then holds.
	repointing bool
	pieces     map[*source][]piece
	// dissolved holds the groups of declarations nothing is left of, each of
	// whose members goes its own way.
	dissolved map[*source][]*ast.GenDecl
	found     map[declaration]bool
	// left holds the moved declarations the old package still uses, which need
	// an alias there even when nothing outside could name them.
	left map[declaration]bool
	// uses holds what makes one package need another once the moves are made:
	// from the package a moved text goes to, to each package it names, the
	// places that do.
	uses     map[string]map[string][]string
	problems map[string]bool
	// notes is what a reader has to judge (changes.notes).
	notes []string
	// was is what each file outside the packages read held (changes.was).
	was map[string][]byte
}

func newPlanner(m *module, asked spec) *planner {
	return &planner{module: m, wanted: asked.moves, renames: asked.names, pieces: map[*source][]piece{}, dissolved: map[*source][]*ast.GenDecl{},
		found: map[declaration]bool{}, left: map[declaration]bool{}, uses: map[string]map[string][]string{}, problems: map[string]bool{}, was: map[string][]byte{}}
}

// plan works out every file the moves change, or every reason they cannot be
// made. Only the packages that lose a declaration change, and the new ones: an
// alias is left for every moved name others may use.
func (p *planner) plan() (changes, error) {
	for _, pkg := range p.pkgs {
		if !pkg.external {
			for _, file := range pkg.files {
				p.cut(file)
			}
		}
	}
	out := changes{files: map[string][]byte{}}
	arrivals := map[string][]arrival{}
	for _, pkg := range p.pkgs {
		for _, file := range pkg.files {
			p.rewrite(file, &out, arrivals)
		}
	}
	p.refuseCycles()
	p.leaveAliases(arrivals)
	for _, name := range slices.Sorted(maps.Keys(arrivals)) {
		body, err := p.arrive(name, arrivals[name], &out)
		if err != nil {
			p.problem("%v", err)
			continue
		}
		out.files[name] = body
		out.removed = slices.DeleteFunc(out.removed, func(removed string) bool { return removed == name })
	}
	p.refuseWhatNoBuildShows()
	for _, from := range slices.Concat(slices.Collect(maps.Keys(p.wanted)), slices.Collect(maps.Keys(p.renames))) {
		if !p.found[from] {
			p.problem("%s is not declared", from)
		}
	}
	return p.settle(out)
}

// newRepointer plans to have uses of the aliases of the package OLD name the
// originals.
func newRepointer(m *module, old string) (*planner, error) {
	p := newPlanner(m, spec{moves: moveSet{}, names: map[declaration]string{}})
	p.repointing = true
	for alias, original := range m.aliases {
		if alias.pkg == old {
			p.wanted[alias] = original.pkg
			if original.name != alias.name {
				p.renames[alias] = original.name
			}
		}
	}
	if len(p.wanted) == 0 {
		return nil, fmt.Errorf("%s holds no alias", old)
	}
	p.refuseLostInit(old)
	p.refuseWrittenVariables()
	return p, nil
}

// repoint works out the files of PACKAGES that name one of the aliases, so that
// they name the original instead.
func (p *planner) repoint(packages []string) (changes, error) {
	out := changes{files: map[string][]byte{}}
	for _, pkg := range p.pkgs {
		if slices.Contains(packages, pkg.path) {
			for _, file := range pkg.files {
				p.rewrite(file, &out, nil)
			}
		}
	}
	return p.settle(out)
}

// settle answers the changes, or every problem met on the way to them.
func (p *planner) settle(out changes) (changes, error) {
	if len(p.problems) > 0 {
		return changes{}, errors.New("nothing was changed:\n  " + strings.Join(slices.Sorted(maps.Keys(p.problems)), "\n  "))
	}
	slices.Sort(out.removed)
	slices.Sort(p.notes)
	out.notes, out.was = slices.Compact(p.notes), p.was
	for _, pkg := range p.pkgs {
		for _, file := range pkg.files {
			out.was[file.path] = file.body
		}
	}
	return out, nil
}

// refuseCycles refuses the moves when they would have packages import each
// other in a circle, and names what makes each package of the circle need the
// next.
func (p *planner) refuseCycles() {
	imports := func(from string) []string {
		next := slices.Clone(p.imports[from])
		for to := range p.uses[from] {
			next = append(next, to)
		}
		for moved, to := range p.wanted {
			if moved.pkg == from {
				next = append(next, to)
			}
		}
		return next
	}
	reaches := map[string]map[string]bool{}
	reach := func(from string) map[string]bool {
		if seen := reaches[from]; seen != nil {
			return seen
		}
		seen, pending := map[string]bool{}, []string{from}
		for len(pending) > 0 {
			last := pending[len(pending)-1]
			pending = pending[:len(pending)-1]
			for _, to := range imports(last) {
				if !seen[to] {
					seen[to] = true
					pending = append(pending, to)
				}
			}
		}
		reaches[from] = seen
		return seen
	}
	for from, tos := range p.uses {
		for to, places := range tos {
			if reach(to)[from] {
				p.problem("%s and %s would import each other: %s needs %s for %s", min(from, to), max(from, to), from, to, strings.Join(places, ", "))
			}
		}
	}
}

// aliasFile is where a package keeps the names of what has left it, and
// testAliasFile where its tests do.
const (
	aliasFile     = "moved.go"
	testAliasFile = "moved_test.go"
)

// leaveAliases gives each old package a name for what left it, so that nothing
// that uses it has to change with the move.
func (p *planner) leaveAliases(arrivals map[string][]arrival) {
	for _, pkg := range p.pkgs {
		if pkg.external {
			continue
		}
		specs := map[string][]arrival{}
		for _, from := range p.wanted.sorted() {
			object := pkg.types.Scope().Lookup(from.name)
			if from.pkg != pkg.path || object == nil {
				continue
			}
			file := aliasFile
			if strings.HasSuffix(p.fset.Position(object.Pos()).Filename, "_test.go") {
				file = testAliasFile
			}
			if !p.keepsAlias(from, object) {
				continue
			}
			keyword := "var"
			switch o := object.(type) {
			case *types.Const:
				keyword = "const"
			case *types.TypeName:
				keyword = "type"
				if named, ok := o.Type().(*types.Named); ok && named.TypeParams().Len() > 0 {
					p.problem("%s: %s takes type parameters, and an alias for one is not supported", p.at(o.Pos()), from)
				}
			}
			target := p.wanted[from]
			specs[file+keyword] = append(specs[file+keyword], arrival{
				text: from.name + " = " + path.Base(target) + "." + p.newName(from), keyword: keyword,
				imports: map[string]string{p.path + "/" + target: path.Base(target)},
			})
		}
		for _, file := range []string{aliasFile, testAliasFile} {
			name := filepath.Join(p.root, filepath.FromSlash(pkg.path), file)
			for _, keyword := range []string{"type", "const", "var"} {
				arrivals[name] = append(arrivals[name], specs[file+keyword]...)
			}
			if len(arrivals[name]) == 0 {
				delete(arrivals, name)
			}
		}
	}
}

// keepsAlias reports whether the old package keeps a name for FROM, the
// declaration of OBJECT: it still uses it, or others may. Nothing outside a
// package can name what its test files declare.
func (p *planner) keepsAlias(from declaration, object types.Object) bool {
	return p.left[from] || ast.IsExported(from.name) && !strings.HasSuffix(p.fset.Position(object.Pos()).Filename, "_test.go")
}

func (p *planner) problem(message string, args ...any) {
	p.problems[fmt.Sprintf(message, args...)] = true
}

// at names a position for a problem.
func (m *module) at(pos token.Pos) string {
	where := m.fset.Position(pos)
	name, err := filepath.Rel(m.root, where.Filename)
	if err != nil {
		name = where.Filename
	}
	return fmt.Sprintf("%s:%d", name, where.Line)
}

// goes answers where the declaration NAME of the file's package moves, "" for
// one that stays.
func (p *planner) goes(file *source, name string) string {
	d := declaration{pkg: file.pkg.path, name: name}
	target := p.wanted[d]
	if target != "" {
		p.found[d] = true
	}
	return target
}

// cut finds the pieces of FILE that move.
func (p *planner) cut(file *source) {
	low := file.syntax.Name.End()
	for _, decl := range file.syntax.Decls {
		if group, ok := decl.(*ast.GenDecl); ok && group.Tok == token.IMPORT {
			low = group.End()
		}
	}
	extents := extentsOf(p, file, file.syntax.Decls, low, file.syntax.FileEnd)
	for i, decl := range file.syntax.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			name := d.Name.Name
			if d.Recv != nil {
				name = receiver(d.Recv.List[0].Type)
			}
			if target := p.goes(file, name); target != "" {
				p.pieces[file] = append(p.pieces[file], piece{extent: extents[i], target: target})
			}
		case *ast.GenDecl:
			if d.Tok != token.IMPORT && len(d.Specs) > 0 {
				p.cutGroup(file, d, extents[i])
			}
		}
	}
	if len(p.pieces[file]) == 0 {
		return
	}
	if ast.IsGenerated(file.syntax) {
		p.problem("%s is generated: change what generates it", p.at(file.syntax.Pos()))
	}
	if constrained(file) {
		p.problem("%s is built only under some conditions, which would not follow what moves out of it", p.at(file.syntax.Pos()))
	}
}

// extent is a run of a file's text.
type extent struct{ from, to token.Pos }

// extentsOf answers the text of each of NODES, in order, with every comment
// between LOW and HIGH that stands outside them: one behind a node's end on its
// line belongs to that node, any other to the node it stands above, and one
// with nothing below it to the last.
func extentsOf[N ast.Node](p *planner, file *source, nodes []N, low, high token.Pos) []extent {
	line := func(pos token.Pos) int { return p.fset.Position(pos).Line }
	own := make([]extent, len(nodes))
	for i, node := range nodes {
		own[i] = extent{from: node.Pos(), to: node.End()}
		if doc := documented(node); doc != nil {
			own[i].from = doc.Pos()
		}
	}
	out := slices.Clone(own)
	for _, comment := range file.syntax.Comments {
		if comment.Pos() < low || comment.End() > high || line(comment.Pos()) == line(low) {
			continue
		}
		next := 0
		for next < len(own) && own[next].to <= comment.Pos() {
			next++
		}
		behind := next > 0 && line(comment.Pos()) == line(own[next-1].to)
		switch {
		case next < len(own) && own[next].from <= comment.Pos():
			// inside a node
		case next > 0 && (behind || next == len(own)):
			out[next-1].to = max(out[next-1].to, comment.End())
		case next < len(own):
			out[next].from = min(out[next].from, comment.Pos())
		}
	}
	return out
}

// documented is the comment that documents a declaration or a spec.
func documented(node ast.Node) *ast.CommentGroup {
	switch n := node.(type) {
	case *ast.FuncDecl:
		return n.Doc
	case *ast.GenDecl:
		return n.Doc
	case ast.Spec:
		doc, _ := specComments(n)
		return doc
	}
	return nil
}

// cutGroup finds what moves of one const, var or type declaration, whose text
// is WHOLE.
func (p *planner) cutGroup(file *source, d *ast.GenDecl, whole extent) {
	targets := make([]string, len(d.Specs))
	together, stays := true, false
	for i, spec := range d.Specs {
		for j, name := range specNames(spec) {
			target := p.goes(file, name)
			if j > 0 && target != targets[i] {
				p.problem("%s: %s is declared with others that do not move with it", p.at(spec.Pos()), name)
			}
			targets[i] = target
		}
		together = together && targets[i] == targets[0]
		stays = stays || targets[i] == ""
	}
	if together {
		if targets[0] != "" {
			p.pieces[file] = append(p.pieces[file], piece{extent: whole, target: targets[0]})
		}
		return
	}
	extents := extentsOf(p, file, d.Specs, d.Lparen, d.Rparen)
	for i, spec := range d.Specs {
		if d.Tok == token.CONST && ordered(spec) {
			p.problem("%s: the constants of one iota group must move together", p.at(d.Pos()))
			return
		}
		if targets[i] != "" {
			p.pieces[file] = append(p.pieces[file], piece{extent: extents[i], target: targets[i], keyword: d.Tok.String()})
		}
	}
	if stays {
		return
	}
	p.dissolved[file] = append(p.dissolved[file], d)
	if d.Doc != nil {
		p.problem("%s: the comment on this group would be lost, as its members go to different packages: put it on one of them first", p.at(d.Pos()))
	}
}

// ordered reports whether a constant's value depends on its place in its group.
func ordered(spec ast.Spec) bool {
	value, ok := spec.(*ast.ValueSpec)
	if !ok || len(value.Values) == 0 {
		return true
	}
	found := false
	for _, v := range value.Values {
		ast.Inspect(v, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && id.Name == "iota" {
				found = true
			}
			return !found
		})
	}
	return found
}

func specNames(spec ast.Spec) []string {
	switch s := spec.(type) {
	case *ast.TypeSpec:
		return []string{s.Name.Name}
	case *ast.ValueSpec:
		names := make([]string, len(s.Names))
		for i, name := range s.Names {
			names[i] = name.Name
		}
		return names
	}
	return nil
}

func specComments(spec ast.Spec) (doc, comment *ast.CommentGroup) {
	switch s := spec.(type) {
	case *ast.TypeSpec:
		return s.Doc, s.Comment
	case *ast.ValueSpec:
		return s.Doc, s.Comment
	}
	return nil, nil
}

// start is where a declaration's text begins, its documentation included.
func start(doc *ast.CommentGroup, pos token.Pos) token.Pos {
	if doc != nil {
		return doc.Pos()
	}
	return pos
}

// receiver names the type a method is on.
func receiver(expr ast.Expr) string {
	for {
		switch e := expr.(type) {
		case *ast.StarExpr:
			expr = e.X
		case *ast.ParenExpr:
			expr = e.X
		case *ast.IndexExpr:
			expr = e.X
		case *ast.IndexListExpr:
			expr = e.X
		case *ast.Ident:
			return e.Name
		default:
			return ""
		}
	}
}

// arrival is a piece's rewritten text on its way to its new file.
type arrival struct {
	text    string
	keyword string
	imports map[string]string // path to the name the text uses
}

// moving answers the declaration a used object belongs to, and where it moves.
// A method or a field is reached through its value, so it is never one.
func (p *planner) moving(object types.Object) (declaration, string) {
	if object == nil || object.Pkg() == nil {
		return declaration{}, ""
	}
	if object.Parent() != object.Pkg().Scope() {
		return declaration{}, ""
	}
	d := declaration{pkg: strings.TrimPrefix(bare(object.Pkg().Path()), p.path+"/"), name: object.Name()}
	return d, p.wanted[d]
}

// rewrite works out FILE's own new text and the text of each piece that leaves
// it. With no ARRIVALS nothing leaves, and every use of a wanted name is
// pointed at its new package.
func (p *planner) rewrite(file *source, out *changes, arrivals map[string][]arrival) {
	pieces, repointing := p.pieces[file], p.repointing
	inside := func(pos token.Pos) *piece {
		for i := range pieces {
			if pieces[i].from <= pos && pos < pieces[i].to {
				return &pieces[i]
			}
		}
		return nil
	}
	taken := p.names(file)
	stay := &region{imports: map[string]string{}}
	regions := map[*piece]*region{}
	for i := range pieces {
		regions[&pieces[i]] = &region{imports: map[string]string{}}
	}
	where := func(pos token.Pos) (*region, string) {
		if at := inside(pos); at != nil {
			return regions[at], at.target
		}
		return stay, file.pkg.home()
	}
	qualify := func(r *region, home, target string) string {
		if home == target {
			return ""
		}
		full := p.path + "/" + target
		name := taken.importing(full)
		r.imports[full] = name
		return name + "."
	}
	// needs notes that a moved text names something of another package.
	needs := func(id *ast.Ident, r *region, home, target, name string) {
		if r == stay || home == target || strings.HasSuffix(file.path, "_test.go") {
			return
		}
		if p.uses[home] == nil {
			p.uses[home] = map[string][]string{}
		}
		place := name + " at " + p.at(id.Pos())
		if !slices.Contains(p.uses[home][target], place) {
			p.uses[home][target] = append(p.uses[home][target], place)
		}
	}
	point := func(id *ast.Ident, from token.Pos, r *region, home, target, name string) {
		needs(id, r, home, target, name)
		if text := qualify(r, home, target) + name; from != id.Pos() || text != id.Name {
			r.edits = append(r.edits, edit{from: from, to: id.End(), text: text})
		}
	}
	qualified := map[*ast.Ident]bool{}
	ast.Inspect(file.syntax, func(n ast.Node) bool {
		if _, isImport := n.(*ast.ImportSpec); isImport {
			return false
		}
		if selector, ok := n.(*ast.SelectorExpr); ok {
			// A qualified name, `pkg.Name`.
			base, ok := selector.X.(*ast.Ident)
			if !ok {
				return true
			}
			imported, ok := file.pkg.info.Uses[base].(*types.PkgName)
			if !ok {
				return true
			}
			qualified[base], qualified[selector.Sel] = true, true
			r, home := where(selector.Pos())
			d, target := p.moving(file.pkg.info.Uses[selector.Sel])
			switch {
			case target != "" && (r != stay || repointing):
				point(selector.Sel, selector.Pos(), r, home, target, p.newName(d))
			case strings.TrimPrefix(bare(imported.Imported().Path()), p.path+"/") == home:
				// The text arrives in the package it named.
				point(selector.Sel, selector.Pos(), r, home, home, selector.Sel.Name)
			default:
				full := imported.Imported().Path()
				r.imports[full] = base.Name
				if within, ours := strings.CutPrefix(full, p.path+"/"); ours {
					needs(selector.Sel, r, home, within, selector.Sel.Name)
				}
			}
			return true
		}
		id, ok := n.(*ast.Ident)
		if !ok || qualified[id] {
			return true
		}
		object, defines := file.pkg.info.Uses[id], false
		if object == nil {
			object, defines = file.pkg.info.Defs[id], true
		}
		if object == nil || object.Pkg() == nil || object.Pkg() != file.pkg.types {
			return true
		}
		r, home := where(id.Pos())
		if object.Parent() != file.pkg.types.Scope() {
			p.member(file, id, object, home, r)
			return true
		}
		d, target := p.moving(object)
		original, isAlias := p.aliases[d]
		switch {
		case defines && r != stay:
			point(id, id.Pos(), r, home, home, p.newName(d))
		case defines:
		case r == stay && !repointing:
			if target == "" {
				break
			}
			p.left[d] = true
			if name := p.newName(d); !ast.IsExported(name) {
				p.problem("%s: %s moves to %s and is unexported, so %s cannot use it", p.at(id.Pos()), d, target, home)
			}
		case target != "":
			if name := p.newName(d); home != target && !ast.IsExported(name) {
				p.problem("%s: %s moves to %s and is unexported, so %s cannot use it", p.at(id.Pos()), d, target, home)
			}
			point(id, id.Pos(), r, home, target, p.newName(d))
		case r == stay:
		case isAlias:
			point(id, id.Pos(), r, home, original.pkg, original.name)
		default:
			p.problem("%s: what moves to %s needs %s, which stays", p.at(id.Pos()), home, d)
		}
		return true
	})
	if repointing {
		p.comments(file, where)
	}
	p.documentation(file, where)
	for i := range pieces {
		r := regions[&pieces[i]]
		text := p.apply(file, pieces[i].from, pieces[i].to, r.edits)
		name := filepath.Join(p.root, filepath.FromSlash(pieces[i].target), filepath.Base(file.path))
		arrivals[name] = append(arrivals[name], arrival{text: text, keyword: pieces[i].keyword, imports: r.imports})
	}
	if len(pieces) == 0 && len(stay.edits) == 0 {
		return
	}
	for i := range pieces {
		from, to := wholeLines(file, pieces[i].from, pieces[i].to)
		stay.edits = append(stay.edits, edit{from: from, to: to})
	}
	for _, group := range p.dissolved[file] {
		stay.edits = append(stay.edits, edit{from: start(group.Doc, group.Pos()), to: group.End()})
	}
	body := p.apply(file, file.syntax.FileStart, file.syntax.FileEnd, stay.edits)
	empty, err := spent(file.path, body)
	if err != nil {
		p.problem("%s: %v", file.path, err)
		return
	}
	if empty {
		out.removed = append(out.removed, file.path)
		return
	}
	rewritten, err := reimport(file.path, body, stay.imports)
	if err != nil {
		p.problem("%s: %v", file.path, err)
		return
	}
	out.files[file.path] = rewritten
}

// wholeLines widens [from, to) of FILE to the lines it leaves blank.
func wholeLines(file *source, from, to token.Pos) (token.Pos, token.Pos) {
	begin, end := int(from-file.syntax.FileStart), int(to-file.syntax.FileStart)
	for begin > 0 && (file.body[begin-1] == ' ' || file.body[begin-1] == '\t') {
		begin--
	}
	for end < len(file.body) && (file.body[end] == ' ' || file.body[end] == '\t') {
		end++
	}
	if begin > 0 && file.body[begin-1] != '\n' || end < len(file.body) && file.body[end] != '\n' {
		return from, to
	}
	if end < len(file.body) {
		end++
	}
	return file.syntax.FileStart + token.Pos(begin), file.syntax.FileStart + token.Pos(end)
}

// region is one stretch of a file that ends up in one place.
type region struct {
	edits   []edit
	imports map[string]string
}

// newName is what D is called after the moves.
func (p *planner) newName(d declaration) string {
	if name := p.renames[d]; name != "" {
		p.found[d] = true
		return name
	}
	return d.name
}

// member renames a field or method that takes a new name where ID names it,
// and refuses a use, from HOME, of an unexported one of a type that will be in
// another package.
func (p *planner) member(file *source, id *ast.Ident, object types.Object, home string, r *region) {
	if ast.IsExported(id.Name) || object.Parent() != nil {
		return
	}
	owner := p.owner(file, object)
	if owner == "" {
		return
	}
	d := declaration{pkg: file.pkg.home(), name: owner + "." + id.Name}
	if name := p.newName(d); name != d.name {
		r.edits = append(r.edits, edit{from: id.Pos(), to: id.End(), text: name})
		return
	}
	there := p.wanted[declaration{pkg: file.pkg.home(), name: owner}]
	if there == "" {
		there = file.pkg.home()
	}
	if there != home {
		p.problem("%s: %s is unexported and will be in %s, so %s cannot reach it", p.at(id.Pos()), d, there, home)
	}
}

// documentation gives a renamed declaration's comment its new first word.
func (p *planner) documentation(file *source, where func(token.Pos) (*region, string)) {
	rename := func(doc *ast.CommentGroup, d declaration) {
		name := p.renames[d]
		_, old, isMember := strings.Cut(d.name, ".")
		if !isMember {
			old = d.name
		}
		if doc == nil || name == "" || !strings.HasPrefix(doc.List[0].Text, "// "+old+" ") {
			return
		}
		begin := doc.Pos() + token.Pos(len("// "))
		r, _ := where(begin)
		r.edits = append(r.edits, edit{from: begin, to: begin + token.Pos(len(old)), text: name})
	}
	for _, decl := range file.syntax.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			name := d.Name.Name
			if d.Recv != nil {
				name = receiver(d.Recv.List[0].Type) + "." + name
			}
			rename(d.Doc, declaration{pkg: file.pkg.home(), name: name})
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				doc, _ := specComments(spec)
				if doc == nil && len(d.Specs) == 1 {
					doc = d.Doc
				}
				for _, name := range specNames(spec) {
					rename(doc, declaration{pkg: file.pkg.home(), name: name})
				}
			}
		}
	}
}

// owner names the top-level type a field or method is declared in, "" for one
// of a local type or of a type literal in a function.
func (p *planner) owner(file *source, object types.Object) string {
	if field, ok := object.(*types.Var); ok {
		object = field.Origin()
	}
	if method, ok := object.(*types.Func); ok {
		if recv := method.Type().(*types.Signature).Recv(); recv != nil {
			t := recv.Type()
			if pointer, ok := t.(*types.Pointer); ok {
				t = pointer.Elem()
			}
			if named, ok := t.(*types.Named); ok {
				return named.Obj().Name()
			}
		}
	}
	for _, other := range file.pkg.files {
		if object.Pos() < other.syntax.FileStart || object.Pos() >= other.syntax.FileEnd {
			continue
		}
		for _, decl := range other.syntax.Decls {
			group, ok := decl.(*ast.GenDecl)
			if !ok || group.Tok != token.TYPE {
				continue
			}
			for _, spec := range group.Specs {
				if spec.Pos() <= object.Pos() && object.Pos() < spec.End() {
					return spec.(*ast.TypeSpec).Name.Name
				}
			}
		}
	}
	return ""
}

// comments renames `old.Name` to `new.Name` in FILE's comments.
func (p *planner) comments(file *source, where func(token.Pos) (*region, string)) {
	for _, group := range file.syntax.Comments {
		if exampleOutput.MatchString(group.Text()) {
			continue // what the example prints, whatever names it
		}
		for _, comment := range group.List {
			for _, at := range qualifiedName.FindAllStringSubmatchIndex(comment.Text, -1) {
				pkg, name := comment.Text[at[2]:at[3]], comment.Text[at[4]:at[5]]
				for from, target := range p.wanted {
					if from.name == name && path.Base(from.pkg) == pkg {
						begin, end := comment.Pos()+token.Pos(at[2]), comment.Pos()+token.Pos(at[5])
						r, _ := where(begin)
						r.edits = append(r.edits, edit{from: begin, to: end, text: path.Base(target) + "." + p.newName(from)})
						break
					}
				}
			}
		}
	}
}

var exampleOutput = regexp.MustCompile(`(?i)^\s*(unordered )?output:`)

var qualifiedName = regexp.MustCompile(`\b([a-z][a-z0-9]*)\.([A-Z]\w*)`)

// apply answers [from, to) of FILE with EDITS made.
func (p *planner) apply(file *source, from, to token.Pos, edits []edit) string {
	offset := func(pos token.Pos) int { return int(pos - file.syntax.FileStart) }
	slices.SortStableFunc(edits, func(a, b edit) int {
		// Of two that start together the longer replaces the other.
		return cmp.Or(int(a.from-b.from), int(b.to-a.to))
	})
	var out strings.Builder
	at := from
	for _, e := range edits {
		if e.from < at {
			continue // inside a run already replaced
		}
		out.Write(file.body[offset(at):offset(e.from)])
		out.WriteString(e.text)
		at = e.to
	}
	out.Write(file.body[offset(at):offset(to)])
	return out.String()
}

// fileNames gives each package a file may come to import a name free
// everywhere in the file.
type fileNames struct {
	imported map[string]string // import path to name
	used     map[string]bool   // every other identifier of the file
}

func (p *planner) names(file *source) *fileNames {
	n := &fileNames{imported: map[string]string{}, used: map[string]bool{}}
	packages := map[*ast.Ident]bool{}
	for id, object := range file.pkg.info.Uses {
		if _, ok := object.(*types.PkgName); ok {
			packages[id] = true
		}
	}
	for _, spec := range file.syntax.Imports {
		full, _ := strconv.Unquote(spec.Path.Value)
		var object types.Object
		if spec.Name != nil {
			object = file.pkg.info.Defs[spec.Name]
		} else {
			object = file.pkg.info.Implicits[spec]
		}
		if object != nil && object.Name() != "_" && object.Name() != "." {
			n.imported[full] = object.Name()
			n.used[object.Name()] = true
		}
	}
	selected := map[*ast.Ident]bool{}
	ast.Inspect(file.syntax, func(node ast.Node) bool {
		if selector, ok := node.(*ast.SelectorExpr); ok {
			selected[selector.Sel] = true
		}
		if id, ok := node.(*ast.Ident); ok && !selected[id] && !packages[id] && id != file.syntax.Name {
			n.used[id.Name] = true
		}
		return true
	})
	// A name another file of the package declares would hide the import too.
	for _, name := range file.pkg.types.Scope().Names() {
		n.used[name] = true
	}
	return n
}

// importing answers the name FULL is imported under, settling one that nothing
// in the file hides.
func (n *fileNames) importing(full string) string {
	if name := n.imported[full]; name != "" {
		return name
	}
	name := path.Base(full)
	for n.used[name] {
		name += "pkg"
	}
	n.imported[full], n.used[name] = name, true
	return name
}

// arrive writes the file NAME from the pieces that move into it, added to what
// OUT leaves of the file, or else to what the package has under that name.
func (p *planner) arrive(name string, pieces []arrival, out *changes) ([]byte, error) {
	existing, rewritten := out.files[name]
	if !rewritten && !slices.Contains(out.removed, name) {
		body, err := os.ReadFile(name)
		if err != nil && !os.IsNotExist(err) {
			return nil, err
		}
		existing = body
		if err == nil {
			p.was[name] = body
		}
	}
	if existing == nil {
		existing = fmt.Appendf(nil, "package %s\n", path.Base(filepath.ToSlash(filepath.Dir(name))))
	}
	fset := token.NewFileSet()
	syntax, err := parser.ParseFile(fset, name, existing, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	imports := map[string]string{}
	for _, block := range readImports(fset, syntax, string(existing)).blocks {
		for _, entry := range block {
			if !entry.kept() {
				imports[entry.path] = entry.name
			}
		}
	}
	var text strings.Builder
	open := "" // the keyword of the group being written
	for _, piece := range pieces {
		for full, as := range piece.imports {
			if other, clash := imports[full]; clash && other != as {
				return nil, fmt.Errorf("%s: %s is imported as both %s and %s by what moves there", name, full, other, as)
			}
			imports[full] = as
		}
		if open != "" && piece.keyword != open {
			text.WriteString(")\n")
		}
		if piece.keyword != "" && piece.keyword != open {
			text.WriteString("\n" + piece.keyword + " (\n")
		}
		if open = piece.keyword; open == "" {
			text.WriteString("\n")
		}
		text.WriteString(piece.text + "\n")
	}
	if open != "" {
		text.WriteString(")\n")
	}
	return reimport(name, string(existing)+text.String(), imports)
}
