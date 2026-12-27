package reuse

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/descriptorpb"
)

// THE SYMBOLS ARE READ FROM THE GENERATED CODE, NEVER FROM src/proto/src. What a
// unit runs is the generated file, which holds the descriptor it was generated
// from. Read from the sources, the symbols of a .proto edited and not yet
// regenerated were those the generated code did not have: the units passed on
// the old code under the new code's keys, and were reused once it was
// regenerated.

// generatedRoot is the directory of the generated code.
const generatedRoot = "src/proto/gen/"

// connectSuffix ends the name of a service's generated client and handler.
const connectSuffix = ".connect.go"

// bindingLanguage is one language's generated code, read by its symbols.
type bindingLanguage struct {
	// name is the language's directory under the generated root.
	name string
	// suffixes are its generated files' names' endings. A file with the first
	// holds its .proto's descriptor, which descriptor reads.
	suffixes   []string
	descriptor func(src []byte) (*descriptorpb.FileDescriptorProto, error)
}

// bindingLanguages are the languages read so. Swift's generated code holds no
// descriptor and is four files, so it is keyed by its bytes, as go.mod is.
var bindingLanguages = []bindingLanguage{
	{name: "go", suffixes: []string{".pb.go", connectSuffix}, descriptor: goDescriptor},
	{name: "ts", suffixes: []string{"_pb.ts"}, descriptor: tsDescriptor},
}

// languageOf is the language of the generated file named p, "" for a file no
// generator of bindingLanguages writes.
func languageOf(p string) string {
	for _, l := range bindingLanguages {
		for _, s := range l.suffixes {
			if strings.HasSuffix(p, s) {
				return l.name
			}
		}
	}
	return ""
}

// ReadBindings indexes the generated code of the checkout at repo. A file whose
// descriptor cannot be read is held as unreadable, for the units that read it,
// and a language with no generated code has no symbols: a unit that declares the
// code fails on its own key (MissingInputError).
func ReadBindings(repo string) (*Bindings, error) {
	sets, unreadable := map[string]*descriptorpb.FileDescriptorSet{}, map[string]error{}
	for _, l := range bindingLanguages {
		set := &descriptorpb.FileDescriptorSet{}
		dir := filepath.Join(repo, filepath.FromSlash(generatedRoot), l.name)
		sets[l.name] = set
		if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		err := filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if e.IsDir() || !strings.HasSuffix(p, l.suffixes[0]) {
				return nil
			}
			rel, err := filepath.Rel(repo, p)
			if err != nil {
				return err
			}
			src, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			f, err := l.descriptor(src)
			if err == nil {
				err = placedAsNamed(dir, p, l.name, f)
			}
			if err != nil {
				unreadable[filepath.ToSlash(rel)] = err
				return nil
			}
			set.File = append(set.File, f)
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("reuse: read the symbols of the generated %s code: %w", l.name, err)
		}
	}
	b, err := NewBindings([]string{generatedRoot}, sets)
	if err != nil {
		return nil, err
	}
	b.unreadable = unreadable
	return b, nil
}

// placedAsNamed refuses the generated file at P, under its language's directory
// DIR, when the .proto file its descriptor names is not the one its path says:
// a unit's symbols are looked up by the path (Bindings.Linked), so a file placed
// elsewhere would be read as one that declares nothing.
func placedAsNamed(dir, p, lang string, f *descriptorpb.FileDescriptorProto) error {
	rel, err := filepath.Rel(dir, p)
	if err != nil {
		return err
	}
	if want := protoOf(filepath.ToSlash(rel), lang); f.GetName() != want {
		return fmt.Errorf("its descriptor is of %s, and its path says %s", f.GetName(), want)
	}
	return nil
}

// goDescriptorStart opens protoc-gen-go's descriptor, a constant of one string
// literal a line, each but the last followed by "+".
var goDescriptorStart = []byte("_rawDesc = \"\" +\n")

func goDescriptor(src []byte) (*descriptorpb.FileDescriptorProto, error) {
	_, rest, ok := bytes.Cut(src, goDescriptorStart)
	if !ok {
		return nil, errors.New("it holds no raw descriptor")
	}
	var raw []byte
	for {
		line, after, _ := bytes.Cut(rest, []byte("\n"))
		literal, more := bytes.CutSuffix(bytes.TrimSpace(line), []byte(" +"))
		s, err := strconv.Unquote(string(literal))
		if err != nil {
			return nil, fmt.Errorf("its raw descriptor has the line %q: %w", line, err)
		}
		raw = append(raw, s...)
		if !more {
			return decodeDescriptor(raw)
		}
		rest = after
	}
}

// tsDescriptorStart opens protoc-gen-es's descriptor, one base64 literal.
var tsDescriptorStart = []byte(`fileDesc("`)

func tsDescriptor(src []byte) (*descriptorpb.FileDescriptorProto, error) {
	_, rest, ok := bytes.Cut(src, tsDescriptorStart)
	if !ok {
		return nil, errors.New("it holds no file descriptor")
	}
	encoded, _, ok := bytes.Cut(rest, []byte(`"`))
	if !ok {
		return nil, errors.New("its file descriptor does not end")
	}
	raw, err := base64.RawStdEncoding.DecodeString(string(bytes.TrimRight(encoded, "=")))
	if err != nil {
		return nil, fmt.Errorf("its file descriptor is no base64: %w", err)
	}
	f, err := decodeDescriptor(raw)
	if err != nil {
		return nil, err
	}
	// protoc-gen-es leaves out every JSON name that is the default one, which
	// protoc states: with them back, a symbol has one fingerprint in both
	// languages.
	for _, m := range f.GetMessageType() {
		nameForJSON(m)
	}
	for _, x := range f.GetExtension() {
		setJSONName(x)
	}
	return f, nil
}

func decodeDescriptor(raw []byte) (*descriptorpb.FileDescriptorProto, error) {
	f := &descriptorpb.FileDescriptorProto{}
	if err := proto.Unmarshal(raw, f); err != nil {
		return nil, fmt.Errorf("its descriptor does not decode: %w", err)
	}
	return f, nil
}

func nameForJSON(m *descriptorpb.DescriptorProto) {
	for _, f := range m.GetField() {
		setJSONName(f)
	}
	for _, x := range m.GetExtension() {
		setJSONName(x)
	}
	for _, n := range m.GetNestedType() {
		nameForJSON(n)
	}
}

func setJSONName(f *descriptorpb.FieldDescriptorProto) {
	if f.JsonName == nil {
		f.JsonName = proto.String(jsonName(f.GetName()))
	}
}

// jsonName is protoc's default JSON name: each "_" dropped and the letter
// after it capitalized.
func jsonName(field string) string {
	var out strings.Builder
	upper := false
	for _, c := range field {
		switch {
		case c == '_':
			upper = true
		case upper && c >= 'a' && c <= 'z':
			out.WriteRune(c - 'a' + 'A')
			upper = false
		default:
			out.WriteRune(c)
			upper = false
		}
	}
	return out.String()
}

// protoOf is the .proto file the generated file at the path REL under its
// language's directory was generated from: its descriptor's name.
func protoOf(rel, lang string) string {
	dir, name := path.Split(rel)
	for _, l := range bindingLanguages {
		if l.name != lang {
			continue
		}
		for _, s := range l.suffixes {
			if stem, ok := strings.CutSuffix(name, s); ok {
				// A service's client is a package beside its messages'.
				if s == connectSuffix {
					dir = path.Dir(strings.TrimSuffix(dir, "/")) + "/"
				}
				return strings.TrimPrefix(dir+stem+".proto", "./")
			}
		}
	}
	return ""
}
