package reuse

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"go/scanner"
	"go/token"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/descriptorpb"
)

// THE GENERATED PROTOBUF CODE IS READ BY ITS SYMBOLS, NEVER BY ITS BYTES
// (owner ruling, 2026-11-13). A .proto edit regenerates whole files, and
// hashing them re-ran every unit whose build graph reached a binding though
// most of them name nothing that changed (a comment-only edit re-ran all 333
// suite units of the 2026-11-13 run). A unit's key instead holds the
// fingerprint of every message, enum and service its own code names, closed
// over what each of them contains, read from the descriptor each generated
// file holds (ReadBindings), which has no source info -- so a comment changes
// no fingerprint, and a symbol's change re-runs exactly the units that name
// it, or name something holding it.
//
// THE NAMING IS OVER-APPROXIMATED, NEVER UNDER. A symbol is named when any
// identifier of a unit's non-generated input is one of its generated names,
// or begins with one followed by "_" (a oneof arm, a nested type, an enum
// value), so a mention in a string counts, and outside Go one in a comment
// (namingText). Code that names a whole generated file (its File_ or file_
// descriptor) names every symbol of the file, and code that walks the global
// registry names every symbol the unit links -- that of every generated file
// it reads, which is all a registry holds. A symbol is only ever reached
// downward: code handed one message can reach another its text never names
// through the file that declares both, so what reaches a file's descriptor
// counts as a registry walk (globalTokens).
//
// A NAME COUNTS ONLY IN A UNIT THAT READS THE GENERATED FILE DECLARING IT, since
// no code uses a symbol it never loads. The main service is called Zettel, as the
// product is, and until 2026-12-26 a comment naming the product keyed its unit on
// every message the service takes or answers: 4,065 symbols, for a webapp test
// that uses none.
//
// A NAME IN A GO COMMENT NAMES NOTHING, since no code uses a symbol through one
// (withoutComments says which comments a compiler acts on). The comment is in the
// key all the same: the file that holds it is keyed by its bytes.
//
// A SERVICE'S BARE NAME IS A NAME IN TYPESCRIPT ALONE, whose generated code
// exports a constant spelled so. Go's has no such identifier, so a string that
// says "Zettel's log files" names nothing. What names a service in Go is each
// identifier its generated client package exports, its file's descriptor, a
// registry walk, and its name written as a name is (namesAService): in a URL's
// path, or as what a descriptor is asked for. Code handed a service's client,
// handler or descriptor by another package names none of these, but the package
// that made it does, and its text is an input of the same unit, as is that of
// every program of the checkout the unit starts.
//
// A SYMBOL'S FINGERPRINT HOLDS WHAT ITS FILE SAYS OF IT TOO: the syntax or
// edition and the file's options decide how a field is read and what code is
// generated for it (fileFacts).

// Bindings is the index of the generated protobuf code's symbols: where the
// generated code lives, and each symbol's names, fingerprint and contents.
type Bindings struct {
	// Roots are the repository-relative directories of generated code, each
	// ending in "/".
	Roots []string
	// symbols is every symbol, by index.
	symbols []bindingSymbol
	// byToken maps each generated name to the symbols it names.
	byToken map[string][]int
	// byService maps each service's bare name to the services of Go's code
	// called so, which it names only where namesAService says it does.
	byService map[string][]int
	// byFull maps each symbol to its index.
	byFull map[inLanguage]int
	// byProto maps each .proto file to the symbols it declares, which a
	// registry walk over a generated file of it reaches.
	byProto map[inLanguage][]int
	// unreadable is each generated file whose descriptor could not be read, by
	// repository-relative path. Only a unit that reads it fails for it
	// (addBindings).
	unreadable map[string]error
}

// UnreadableBindingError is generated code whose descriptor could not be read.
// It is the checkout's defect, so it fails the suites that read the file alone
// (FailsItsSuiteAlone).
type UnreadableBindingError struct {
	// Path is the generated file's repository-relative path.
	Path string
	Err  error
}

func (e *UnreadableBindingError) Error() string {
	return fmt.Sprintf("reuse: the symbols of the generated file %s cannot be read: %v", e.Path, e.Err)
}

func (e *UnreadableBindingError) Unwrap() error { return e.Err }

func (e *UnreadableBindingError) suiteDefect() {}

// inLanguage is a symbol's full name, or a .proto file's, as one language's
// generated code has it.
type inLanguage struct{ lang, name string }

// bindingSymbol is one message, enum or service of one language's generated
// code.
type bindingSymbol struct {
	lang, full  string
	fingerprint string
	// refs are the full names of the symbols it contains: a message's field
	// types, a service's request and response types.
	refs []string
}

// globalTokens are the identifiers of code that walks every registered
// descriptor, or a message's whole file, from which it reaches every file that
// one imports: in Go, and in TypeScript. A walk up to a file through Parent
// names FileDescriptor, the type it must assert to list anything.
var globalTokens = []string{"protoregistry", "protodesc", "GlobalFiles", "GlobalTypes", "ParentFile", "FileDescriptor",
	"DescFile", "createRegistry", "createFileRegistry", "createMutableRegistry"}

// fileWalk is the same walk made through a member no token tells apart: a
// schema's file in TypeScript, and a Go file descriptor's imports. Neither is
// seen when the schema or the descriptor was first given another name.
var fileWalk = regexp.MustCompile(`Schema\.file\b|\bFile_\w+\.Imports\b`)

// NewBindings indexes the descriptors of each language's generated code (by
// bindingLanguage.name), which lives under ROOTS.
func NewBindings(roots []string, sets map[string]*descriptorpb.FileDescriptorSet) (*Bindings, error) {
	b := &Bindings{Roots: roots, byToken: map[string][]int{}, byService: map[string][]int{}, byFull: map[inLanguage]int{}, byProto: map[inLanguage][]int{}, unreadable: map[string]error{}}
	for _, lang := range sortedKeys(sets) {
		for _, f := range sets[lang].GetFile() {
			if err := b.addFile(lang, f); err != nil {
				return nil, err
			}
		}
	}
	return b, nil
}

// addFile records every symbol of one .proto file's descriptor.
func (b *Bindings) addFile(lang string, f *descriptorpb.FileDescriptorProto) error {
	facts, err := fileFacts(f)
	if err != nil {
		return err
	}
	in := symbolsOf{b: b, lang: lang, pkg: f.GetPackage(), facts: facts}
	first := len(b.symbols)
	for _, m := range f.GetMessageType() {
		if err := in.addMessage(nil, m); err != nil {
			return err
		}
	}
	for _, e := range f.GetEnumType() {
		if err := in.addEnum(nil, e); err != nil {
			return err
		}
	}
	for _, s := range f.GetService() {
		if err := in.addService(s); err != nil {
			return err
		}
	}
	for _, x := range f.GetExtension() {
		if err := in.addExtension(nil, x); err != nil {
			return err
		}
	}
	// THE FILE'S OWN DESCRIPTOR names every symbol it declares.
	base := strings.TrimSuffix(f.GetName(), ".proto")
	var inFile []int
	for i := first; i < len(b.symbols); i++ {
		inFile = append(inFile, i)
	}
	for _, token := range []string{"File_" + goSanitized(base) + "_proto", "file_" + strings.NewReplacer("/", "_", "-", "_", ".", "_").Replace(base)} {
		b.byToken[token] = append(b.byToken[token], inFile...)
	}
	b.byProto[inLanguage{lang, f.GetName()}] = inFile
	return nil
}

// symbolsOf adds the symbols of one package of one language's code to b.
type symbolsOf struct {
	b         *Bindings
	lang, pkg string
	// facts is what the symbols' file says of them all (fileFacts).
	facts []byte
}

// fileFacts is what a .proto file says of every symbol it declares: its name
// and package, its syntax or edition, its options, and the files it makes
// public under its own name. Its imports are left out, since a symbol names
// each one it uses (bindingSymbol.refs).
func fileFacts(f *descriptorpb.FileDescriptorProto) ([]byte, error) {
	of := &descriptorpb.FileDescriptorProto{Name: f.Name, Package: f.Package, Syntax: f.Syntax, Edition: f.Edition, Options: f.Options}
	for _, i := range f.GetPublicDependency() {
		if int(i) >= len(f.GetDependency()) {
			return nil, fmt.Errorf("reuse: %s makes its import %d public, and has %d", f.GetName(), i, len(f.GetDependency()))
		}
		of.Dependency = append(of.Dependency, f.GetDependency()[i])
	}
	raw, err := proto.MarshalOptions{Deterministic: true}.Marshal(of)
	if err != nil {
		return nil, fmt.Errorf("reuse: read what %s says of its symbols: %w", f.GetName(), err)
	}
	return raw, nil
}

// add records one symbol under its full name and TOKENS.
func (in symbolsOf) add(full string, desc proto.Message, refs []string, tokens ...string) error {
	raw, err := proto.MarshalOptions{Deterministic: true}.Marshal(desc)
	if err != nil {
		return fmt.Errorf("reuse: fingerprint %s: %w", full, err)
	}
	// The length first, so no two pairs hash alike.
	sum := sha256.Sum256(append(strconv.AppendInt(nil, int64(len(in.facts)), 10), slices.Concat([]byte{' '}, in.facts, raw)...))
	b, i := in.b, len(in.b.symbols)
	b.symbols = append(b.symbols, bindingSymbol{lang: in.lang, full: full, fingerprint: hex.EncodeToString(sum[:]), refs: refs})
	b.byFull[inLanguage{in.lang, full}] = i
	seen := map[string]bool{}
	for _, t := range tokens {
		if t != "" && !seen[t] {
			seen[t] = true
			b.byToken[t] = append(b.byToken[t], i)
		}
	}
	return nil
}

// names is a nested symbol's generated names: the Go spelling and the
// TypeScript one (its proto names joined by "_"), and the latter's Schema.
func names(path []string) []string {
	goParts := make([]string, len(path))
	for i, p := range path {
		goParts[i] = goCamelCase(p)
	}
	goName, tsName := strings.Join(goParts, "_"), strings.Join(path, "_")
	return []string{goName, tsName, tsName + "Schema", goName + "Schema"}
}

func (in symbolsOf) addMessage(outer []string, m *descriptorpb.DescriptorProto) error {
	path := append(append([]string{}, outer...), m.GetName())
	full := in.pkg + "." + strings.Join(path, ".")
	var refs []string
	for _, f := range m.GetField() {
		if t := f.GetTypeName(); t != "" {
			refs = append(refs, strings.TrimPrefix(t, "."))
		}
	}
	for _, n := range m.GetNestedType() {
		refs = append(refs, full+"."+n.GetName())
	}
	for _, e := range m.GetEnumType() {
		refs = append(refs, full+"."+e.GetName())
	}
	if err := in.add(full, m, refs, names(path)...); err != nil {
		return err
	}
	for _, n := range m.GetNestedType() {
		if err := in.addMessage(path, n); err != nil {
			return err
		}
	}
	for _, e := range m.GetEnumType() {
		if err := in.addEnum(path, e); err != nil {
			return err
		}
	}
	for _, x := range m.GetExtension() {
		if err := in.addExtension(path, x); err != nil {
			return err
		}
	}
	return nil
}

// addExtension records an extension, which Go names E_ and its nested name.
func (in symbolsOf) addExtension(outer []string, x *descriptorpb.FieldDescriptorProto) error {
	path := append(append([]string{}, outer...), x.GetName())
	refs := []string{strings.TrimPrefix(x.GetExtendee(), ".")}
	if t := x.GetTypeName(); t != "" {
		refs = append(refs, strings.TrimPrefix(t, "."))
	}
	spelled := names(path)
	return in.add(in.pkg+"."+strings.Join(path, "."), x, refs, "E_"+spelled[0], spelled[1])
}

func (in symbolsOf) addEnum(outer []string, e *descriptorpb.EnumDescriptorProto) error {
	path := append(append([]string{}, outer...), e.GetName())
	return in.add(in.pkg+"."+strings.Join(path, "."), e, nil, names(path)...)
}

// addService records a service under the names its generated code gives it.
//
// A PROCEDURE'S CONSTANT NAMES THE WHOLE SERVICE, not its one call: it is a
// string, by which a library whose text no key reads can find the service in
// the registry, and every call from there.
func (in symbolsOf) addService(s *descriptorpb.ServiceDescriptorProto) error {
	name := s.GetName()
	tokens := []string{name + "Client", name + "Handler", "New" + name + "Client", "New" + name + "Handler",
		name + "Name", "Unimplemented" + name + "Handler"}
	var refs []string
	for _, m := range s.GetMethod() {
		tokens = append(tokens, name+m.GetName()+"Procedure")
		refs = append(refs, strings.TrimPrefix(m.GetInputType(), "."), strings.TrimPrefix(m.GetOutputType(), "."))
	}
	if in.lang == "ts" {
		tokens = append(tokens, name)
	} else {
		in.b.byService[name] = append(in.b.byService[name], len(in.b.symbols))
	}
	return in.add(in.pkg+"."+name, s, refs, tokens...)
}

// Bound reports whether the repository-relative path rel is generated code
// read by its symbols: a file under a root in one of bindingLanguages.
func (b *Bindings) Bound(rel string) bool {
	if languageOf(rel) == "" {
		return false
	}
	for _, root := range b.Roots {
		if strings.HasPrefix(rel, root) {
			return true
		}
	}
	return false
}

// namingText is what of file P's content DATA names symbols: a Go file's text
// less its comments (withoutComments), and any other file's whole.
func namingText(p string, data []byte) []byte {
	if strings.HasSuffix(p, ".go") {
		return withoutComments(data)
	}
	return data
}

// withoutComments is the Go source SRC with a space in place of each comment the
// compiler does not act on (isDirective). A file that imports "C", whose
// comments hold the C it compiles, and one that does not scan are answered
// whole.
func withoutComments(src []byte) []byte {
	file := token.NewFileSet().AddFile("", -1, len(src))
	var s scanner.Scanner
	s.Init(file, src, func(token.Position, string) {}, scanner.ScanComments)
	var out []byte
	kept := 0
	for {
		pos, tok, lit := s.Scan()
		switch {
		case s.ErrorCount > 0:
			return src
		case tok == token.EOF:
			return append(out, src[kept:]...)
		case tok == token.STRING && (lit == `"C"` || lit == "`C`"):
			return src
		case tok == token.COMMENT && !isDirective(lit):
			// The scanner drops carriage returns from LIT, so the comment's end
			// is found in SRC.
			from := file.Offset(pos)
			to := len(src)
			if strings.HasPrefix(lit, "/*") {
				to = from + 2 + bytes.Index(src[from+2:], []byte("*/")) + 2
			} else if n := bytes.IndexByte(src[from:], '\n'); n >= 0 {
				to = from + n
			}
			out = append(append(out, src[kept:from]...), ' ')
			kept = to
		}
	}
}

// isDirective reports whether the Go comment LIT is one the compiler or cgo acts
// on: //go: (//go:linkname names a symbol), //export, and a line directive.
func isDirective(lit string) bool {
	for _, d := range []string{"//go:", "//export ", "//line ", "/*line "} {
		if strings.HasPrefix(lit, d) {
			return true
		}
	}
	return false
}

// identifier is one identifier of source text.
var identifier = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_]*`)

// namesAService reports whether the identifier at TEXT[FROM:TO], a service's
// bare name, is written there as the service's: after a ".", as in its full name
// and a call's URL, or opening a string that ends with it or goes on with a "/".
// A string that opens a sentence with it ("Zettel's log files") does not. Nor is
// a name seen that is put together some other way and handed to a library that
// looks it up in the registry, which no library of the checkout's modules does.
func namesAService(text []byte, from, to int) bool {
	if from == 0 {
		return false
	}
	switch before := text[from-1]; before {
	case '.':
		return true
	case '"', '`', '\'':
		// A "\" closes a string quoted within another.
		return to < len(text) && (text[to] == before || text[to] == '/' || text[to] == '\\')
	}
	return false
}

// Named is the symbols TEXT names, as indices: each identifier that is a
// generated name, each that begins with one followed by "_", and each service
// of Go's code named as one (namesAService); and whether it walks the global
// registry, which names every symbol its unit links (Linked).
func (b *Bindings) Named(text []byte) ([]int, bool) {
	hit := map[int]bool{}
	global := fileWalk.Match(text)
	for _, at := range identifier.FindAllIndex(text, -1) {
		token := string(text[at[0]:at[1]])
		if slices.Contains(globalTokens, token) {
			global = true
		}
		for _, i := range b.byToken[token] {
			hit[i] = true
		}
		if services := b.byService[token]; services != nil && namesAService(text, at[0], at[1]) {
			for _, i := range services {
				hit[i] = true
			}
		}
		for at := strings.IndexByte(token, '_'); at > 0; {
			for _, i := range b.byToken[token[:at]] {
				hit[i] = true
			}
			next := strings.IndexByte(token[at+1:], '_')
			if next < 0 {
				break
			}
			at += next + 1
		}
	}
	out := make([]int, 0, len(hit))
	for i := range hit {
		out = append(out, i)
	}
	sort.Ints(out)
	return out, global
}

// Linked is the symbols of the .proto file the generated file at the
// repository-relative path GEN was generated from, in GEN's own language; none
// for a file no .proto generated.
func (b *Bindings) Linked(gen string) []int {
	lang := languageOf(gen)
	if lang == "" {
		return nil
	}
	for _, root := range b.Roots {
		if rest, ok := strings.CutPrefix(gen, root); ok {
			_, rest, _ = strings.Cut(rest, "/")
			return b.byProto[inLanguage{lang, protoOf(rest, lang)}]
		}
	}
	return nil
}

// Fingerprints is every symbol NAMED reaches in the code of LANGS, closed over
// what each contains, by full name. A symbol has one fingerprint in every
// language generated from the same source; where the languages differ, it has
// each.
func (b *Bindings) Fingerprints(named []int, langs map[string]bool) map[string]string {
	found := map[string]map[string]bool{}
	done := map[int]bool{}
	queue := append([]int{}, named...)
	for len(queue) > 0 {
		i := queue[0]
		queue = queue[1:]
		s := b.symbols[i]
		if done[i] || !langs[s.lang] {
			continue
		}
		done[i] = true
		if found[s.full] == nil {
			found[s.full] = map[string]bool{}
		}
		found[s.full][s.fingerprint] = true
		for _, ref := range s.refs {
			if j, ok := b.byFull[inLanguage{s.lang, ref}]; ok {
				queue = append(queue, j)
			}
		}
	}
	out := make(map[string]string, len(found))
	for full, fps := range found {
		out[full] = strings.Join(sortedKeys(fps), ",")
	}
	return out
}

// goCamelCase is protoc-gen-go's GoCamelCase: the Go spelling of a proto
// name.
func goCamelCase(s string) string {
	var out []byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '.' && i+1 < len(s) && isLower(s[i+1]):
		case c == '.':
			out = append(out, '_')
		case c == '_' && (i == 0 || s[i-1] == '.'):
			out = append(out, 'X')
		case c == '_' && i+1 < len(s) && isLower(s[i+1]):
		case c >= '0' && c <= '9':
			out = append(out, c)
		default:
			if isLower(c) {
				c -= 'a' - 'A'
			}
			out = append(out, c)
			for ; i+1 < len(s) && isLower(s[i+1]); i++ {
				out = append(out, s[i+1])
			}
		}
	}
	return string(out)
}

func isLower(c byte) bool { return c >= 'a' && c <= 'z' }

// goSanitized is protoc-gen-go's spelling of a file path in its File_ var.
func goSanitized(path string) string {
	return strings.Map(func(r rune) rune {
		if r == '_' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return r
		}
		return '_'
	}, path)
}

// bindingUse is what one key's inputs did with the generated code: the
// generated files they read, the symbols their other files name, and
// whether one of them walks the global registry.
type bindingUse struct {
	bound  []string
	named  map[int]bool
	global bool
}

// noteNamed records the symbols file P names, through the cache.
func (h hasher) noteNamed(p string, info os.FileInfo) error {
	if h.bindings == nil {
		return nil
	}
	named, err := cachedRead(h, p, info, func(c *cachedDigest) (namedSymbols, bool) { return c.named, c.namedRead },
		func(c *cachedDigest, v namedSymbols) { c.named, c.namedRead = v, true },
		func(data []byte) namedSymbols {
			ids, global := h.bindings.Named(namingText(p, data))
			return namedSymbols{ids: ids, global: global}
		})
	if err != nil {
		return err
	}
	for _, i := range named.ids {
		h.use.named[i] = true
	}
	h.use.global = h.use.global || named.global
	return nil
}

// generatorLine is a generated file's statement of what generated it.
var generatorLine = regexp.MustCompile(`(?m)^//.*\b(protoc-gen-[a-z-]+|protoc)\s+v?[0-9][0-9A-Za-z.\-]*.*$`)

// generatedMark is in the first line of every generator's statement, which
// follows the .proto file's own comments, however long they are.
var generatedMark = []byte("generated by protoc-gen-")

// statementLen is more than any generator's statement takes.
const statementLen = 1024

// apiLevel is the tag protoc-gen-go puts on each message's struct, naming the
// API it generated: a parameter of the generator its statement leaves out.
var apiLevel = []byte(`protogen:"`)

// generatorFacts is what the generated files of one language say of the
// generators that wrote them. SAID is each file's statement, by its
// repository-relative path. While every file that states a thing states the
// same, it is said once, so a new file moves no key; where they differ, each
// file is named with its own, so regenerating one moves the key though the
// others still hold the old statement.
func generatorFacts(said map[string][]string) []string {
	versions, levels := map[string][]string{}, map[string][]string{}
	for p, lines := range said {
		var version []string
		for _, l := range lines {
			if strings.HasPrefix(l, string(apiLevel)) {
				levels[l] = append(levels[l], p)
			} else {
				version = append(version, l)
			}
		}
		if len(version) > 0 {
			v := strings.Join(version, "\n")
			versions[v] = append(versions[v], p)
		}
	}
	var out []string
	for _, by := range []map[string][]string{versions, levels} {
		for _, statement := range sortedKeys(by) {
			if len(by) == 1 {
				out = append(out, statement)
				continue
			}
			for _, p := range by[statement] {
				out = append(out, p+": "+statement)
			}
		}
	}
	sort.Strings(out)
	return out
}

// generatorsOf is what a generated file says of the generator that wrote it:
// its version and parameters, and the Go API levels it generated.
func generatorsOf(data []byte) []string {
	var out []string
	if at := bytes.Index(data, generatedMark); at >= 0 {
		statement := data[bytes.LastIndexByte(data[:at], '\n')+1:]
		statement = statement[:min(len(statement), statementLen)]
		for _, l := range generatorLine.FindAll(statement, -1) {
			out = append(out, strings.TrimSpace(string(l)))
		}
	}
	for rest := data; ; {
		_, after, ok := bytes.Cut(rest, apiLevel)
		if !ok {
			return out
		}
		level, _, _ := bytes.Cut(after[:min(len(after), statementLen)], []byte(`"`))
		if l := string(apiLevel) + string(level) + `"`; !slices.Contains(out, l) {
			out = append(out, l)
		}
		rest = after
	}
}

// addBindings adds, for a key that read generated code, the fingerprint of
// every symbol of that code its other inputs name (closed over their
// contents), and the generators the generated code states: a new generator
// re-runs every unit that reads its output. Generated code whose symbols could not be read is
// an UnreadableBindingError.
func (h hasher) addBindings() error {
	if h.bindings == nil || len(h.use.bound) == 0 {
		return nil
	}
	for _, p := range h.use.bound {
		if err, ok := h.bindings.unreadable[p]; ok {
			return &UnreadableBindingError{Path: p, Err: err}
		}
	}
	// WHAT THE UNIT LINKS is the symbols of every generated file it reads. A
	// registry walk reaches them all. Any other name counts only for a symbol
	// linked: code cannot use one whose generated file it never loads, and
	// what the linked ones hold is reached below, wherever it is declared.
	var named []int
	for _, p := range h.use.bound {
		for _, i := range h.bindings.Linked(p) {
			if h.use.global || h.use.named[i] {
				named = append(named, i)
			}
		}
	}
	langs := map[string]bool{}
	for _, p := range h.use.bound {
		langs[languageOf(p)] = true
	}
	for full, fp := range h.bindings.Fingerprints(named, langs) {
		h.m["@proto "+full] = fp
	}
	said := map[string]map[string][]string{}
	for _, p := range h.use.bound {
		info, err := h.lstat(p)
		if err != nil {
			return fmt.Errorf("reuse: stat %s: %w", p, err)
		}
		lines, err := cachedRead(h, p, info, func(c *cachedDigest) ([]string, bool) { return c.generators, c.generatorsRead },
			func(c *cachedDigest, v []string) { c.generators, c.generatorsRead = v, true },
			generatorsOf)
		if err != nil {
			return err
		}
		lang := languageOf(p)
		if said[lang] == nil {
			said[lang] = map[string][]string{}
		}
		said[lang][p] = lines
	}
	var generators []string
	for _, lang := range sortedKeys(said) {
		generators = append(generators, generatorFacts(said[lang])...)
	}
	h.m["@proto-generators"] = strings.Join(generators, "\n")
	return nil
}

// cachedRead answers what READ makes of file P's content, through the cache
// under the file's identity when there is one.
func cachedRead[T any](h hasher, p string, info os.FileInfo, get func(*cachedDigest) (T, bool), set func(*cachedDigest, T), read func([]byte) T) (T, error) {
	id := fileIdentity(info)
	if h.cache != nil {
		h.cache.mu.Lock()
		c, ok := h.cache.m[p]
		if ok && c.id == id {
			if v, done := get(&c); done {
				h.cache.mu.Unlock()
				return v, nil
			}
		}
		h.cache.mu.Unlock()
	}
	data, err := os.ReadFile(h.abs(p))
	if err != nil {
		var zero T
		return zero, fmt.Errorf("reuse: read %s: %w", p, err)
	}
	v := read(data)
	if h.cache != nil {
		h.cache.mu.Lock()
		c, ok := h.cache.m[p]
		if !ok || c.id != id {
			c = cachedDigest{id: id}
		}
		set(&c, v)
		h.cache.m[p] = c
		h.cache.mu.Unlock()
	}
	return v, nil
}

// namedSymbols is what one file names: symbols, and a registry walk.
type namedSymbols struct {
	ids    []int
	global bool
}
