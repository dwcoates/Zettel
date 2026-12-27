package reuse

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/descriptorpb"

	"zettel/testrun/internal/confine"
	"zettel/testrun/internal/confine/confinetest"
	"zettel/testrun/internal/testdir"
	"zettel/testrun/roster"
)

// bindingSet is a descriptor set of one file, x/v1/x.proto: message Outer
// holding a field of message Held and a nested Inner, an unrelated message
// Other, an enum Mode and a service Svc whose method takes Held.
func bindingSet(heldFields ...string) *descriptorpb.FileDescriptorSet {
	held := &descriptorpb.DescriptorProto{Name: proto.String("Held")}
	for i, f := range heldFields {
		held.Field = append(held.Field, &descriptorpb.FieldDescriptorProto{Name: proto.String(f), Number: proto.Int32(int32(i + 1)),
			Type: descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum()})
	}
	return &descriptorpb.FileDescriptorSet{File: []*descriptorpb.FileDescriptorProto{{
		Name: proto.String("x/v1/x.proto"), Package: proto.String("x.v1"),
		MessageType: []*descriptorpb.DescriptorProto{
			{Name: proto.String("Outer"), Field: []*descriptorpb.FieldDescriptorProto{{Name: proto.String("held"), Number: proto.Int32(1),
				Type: descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(), TypeName: proto.String(".x.v1.Held")}},
				NestedType: []*descriptorpb.DescriptorProto{{Name: proto.String("Inner")}}},
			held,
			{Name: proto.String("Other")},
		},
		EnumType: []*descriptorpb.EnumDescriptorProto{{Name: proto.String("Mode"), Value: []*descriptorpb.EnumValueDescriptorProto{{Name: proto.String("MODE_ON"), Number: proto.Int32(0)}}}},
		Service: []*descriptorpb.ServiceDescriptorProto{{Name: proto.String("Svc"), Method: []*descriptorpb.MethodDescriptorProto{{
			Name: proto.String("Do"), InputType: proto.String(".x.v1.Held"), OutputType: proto.String(".x.v1.Other")}}}},
	}}}
}

func mustBindings(t *testing.T, set *descriptorpb.FileDescriptorSet) *Bindings {
	t.Helper()
	b, err := NewBindings([]string{"gen/"}, map[string]*descriptorpb.FileDescriptorSet{"go": set, "ts": set})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// reached is the full names TEXT reaches through B.
func reached(b *Bindings, text string) map[string]bool {
	out := map[string]bool{}
	ids, _ := b.Named([]byte(text))
	for full := range b.Fingerprints(ids, map[string]bool{"go": true, "ts": true}) {
		out[full] = true
	}
	return out
}

func TestBindingsNamed(t *testing.T) {
	tests := []struct {
		name string
		text string
		want []string
		not  []string
	}{
		{name: "a Go type name reaches it and what it holds", text: "var o *xv1.Outer", want: []string{"x.v1.Outer", "x.v1.Held", "x.v1.Outer.Inner"}, not: []string{"x.v1.Other"}},
		{name: "a oneof arm or nested type reaches its message", text: "x := &xv1.Outer_Inner{}", want: []string{"x.v1.Outer"}},
		{name: "a TypeScript schema reaches its message", text: "create(OtherSchema, {})", want: []string{"x.v1.Other"}, not: []string{"x.v1.Outer"}},
		{name: "an enum value reaches its enum", text: "m := xv1.Mode_MODE_ON", want: []string{"x.v1.Mode"}},
		{name: "a service client reaches its request and response", text: "xv1connect.NewSvcClient(h, u)", want: []string{"x.v1.Svc", "x.v1.Held", "x.v1.Other"}},
		{name: "the file's own descriptor reaches all it declares", text: "xv1.File_x_v1_x_proto", want: []string{"x.v1.Outer", "x.v1.Other", "x.v1.Mode", "x.v1.Svc"}},
		{name: "an identifier only containing a name reaches nothing", text: "var OuterSpace, xOther int", not: []string{"x.v1.Outer", "x.v1.Other"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			b := mustBindings(t, bindingSet("id"))

			// Act
			got := reached(b, tt.text)

			// Assert
			for _, w := range tt.want {
				if !got[w] {
					t.Errorf("%q reaches %v, want %s among them", tt.text, got, w)
				}
			}
			for _, n := range tt.not {
				if got[n] {
					t.Errorf("%q reaches %v, want %s not among them", tt.text, got, n)
				}
			}
		})
	}
}

// A file's own facts and its extensions are in the key of whatever reads its
// symbols, and code that reaches a file's descriptor reads all it links.
func TestAKeyHoldsWhatASymbolsFileSaysOfIt(t *testing.T) {
	const naming = "package src\nvar o *xv1.Outer\n"
	file := func(change func(f *descriptorpb.FileDescriptorProto)) *descriptorpb.FileDescriptorSet {
		set := bindingSet("id")
		change(set.File[0])
		return set
	}
	withExtension := func(kind descriptorpb.FieldDescriptorProto_Type) *descriptorpb.FileDescriptorSet {
		return file(func(f *descriptorpb.FileDescriptorProto) {
			f.Extension = []*descriptorpb.FieldDescriptorProto{{Name: proto.String("some_mark"), Number: proto.Int32(60001), Type: kind.Enum(), Extendee: proto.String(".google.protobuf.EnumValueOptions")}}
		})
	}
	other := file(func(f *descriptorpb.FileDescriptorProto) {
		f.MessageType[2].Field = []*descriptorpb.FieldDescriptorProto{{Name: proto.String("added"), Number: proto.Int32(1), Type: descriptorpb.FieldDescriptorProto_TYPE_BOOL.Enum()}}
	})
	tests := []struct {
		name, source  string
		before, after *descriptorpb.FileDescriptorSet
		moves         bool
	}{
		{name: "another syntax", source: naming, before: bindingSet("id"), after: file(func(f *descriptorpb.FileDescriptorProto) { f.Syntax = proto.String("proto3") }), moves: true},
		{name: "another edition", source: naming, before: bindingSet("id"), after: file(func(f *descriptorpb.FileDescriptorProto) { f.Edition = descriptorpb.Edition_EDITION_2023.Enum() }), moves: true},
		{name: "a file option", source: naming, before: bindingSet("id"), after: file(func(f *descriptorpb.FileDescriptorProto) {
			f.Options = &descriptorpb.FileOptions{GoPackage: proto.String("elsewhere")}
		}), moves: true},
		{name: "an import made public", source: naming, before: file(func(f *descriptorpb.FileDescriptorProto) { f.Dependency = []string{"y.proto"} }),
			after: file(func(f *descriptorpb.FileDescriptorProto) {
				f.Dependency, f.PublicDependency = []string{"y.proto"}, []int32{0}
			}), moves: true},
		{name: "an import nothing it names uses", source: naming, before: bindingSet("id"), after: file(func(f *descriptorpb.FileDescriptorProto) { f.Dependency = []string{"y.proto"} })},
		{name: "an extension Go names", source: "package src\nvar x = xv1.E_SomeMark\n", before: withExtension(descriptorpb.FieldDescriptorProto_TYPE_BOOL), after: withExtension(descriptorpb.FieldDescriptorProto_TYPE_STRING), moves: true},
		{name: "an extension TypeScript names", source: "getExtension(options, some_mark)\n", before: withExtension(descriptorpb.FieldDescriptorProto_TYPE_BOOL), after: withExtension(descriptorpb.FieldDescriptorProto_TYPE_STRING), moves: true},
		{name: "an extension nothing names", source: naming, before: withExtension(descriptorpb.FieldDescriptorProto_TYPE_BOOL), after: withExtension(descriptorpb.FieldDescriptorProto_TYPE_STRING)},
		{name: "a message reached through a named one's file", source: naming + "var f = o.ProtoReflect().Descriptor().ParentFile()\n", before: bindingSet("id"), after: other, moves: true},
		{name: "a message reached through a named one's parent", source: naming + "var f = d.Parent().(protoreflect.FileDescriptor)\n", before: bindingSet("id"), after: other, moves: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the generated file sits where Linked finds its .proto.
			root := confinetest.WriteTree(t, map[string]string{"gen/go/x/v1/x.pb.go": "package xv1\n", "src/use.go": tt.source})
			set := confine.NewInputSet()
			for _, tree := range []string{"gen", "src"} {
				if err := set.AddTree(tree); err != nil {
					t.Fatal(err)
				}
			}
			before := bindingKey(t, root, set, mustBindings(t, tt.before))

			// Act
			after := bindingKey(t, root, set, mustBindings(t, tt.after))

			// Assert
			if moved := after.Digest != before.Digest; moved != tt.moves {
				t.Fatalf("key moved = %v, want %v (changed: %v)", moved, tt.moves, after.Manifest.Changed(before.Manifest))
			}
		})
	}
}

// While some files were regenerated and others not, each one more regenerated
// moves the key of the units that read it.
func TestEachRegeneratedFileMovesTheKey(t *testing.T) {
	// Arrange
	file := func(version string) string {
		return "// Code generated by protoc-gen-go. DO NOT EDIT.\n// \tprotoc-gen-go " + version + "\npackage xv1\n"
	}
	names := []string{"gen/a.pb.go", "gen/b.pb.go", "gen/c.pb.go"}
	files := map[string]string{}
	for _, name := range names {
		files[name] = file("v1.36.11")
	}
	root := confinetest.WriteTree(t, files)
	set := confine.NewInputSet()
	if err := set.AddTree("gen"); err != nil {
		t.Fatal(err)
	}
	seen := map[string]string{bindingKey(t, root, set, mustBindings(t, bindingSet("id"))).Digest: "none"}
	for _, name := range names {
		// Act
		write(t, root, name, file("v1.37.0"))
		k := bindingKey(t, root, set, mustBindings(t, bindingSet("id"))).Digest

		// Assert
		if with, ok := seen[k]; ok {
			t.Fatalf("the key with %s regenerated is the one with %s regenerated last", name, with)
		}
		seen[k] = name
	}
}

func TestNewBindingsRefusesAPublicImportTheFileDoesNotHave(t *testing.T) {
	// Arrange
	set := bindingSet("id")
	set.File[0].PublicDependency = []int32{2}

	// Act
	_, err := NewBindings([]string{"gen/"}, map[string]*descriptorpb.FileDescriptorSet{"go": set})

	// Assert
	if err == nil || !strings.Contains(err.Error(), "x/v1/x.proto makes its import 2 public, and has 0") {
		t.Fatalf("err = %v, want the import named", err)
	}
}

func TestGeneratorsOf(t *testing.T) {
	const goStatement = "// Code generated by protoc-gen-go. DO NOT EDIT.\n// versions:\n// \tprotoc-gen-go v1.36.11\n// \tprotoc        v5.29.3\n"
	tests := []struct {
		name, src string
		want      []string
	}{
		{name: "a Go file's versions", src: goStatement + "package x\n", want: []string{"// \tprotoc-gen-go v1.36.11", "// \tprotoc        v5.29.3"}},
		{name: "a statement after a long comment", src: strings.Repeat("// The .proto's own words.\n", 400) + "\n" + goStatement, want: []string{"// \tprotoc-gen-go v1.36.11", "// \tprotoc        v5.29.3"}},
		{name: "a TypeScript file's version and parameters", src: "// @generated by protoc-gen-es v2.12.0 with parameter \"target=ts\"\nexport {};\n", want: []string{"// @generated by protoc-gen-es v2.12.0 with parameter \"target=ts\""}},
		{name: "each Go API level once", src: "a `protogen:\"open.v1\"`\nb `protogen:\"open.v1\"`\nc `protogen:\"opaque.v1\"`\n", want: []string{`protogen:"open.v1"`, `protogen:"opaque.v1"`}},
		{name: "a file that states nothing", src: "package x\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := generatorsOf([]byte(tt.src))

			// Assert
			if !slices.Equal(got, tt.want) {
				t.Fatalf("generatorsOf = %q, want %q", got, tt.want)
			}
		})
	}
}

// A service's generated client states no generator version, so its code is in
// the key, and its comments are not.
func TestAServicesGeneratedCodeIsKeyedByItsCode(t *testing.T) {
	const src = "// The service.\npackage xv1connect\n\nconst name = \"x\"\n"
	tests := []struct {
		name, after string
		moves       bool
	}{
		{name: "another comment", after: "// The service, said again.\n//\npackage xv1connect\n\nconst name = \"x\"\n"},
		{name: "another line of code", after: "// The service.\npackage xv1connect\n\nconst name = \"y\"\n", moves: true},
		{name: "a directive", after: "// The service.\n//go:build darwin\npackage xv1connect\n\nconst name = \"x\"\n", moves: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			root := confinetest.WriteTree(t, map[string]string{"gen/go/x/v1/xv1connect/x.connect.go": src})
			set := confine.NewInputSet()
			if err := set.AddTree("gen"); err != nil {
				t.Fatal(err)
			}
			before := bindingKey(t, root, set, mustBindings(t, bindingSet("id")))

			// Act
			write(t, root, "gen/go/x/v1/xv1connect/x.connect.go", tt.after)
			after := bindingKey(t, root, set, mustBindings(t, bindingSet("id")))

			// Assert
			if moved := after.Digest != before.Digest; moved != tt.moves {
				t.Fatalf("key moved = %v, want %v", moved, tt.moves)
			}
		})
	}
}

func TestGeneratorFacts(t *testing.T) {
	const v1, v2, level = "// protoc-gen-go v1", "// protoc-gen-go v2", `protogen:"open.v1"`
	tests := []struct {
		name string
		said map[string][]string
		want []string
	}{
		{name: "one statement is said once", said: map[string][]string{"a.pb.go": {v1, level}, "b.pb.go": {v1, level}}, want: []string{v1, level}},
		{name: "a file that states nothing adds nothing", said: map[string][]string{"a.pb.go": {v1, level}, "enum.pb.go": {v1}, "x.connect.go": nil}, want: []string{v1, level}},
		{name: "files that differ are each named", said: map[string][]string{"a.pb.go": {v1, level}, "b.pb.go": {v2, level}, "c.pb.go": {v2, level}},
			want: []string{"a.pb.go: " + v1, "b.pb.go: " + v2, "c.pb.go: " + v2, level}},
		{name: "no file", said: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := generatorFacts(tt.said)

			// Assert
			if !slices.Equal(got, tt.want) {
				t.Fatalf("generatorFacts = %q, want %q", got, tt.want)
			}
		})
	}
}

// A walk made through a member no single name tells apart is one too.
func TestNamedSeesAWalkOverWholeFiles(t *testing.T) {
	tests := []struct {
		name, text string
		want       bool
	}{
		{name: "the registry", text: "protoregistry.GlobalFiles", want: true},
		{name: "a TypeScript registry", text: "createRegistry(OuterSchema)", want: true},
		{name: "a schema's file", text: "OuterSchema.file.messages", want: true},
		{name: "a Go file's imports", text: "xv1.File_x_v1_x_proto.Imports()", want: true},
		{name: "a Go file's own services", text: "xv1.File_x_v1_x_proto.Services()"},
		{name: "another file", text: "input.file.name, schemaFile"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			_, got := mustBindings(t, bindingSet("id")).Named([]byte(tt.text))

			// Assert
			if got != tt.want {
				t.Fatalf("Named(%q) walks whole files = %v, want %v", tt.text, got, tt.want)
			}
		})
	}
}

func TestGoCamelCase(t *testing.T) {
	tests := map[string]string{"FeedResponse": "FeedResponse", "feed_response": "FeedResponse", "_x": "XX", "v1_thing": "V1Thing"}
	for in, want := range tests {
		t.Run(in, func(t *testing.T) {
			// Act
			got := goCamelCase(in)

			// Assert
			if got != want {
				t.Fatalf("goCamelCase(%q) = %q, want %q", in, got, want)
			}
		})
	}
}

// bindingTree is a checkout with generated code gen/go/x/v1/x.pb.go and a source
// src/use.go naming SOURCE's symbols, keyed as one tree each.
func bindingTree(t *testing.T, source string) (string, *confine.InputSet) {
	t.Helper()
	root := confinetest.WriteTree(t, map[string]string{
		"gen/go/x/v1/x.pb.go": "// Code generated by protoc-gen-go. DO NOT EDIT.\n// versions:\n// \tprotoc-gen-go v1.36.11\n// \tprotoc        v6.33.0\npackage xv1\n",
		"src/use.go":          source,
	})
	set := confine.NewInputSet()
	for _, err := range []error{set.AddTree("gen"), set.AddTree("src")} {
		if err != nil {
			t.Fatal(err)
		}
	}
	return root, set
}

func bindingKey(t *testing.T, root string, set *confine.InputSet, b *Bindings) Key {
	t.Helper()
	k, err := ComputeKeyCached(root, set, Facts{}, KeyEnv{Bindings: b})
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestAKeyReadsGeneratedCodeByItsSymbols(t *testing.T) {
	tests := []struct {
		name     string
		change   func(t *testing.T, root string) *Bindings
		wantMove bool
	}{
		{name: "a comment in the generated code moves nothing", change: func(t *testing.T, root string) *Bindings {
			write(t, root, "gen/go/x/v1/x.pb.go", "// Code generated by protoc-gen-go. DO NOT EDIT.\n// versions:\n// \tprotoc-gen-go v1.36.11\n// \tprotoc        v6.33.0\n// a new comment\npackage xv1\n")
			return mustBindings(t, bindingSet("id"))
		}},
		{name: "a change to a symbol the source never reaches moves nothing", change: func(t *testing.T, root string) *Bindings {
			set := bindingSet("id")
			set.File[0].MessageType[2].Field = []*descriptorpb.FieldDescriptorProto{{Name: proto.String("added"), Number: proto.Int32(1), Type: descriptorpb.FieldDescriptorProto_TYPE_BOOL.Enum()}}
			return mustBindings(t, set)
		}},
		{name: "a field added to a symbol the source reaches moves the key", wantMove: true, change: func(t *testing.T, root string) *Bindings {
			return mustBindings(t, bindingSet("id", "added"))
		}},
		{name: "a new generator moves the key", wantMove: true, change: func(t *testing.T, root string) *Bindings {
			write(t, root, "gen/go/x/v1/x.pb.go", "// Code generated by protoc-gen-go. DO NOT EDIT.\n// versions:\n// \tprotoc-gen-go v1.37.0\n// \tprotoc        v6.33.0\npackage xv1\n")
			return mustBindings(t, bindingSet("id"))
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the source reaches Outer, and so Held.
			root, set := bindingTree(t, "package src\nvar o *xv1.Outer\n")
			before := bindingKey(t, root, set, mustBindings(t, bindingSet("id")))

			// Act
			after := bindingKey(t, root, set, tt.change(t, root))

			// Assert
			if moved := after.Digest != before.Digest; moved != tt.wantMove {
				t.Fatalf("key moved = %v, want %v (changed: %v)", moved, tt.wantMove, after.Manifest.Changed(before.Manifest))
			}
		})
	}
}

func TestAGeneratedFileReadAsTextIsKeyedOnItsBytes(t *testing.T) {
	tests := []struct {
		name string
		// code is whether the set also reads the file as code.
		code bool
	}{
		{name: "read as text alone"},
		{name: "read as text beside the code that links it", code: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the source names no symbol of the file.
			root, both := bindingTree(t, "package src\n")
			set := confine.NewInputSet()
			if tt.code {
				set = both
			}
			if err := set.AddText("gen/go/x/v1/x.pb.go"); err != nil {
				t.Fatal(err)
			}
			before := bindingKey(t, root, set, mustBindings(t, bindingSet("id")))

			// Act: the same symbols, one line of the file apart.
			write(t, root, "gen/go/x/v1/x.pb.go", "// Code generated by protoc-gen-go. DO NOT EDIT.\n// versions:\n// \tprotoc-gen-go v1.36.11\n// \tprotoc        v6.33.0\n// a new comment\npackage xv1\n")
			after := bindingKey(t, root, set, mustBindings(t, bindingSet("id")))

			// Assert
			if got := after.Manifest.Changed(before.Manifest); !slices.Equal(got, []string{"gen/go/x/v1/x.pb.go"}) {
				t.Fatalf("changed = %v, want the text file alone", got)
			}
		})
	}
}

func TestATextThatIsNoRegularFileIsRefused(t *testing.T) {
	tests := []struct{ name, path, want string }{
		{"one that is not there", "src/gone.txt", "the checkout does not hold it"},
		{"a directory", "src", "read as text, is no regular file"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			root, _ := bindingTree(t, "package src\n")
			set := confine.NewInputSet()
			if err := set.AddText(tt.path); err != nil {
				t.Fatal(err)
			}

			// Act
			_, err := ComputeKey(root, set, Facts{})

			// Assert
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestAKeyThatReadsNoGeneratedCodeHoldsNoSymbols(t *testing.T) {
	// Arrange: the source names Outer, but the set reads no generated code.
	root := confinetest.WriteTree(t, map[string]string{"src/use.go": "package src\nvar o *xv1.Outer\n"})
	set := confine.NewInputSet()
	if err := set.AddTree("src"); err != nil {
		t.Fatal(err)
	}

	// Act
	k := bindingKey(t, root, set, mustBindings(t, bindingSet("id")))

	// Assert
	for name := range k.Manifest {
		if len(name) > 6 && name[:6] == "@proto" {
			t.Fatalf("manifest holds %s, want no symbols for a key that reads no generated code", name)
		}
	}
}

func TestAKeyWithNoBindingsHashesGeneratedCodeByItsBytes(t *testing.T) {
	// Arrange
	root, set := bindingTree(t, "package src\n")
	before := bindingKey(t, root, set, nil)

	// Act
	write(t, root, "gen/go/x/v1/x.pb.go", "// a new comment\npackage xv1\n")
	after := bindingKey(t, root, set, nil)

	// Assert
	if after.Digest == before.Digest {
		t.Fatal("a key with no bindings did not move on a generated file's bytes")
	}
}

// A unit that reads generated code as text (roster.Reuse.BindingBytes) is not
// what its symbols say of it: a hand edit moves its key.
func TestAUnitDeclaredToReadBindingBytesIsKeyedOnThem(t *testing.T) {
	tests := []struct {
		name  string
		bytes []string
		moves bool
	}{
		{name: "a unit reading symbols stands on an edited comment"},
		{name: "a unit reading bytes moves on it", bytes: []string{""}, moves: true},
		{name: "another unit's declaration is not this one's", bytes: []string{"other"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFixture(t)
			write(t, f.d.Repo, "gen/go/x/v1/x.pb.go", "// Code generated by protoc-gen-go. DO NOT EDIT.\n// versions:\n// \tprotoc-gen-go v1.36.11\n// \tprotoc        v6.33.0\npackage xv1\n")
			f.d.Bindings = mustBindings(t, bindingSet("id"))
			s := roster.Suite{Name: "harness", Kind: roster.Script, Path: "bin/test-x.sh", Reuse: &roster.Reuse{Inputs: []string{"gen/"}, BindingBytes: tt.bytes}}
			before := f.decide(t, Reusing, s, harnessUnits()).Units[0].Key

			// Act
			write(t, f.d.Repo, "gen/go/x/v1/x.pb.go", "// Code generated by protoc-gen-go. DO NOT EDIT.\n// versions:\n// \tprotoc-gen-go v1.36.11\n// \tprotoc        v6.33.0\n// edited by hand\npackage xv1\n")
			after := f.decide(t, Reusing, s, harnessUnits()).Units[0].Key

			// Assert
			if moved := after.Digest != before.Digest; moved != tt.moves {
				t.Fatalf("key moved = %v, want %v", moved, tt.moves)
			}
		})
	}
}

// The units of one run share a cache, so a unit that read a generated file by
// its symbols leaves an entry with no digest of its bytes: on 2026-12-24 the
// next unit, keyed on those bytes, took it for the digest, so its key named no
// content of the file at all.
func TestAUnitKeyedOnBindingBytesReadsThemThoughAnotherReadTheSymbolsFirst(t *testing.T) {
	// Arrange
	f := newFixture(t)
	write(t, f.d.Repo, "gen/go/x/v1/x.pb.go", "// Code generated by protoc-gen-go. DO NOT EDIT.\n// versions:\n// \tprotoc-gen-go v1.36.11\npackage xv1\n")
	f.d.Bindings = mustBindings(t, bindingSet("id"))
	set := confine.NewInputSet()
	if err := set.AddTree("gen"); err != nil {
		t.Fatal(err)
	}
	facts := Facts{BindingBytes: true}
	alone, err := ComputeKeyCached(f.d.Repo, set, facts, f.d.keyEnv(NewHashCache()))
	if err != nil {
		t.Fatal(err)
	}
	shared := f.d.keyEnv(NewHashCache())
	if _, err := ComputeKeyCached(f.d.Repo, set, Facts{}, shared); err != nil {
		t.Fatal(err)
	}

	// Act
	after, err := ComputeKeyCached(f.d.Repo, set, facts, shared)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if after.Digest != alone.Digest {
		t.Fatalf("the key moved with who read the file before it: %v", after.Manifest.Changed(alone.Manifest))
	}
}

func TestARegistryWalkReachesWhatItsUnitLinks(t *testing.T) {
	tests := []struct {
		name    string
		reads   bool
		wantAll bool
	}{
		{name: "a walk in a unit that reads the generated file reaches its symbols", reads: true, wantAll: true},
		{name: "a walk in a unit that reads no generated file reaches nothing"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the source walks the registry and names nothing.
			files := map[string]string{"src/use.go": "package src\nvar _ = protoregistry.GlobalFiles\n"}
			if tt.reads {
				files["gen/go/x/v1/x.pb.go"] = "package xv1\n"
			}
			root := confinetest.WriteTree(t, files)
			set := confine.NewInputSet()
			if err := set.AddTree("src"); err != nil {
				t.Fatal(err)
			}
			if tt.reads {
				if err := set.AddTree("gen"); err != nil {
					t.Fatal(err)
				}
			}

			// Act
			k := bindingKey(t, root, set, mustBindings(t, bindingSet("id")))

			// Assert
			_, outer := k.Manifest["@proto x.v1.Outer"]
			_, other := k.Manifest["@proto x.v1.Other"]
			if (outer && other) != tt.wantAll {
				t.Fatalf("manifest holds Outer %v, Other %v; want every linked symbol %v", outer, other, tt.wantAll)
			}
		})
	}
}

func TestANameCountsOnlyInAUnitThatReadsItsGeneratedFile(t *testing.T) {
	tests := []struct {
		name  string
		reads []string
		// want is the symbols the key holds.
		want []string
	}{
		{name: "the file declaring the named message, and what the message holds from another file",
			reads: []string{"a_pb.ts"}, want: []string{"x.v1.A", "x.v1.B"}},
		{name: "another file alone", reads: []string{"b_pb.ts"}},
		{name: "both", reads: []string{"a_pb.ts", "b_pb.ts"}, want: []string{"x.v1.A", "x.v1.B"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: A holds a B, each in its own file, and a comment names A.
			message := func(name string, fields ...*descriptorpb.FieldDescriptorProto) *descriptorpb.FileDescriptorProto {
				return &descriptorpb.FileDescriptorProto{Name: proto.String("x/v1/" + strings.ToLower(name) + ".proto"), Package: proto.String("x.v1"), Syntax: proto.String("proto3"),
					MessageType: []*descriptorpb.DescriptorProto{{Name: proto.String(name), Field: fields}}}
			}
			held := &descriptorpb.FieldDescriptorProto{Name: proto.String("b"), Number: proto.Int32(1),
				Type: descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(), TypeName: proto.String(".x.v1.B")}
			b, err := NewBindings([]string{"gen/"}, map[string]*descriptorpb.FileDescriptorSet{
				"ts": {File: []*descriptorpb.FileDescriptorProto{message("A", held), message("B")}}})
			if err != nil {
				t.Fatal(err)
			}
			files := map[string]string{"src/use.ts": "// The A of the product.\n"}
			for _, name := range tt.reads {
				files["gen/ts/x/v1/"+name] = "export {};\n"
			}
			root := confinetest.WriteTree(t, files)
			set := confine.NewInputSet()
			for _, tree := range []string{"src", "gen"} {
				if err := set.AddTree(tree); err != nil {
					t.Fatal(err)
				}
			}

			// Act
			k := bindingKey(t, root, set, b)

			// Assert
			if got := symbolsIn(k); !slices.Equal(got, tt.want) {
				t.Fatalf("the key holds %v, want %v", got, tt.want)
			}
		})
	}
}

// Every unit reads the generated code of one language whose service x.v1.Svc
// takes a Held, and whose package y.v1 holds a message called Svc too.
func TestAServiceIsNamedAsItsLanguageSpellsIt(t *testing.T) {
	const goCode, tsCode = "gen/go", "gen/ts"
	service := []string{"x.v1.Held", "x.v1.Other", "x.v1.Svc"}
	message := []string{"y.v1.Svc"}
	both := slices.Concat(service, message)
	tests := []struct {
		name string
		// reads is the generated code the unit reads, text what its source says.
		reads, text string
		want        []string
	}{
		{name: "a Go comment says the bare name", reads: goCode, text: "// Svc opens the page.\n"},
		{name: "a Go comment says the full name", reads: goCode, text: "// Package p serves x.v1.Svc.\n"},
		{name: "a Go identifier spelled so, which is the message", reads: goCode, text: "var m Svc\n", want: message},
		{name: "a Go string that opens a sentence with it", reads: goCode, text: "var s = \"Svc's log files\"\n", want: message},
		{name: "a Go string that says it", reads: goCode, text: "var s = \"the Svc app\"\n", want: message},
		{name: "a Go file that begins with it", reads: goCode, text: "Svc", want: message},
		{name: "the client", reads: goCode, text: "var c xv1connect.SvcClient\n", want: service},
		{name: "the client's constructor", reads: goCode, text: "c := xv1connect.NewSvcClient(h, u)\n", want: service},
		{name: "the handler", reads: goCode, text: "var h xv1connect.SvcHandler\n", want: service},
		{name: "the handler's constructor", reads: goCode, text: "p, h := xv1connect.NewSvcHandler(s)\n", want: service},
		{name: "the handler that answers nothing", reads: goCode, text: "type s struct{ xv1connect.UnimplementedSvcHandler }\n", want: service},
		{name: "the name's constant", reads: goCode, text: "n := xv1connect.SvcName\n", want: service},
		{name: "a procedure's constant", reads: goCode, text: "p := xv1connect.SvcDoProcedure\n", want: service},
		{name: "the full name in a string", reads: goCode, text: "d := find(\"x.v1.Svc\")\n", want: both},
		{name: "a call's URL", reads: goCode, text: "r := get(u + \"/x.v1.Svc/Do\")\n", want: both},
		{name: "a call's URL as a pattern", reads: goCode, text: "var r = regexp.MustCompile(`^/x\\.v1\\.Svc/Do$`)\n", want: both},
		{name: "a URL made of its parts", reads: goCode, text: "r := get(u + \"/x.v1.\" + \"Svc/\" + method)\n", want: both},
		{name: "the quoted bare name", reads: goCode, text: "d := services.ByName(\"Svc\")\n", want: both},
		{name: "the bare name in backquotes", reads: goCode, text: "d := services.ByName(`Svc`)\n", want: both},
		{name: "the bare name quoted within a string", reads: goCode, text: "s := \"named \\\"Svc\\\"\"\n", want: both},
		{name: "the file's descriptor", reads: goCode, text: "s := xv1.File_x_v1_x_proto.Services().Get(0)\n",
			want: []string{"x.v1.Held", "x.v1.Mode", "x.v1.Other", "x.v1.Outer", "x.v1.Outer.Inner", "x.v1.Svc"}},
		{name: "a registry walk", reads: goCode, text: "f := protoregistry.GlobalFiles\n",
			want: []string{"x.v1.Held", "x.v1.Mode", "x.v1.Other", "x.v1.Outer", "x.v1.Outer.Inner", "x.v1.Svc", "y.v1.Svc"}},
		{name: "the TypeScript constant", reads: tsCode, text: "const c = createClient(Svc, transport);\n", want: both},
		{name: "a TypeScript comment says the constant's name", reads: tsCode, text: "// Svc opens the page.\n", want: both},
	}
	set := bindingSet("id")
	set.File = append(set.File, &descriptorpb.FileDescriptorProto{Name: proto.String("y/v1/y.proto"), Package: proto.String("y.v1"),
		MessageType: []*descriptorpb.DescriptorProto{{Name: proto.String("Svc")}}})
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			source := "src/use.go"
			if tt.reads == tsCode {
				source = "src/use.ts"
			}
			root := confinetest.WriteTree(t, map[string]string{
				"gen/go/x/v1/x.pb.go": "package xv1\n", "gen/go/y/v1/y.pb.go": "package yv1\n",
				"gen/ts/x/v1/x_pb.ts": "export {};\n", "gen/ts/y/v1/y_pb.ts": "export {};\n",
				source: tt.text,
			})
			inputs := confine.NewInputSet()
			for _, tree := range []string{tt.reads, "src"} {
				if err := inputs.AddTree(tree); err != nil {
					t.Fatal(err)
				}
			}

			// Act
			k := bindingKey(t, root, inputs, mustBindings(t, set))

			// Assert
			if got := symbolsIn(k); !slices.Equal(got, tt.want) {
				t.Fatalf("the key holds %v, want %v", got, tt.want)
			}
		})
	}
}

// symbolsIn is the full names of the symbols K holds, sorted.
func symbolsIn(k Key) []string {
	var out []string
	for _, entry := range sortedKeys(k.Manifest) {
		if full, ok := strings.CutPrefix(entry, "@proto "); ok {
			out = append(out, full)
		}
	}
	return out
}

// The checkout's own generated clients are read: a name one exports that names
// another service, or none, would let a unit use its service unkeyed.
func TestEveryNameAGeneratedClientExportsNamesItsService(t *testing.T) {
	// Arrange
	repo := testdir.RepoRoot(t)
	b, err := ReadBindings(repo)
	if err != nil {
		t.Fatal(err)
	}
	clients, err := filepath.Glob(filepath.Join(repo, "src/proto/gen/go/*/*/*connect/*"+connectSuffix))
	if err != nil {
		t.Fatal(err)
	}
	if len(clients) == 0 {
		t.Fatal("the checkout holds no generated client")
	}
	for _, p := range clients {
		f, err := parser.ParseFile(token.NewFileSet(), p, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		pkg := filepath.Base(filepath.Dir(filepath.Dir(filepath.Dir(p)))) + "." + filepath.Base(filepath.Dir(filepath.Dir(p)))
		names := exportedNames(f)
		for _, name := range names {
			// The service is the one with the longest name that NAME starts with,
			// after a New or an Unimplemented: WatcherHostClient is WatcherHost's.
			service := ""
			for _, n := range names {
				s, ok := strings.CutSuffix(n, "Name")
				if !ok || len(s) <= len(service) {
					continue
				}
				if strings.HasPrefix(name, s) || strings.HasPrefix(name, "New"+s) || strings.HasPrefix(name, "Unimplemented"+s) {
					service = s
				}
			}

			// Act
			ids, _ := b.Named([]byte(" " + name + "\n"))

			// Assert
			if !slices.ContainsFunc(ids, func(i int) bool { return b.symbols[i].lang == "go" && b.symbols[i].full == pkg+"."+service }) {
				t.Errorf("%s exports %s, which does not name the service %s.%s", p, name, pkg, service)
			}
		}
	}
}

// exportedNames is every name F declares at its top level and exports.
func exportedNames(f *ast.File) []string {
	var out []string
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			if d.Recv == nil && d.Name.IsExported() {
				out = append(out, d.Name.Name)
			}
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				switch spec := spec.(type) {
				case *ast.TypeSpec:
					if spec.Name.IsExported() {
						out = append(out, spec.Name.Name)
					}
				case *ast.ValueSpec:
					for _, name := range spec.Names {
						if name.IsExported() {
							out = append(out, name.Name)
						}
					}
				}
			}
		}
	}
	return out
}

// Only what a compiler acts on names a symbol in a Go file. Every row's text says
// Outer or walks the registry, and wants names whether the key holds Outer.
func TestANameInAGoCommentNamesNothing(t *testing.T) {
	tests := []struct {
		name, file, text string
		want             bool
	}{
		{name: "a line comment", file: "use.go", text: "package src\n\n// An Outer is drawn.\nvar x int // Outer\n"},
		{name: "a block comment", file: "use.go", text: "package src\n\n/* An Outer\nis an Outer. */\nvar x int\n"},
		{name: "a comment that ends the file", file: "use.go", text: "package src // Outer"},
		{name: "a comment whose lines end in a carriage return", file: "use.go", text: "package src\r\n\r\n/* Outer\r\nOuter\r\n*/\r\n// Outer\r\nvar x int\r\n"},
		{name: "a registry walk in a comment", file: "use.go", text: "package src\n\n// Not protoregistry.GlobalFiles.\n"},
		{name: "a file's imports walked in a comment", file: "use.go", text: "package src\n\n// Not File_a_proto.Imports().\n"},
		{name: "code after a comment", file: "use.go", text: "package src\n\n/* prose */ var o xv1.Outer // prose\n", want: true},
		{name: "code after a comment whose lines end in a carriage return", file: "use.go", text: "package src\r\n/* a\r\nb\r\nc\r\n*/var o xv1.Outer\r\n", want: true},
		{name: "code a comment parts", file: "use.go", text: "package src\n\nvar/**/Outer/**/int\n", want: true},
		{name: "a string holding //", file: "use.go", text: "package src\n\nvar u = \"http://host/Outer\"\n", want: true},
		{name: "a raw string holding a comment", file: "use.go", text: "package src\n\nvar u = `\n// Outer\n/* a */`\n", want: true},
		{name: "a quote in a comment before code", file: "use.go", text: "package src\n\n// it's \"open\nvar o xv1.Outer\n", want: true},
		{name: "a linkname directive", file: "use.go", text: "package src\n\n//go:linkname local zettel/proto/x/v1.Outer\nfunc local()\n", want: true},
		{name: "an export directive", file: "use.go", text: "package src\n\n//export Outer\nfunc f() {}\n", want: true},
		{name: "a line directive", file: "use.go", text: "package src\n\n//line Outer.go:1\nvar x int\n", want: true},
		{name: "a line directive in a block comment", file: "use.go", text: "package src\n\n/*line Outer.go:1*/ var x int\n", want: true},
		{name: "the C of a file that imports it", file: "use.go", text: "package src\n\n// struct Outer { int x; };\nimport \"C\"\n", want: true},
		{name: "the C of a file that imports it in backquotes", file: "use.go", text: "package src\n\n// struct Outer { int x; };\nimport `C`\n", want: true},
		{name: "a file whose string does not end", file: "use.go", text: "package src\n\n// Outer\nvar u = \"open\n", want: true},
		{name: "a file whose comment does not end", file: "use.go", text: "package src\n\n// Outer\n/*", want: true},
		{name: "a TypeScript comment", file: "use.ts", text: "// An Outer is drawn.\n", want: true},
		{name: "an elisp comment", file: "use.el", text: ";; An Outer is drawn.\n", want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			root := confinetest.WriteTree(t, map[string]string{"gen/go/x/v1/x.pb.go": "package xv1\n", "src/" + tt.file: tt.text})
			set := confine.NewInputSet()
			for _, tree := range []string{"gen", "src"} {
				if err := set.AddTree(tree); err != nil {
					t.Fatal(err)
				}
			}
			b := mustBindings(t, bindingSet("id"))
			before := bindingKey(t, root, set, b)

			// Act
			write(t, root, "src/"+tt.file, tt.text+"\n")
			after := bindingKey(t, root, set, b)

			// Assert
			if got := slices.Contains(symbolsIn(before), "x.v1.Outer"); got != tt.want {
				t.Errorf("the key holds %v, want x.v1.Outer among them: %v", symbolsIn(before), tt.want)
			}
			if before.Digest == after.Digest {
				t.Error("an edit to the file did not move the key")
			}
		})
	}
}

func TestLinkedMapsAGeneratedFileToItsProto(t *testing.T) {
	tests := map[string]bool{
		"gen/go/x/v1/x.pb.go":                 true,
		"gen/go/x/v1/xv1connect/x.connect.go": true,
		"gen/ts/x/v1/x_pb.ts":                 true,
		"gen/go/go.mod":                       false,
		"src/x.go":                            false,
	}
	for gen, want := range tests {
		t.Run(gen, func(t *testing.T) {
			// Arrange
			b := mustBindings(t, bindingSet("id"))

			// Act
			got := len(b.Linked(gen)) > 0

			// Assert
			if got != want {
				t.Fatalf("Linked(%q) found %v, want %v", gen, got, want)
			}
		})
	}
}
