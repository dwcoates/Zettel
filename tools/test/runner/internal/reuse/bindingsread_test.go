package reuse

import (
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/descriptorpb"

	"zettel/testrun/internal/confine"
	"zettel/testrun/internal/confine/confinetest"
)

// jsonNamed is bindingSet's file as protoc states it, every field with its
// JSON name.
func jsonNamed(fields ...string) *descriptorpb.FileDescriptorProto {
	f := bindingSet(fields...).GetFile()[0]
	for _, m := range f.GetMessageType() {
		nameForJSON(m)
	}
	return f
}

// goSource is a generated Go file holding f as protoc-gen-go writes it, a line
// a string literal.
func goSource(t *testing.T, f *descriptorpb.FileDescriptorProto) string {
	t.Helper()
	raw, err := proto.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for len(raw) > 0 {
		n := min(len(raw), 20)
		lines = append(lines, "\t"+strconv.QuoteToASCII(string(raw[:n])))
		raw = raw[n:]
	}
	return "package xv1\n\nconst file_x_v1_x_proto_rawDesc = \"\" +\n" + strings.Join(lines, " +\n") + "\n\nvar x = 1\n"
}

// tsSource is a generated TypeScript file holding f as protoc-gen-es writes it,
// with no JSON name that is the default.
func tsSource(t *testing.T, f *descriptorpb.FileDescriptorProto) string {
	t.Helper()
	bare := proto.Clone(f).(*descriptorpb.FileDescriptorProto)
	for _, m := range bare.GetMessageType() {
		for _, x := range m.GetField() {
			if x.GetJsonName() == jsonName(x.GetName()) {
				x.JsonName = nil
			}
		}
	}
	raw, err := proto.Marshal(bare)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("export const file_x_v1_x: GenFile = /*@__PURE__*/\n  fileDesc(%q);\n", base64.StdEncoding.EncodeToString(raw))
}

// generatedCode is a checkout whose Go code was generated from goFile and
// whose TypeScript code from tsFile.
func generatedCode(t *testing.T, goFile, tsFile *descriptorpb.FileDescriptorProto) map[string]string {
	t.Helper()
	return map[string]string{
		"src/proto/gen/go/x/v1/x.pb.go":                 goSource(t, goFile),
		"src/proto/gen/go/x/v1/xv1connect/x.connect.go": "package xv1connect\n",
		"src/proto/gen/go/go.mod":                       "module gen\n",
		"src/proto/gen/ts/x/v1/x_pb.ts":                 tsSource(t, tsFile),
	}
}

func TestReadBindingsIndexesTheGeneratedCode(t *testing.T) {
	// Arrange
	repo := confinetest.WriteTree(t, generatedCode(t, jsonNamed("some_id"), jsonNamed("some_id")))

	// Act
	b, err := ReadBindings(repo)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]bool{"src/proto/gen/go/x/v1/x.pb.go": true, "src/proto/gen/ts/x/v1/x_pb.ts": true,
		"src/proto/gen/go/x/v1/xv1connect/x.connect.go": true, "src/proto/gen/go/go.mod": false,
		"src/proto/gen/swift/x/v1/x.pb.swift": false, "src/proto/src/x/v1/x.proto": false} {
		if b.Bound(p) != want {
			t.Errorf("Bound(%q) = %v, want %v", p, !want, want)
		}
	}
	ids, _ := b.Named([]byte("xv1.Outer"))
	inGo, inTS := b.Fingerprints(ids, map[string]bool{"go": true}), b.Fingerprints(ids, map[string]bool{"ts": true})
	if inGo["x.v1.Held"] == "" || inGo["x.v1.Held"] != inTS["x.v1.Held"] {
		t.Fatalf("Held is %q in Go and %q in TypeScript, want one fingerprint of code generated from one source", inGo["x.v1.Held"], inTS["x.v1.Held"])
	}
}

func TestAUnitIsKeyedOnTheSymbolsOfTheLanguageItCompiles(t *testing.T) {
	// Arrange: the TypeScript code was regenerated from a source with one field
	// more, and the Go code was not.
	both, err := ReadBindings(confinetest.WriteTree(t, generatedCode(t, jsonNamed("id"), jsonNamed("id"))))
	if err != nil {
		t.Fatal(err)
	}
	drifted, err := ReadBindings(confinetest.WriteTree(t, generatedCode(t, jsonNamed("id"), jsonNamed("id", "added"))))
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name  string
		langs map[string]bool
		moves bool
	}{
		{name: "a Go unit stands", langs: map[string]bool{"go": true}},
		{name: "a TypeScript unit moves", langs: map[string]bool{"ts": true}, moves: true},
		{name: "a unit of both moves", langs: map[string]bool{"go": true, "ts": true}, moves: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			held := func(b *Bindings) string {
				ids, _ := b.Named([]byte("Outer"))
				return b.Fingerprints(ids, tt.langs)["x.v1.Held"]
			}
			before, after := held(both), held(drifted)

			// Assert
			if before == "" || (before != after) != tt.moves {
				t.Fatalf("Held was %q and is %q, want moved = %v", before, after, tt.moves)
			}
		})
	}
}

func TestAUnitThatReadsGeneratedCodeWithNoSymbolsFailsAlone(t *testing.T) {
	const goFile, tsFile = "src/proto/gen/go/x/v1/x.pb.go", "src/proto/gen/ts/x/v1/x_pb.ts"
	misplaced := jsonNamed("id")
	misplaced.Name = proto.String("y/v1/y.proto")
	tests := []struct {
		name, file, readable, src, want string
	}{
		{name: "a Go file with no descriptor", file: goFile, readable: tsFile, src: "package xv1\n", want: "holds no raw descriptor"},
		{name: "a Go descriptor with a line that is no literal", file: goFile, readable: tsFile, src: "const x_rawDesc = \"\" +\n\toops\n", want: "its raw descriptor has the line"},
		{name: "a Go descriptor that does not decode", file: goFile, readable: tsFile, src: "const x_rawDesc = \"\" +\n\t\"\\xff\"\n", want: "does not decode"},
		{name: "a TypeScript file with no descriptor", file: tsFile, readable: goFile, src: "export {};\n", want: "holds no file descriptor"},
		{name: "a TypeScript descriptor that does not end", file: tsFile, readable: goFile, src: `fileDesc("Cg`, want: "does not end"},
		{name: "a TypeScript descriptor that is no base64", file: tsFile, readable: goFile, src: `fileDesc("***")`, want: "no base64"},
		{name: "a Go file whose path is another's", file: goFile, readable: tsFile, src: goSource(t, misplaced), want: "its descriptor is of y/v1/y.proto, and its path says x/v1/x.proto"},
		{name: "a TypeScript file whose path is another's", file: tsFile, readable: goFile, src: tsSource(t, misplaced), want: "its descriptor is of y/v1/y.proto, and its path says x/v1/x.proto"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			files := generatedCode(t, jsonNamed("id"), jsonNamed("id"))
			files[tt.file] = tt.src
			repo := confinetest.WriteTree(t, files)
			b, err := ReadBindings(repo)
			if err != nil {
				t.Fatalf("ReadBindings = %v, want the file held for the units that read it", err)
			}
			key := func(file string) error {
				set := confine.NewInputSet()
				if err := set.AddFile(file); err != nil {
					t.Fatal(err)
				}
				_, err := ComputeKeyCached(repo, set, Facts{}, KeyEnv{Bindings: b})
				return err
			}

			// Act
			reading, other := key(tt.file), key(tt.readable)

			// Assert
			var unreadable *UnreadableBindingError
			if !errors.As(reading, &unreadable) || unreadable.Path != tt.file || !strings.Contains(reading.Error(), tt.want) || !FailsItsSuiteAlone(reading) {
				t.Errorf("a unit that reads it: %v, want it to name %s and say %q", reading, tt.file, tt.want)
			}
			if other != nil {
				t.Errorf("a unit that does not: %v, want it keyed", other)
			}
		})
	}
}

// A checkout whose generated code is gone fails the units that declare it,
// each on its own key, and not the whole run.
func TestAUnitWhoseGeneratedCodeIsGoneFailsAlone(t *testing.T) {
	// Arrange
	repo := t.TempDir()
	b, err := ReadBindings(repo)
	if err != nil {
		t.Fatalf("ReadBindings = %v, want no symbols", err)
	}
	set := confine.NewInputSet()
	if err := set.AddTree("src/proto/gen/ts"); err != nil {
		t.Fatal(err)
	}

	// Act
	_, err = ComputeKeyCached(repo, set, Facts{}, KeyEnv{Bindings: b})

	// Assert
	var missing *MissingInputError
	if !errors.As(err, &missing) || missing.Path != "src/proto/gen/ts" {
		t.Fatalf("err = %v, want the missing code named", err)
	}
}

func TestJSONName(t *testing.T) {
	tests := map[string]string{"id": "id", "some_id": "someId", "a_1b": "a1b", "x__y": "xY", "_lead": "Lead", "tail_": "tail", "Caps_ID": "CapsID"}
	for in, want := range tests {
		t.Run(in, func(t *testing.T) {
			// Act
			got := jsonName(in)

			// Assert
			if got != want {
				t.Fatalf("jsonName(%q) = %q, want %q", in, got, want)
			}
		})
	}
}
