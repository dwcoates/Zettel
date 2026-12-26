package db

import (
	"encoding/binary"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	storev1 "zettel/proto/store/v1"
)

// compressFrame is the compressed form of a plain frame. It is test code until
// the build that writes the form lands (storedframe.go says why).
func compressFrame(t *testing.T, plain []byte) []byte {
	t.Helper()
	return compressedFrameStating(t, uint64(len(plain)), plain)
}

// compressedFrameStating is compressFrame with the stated length the caller's.
func compressedFrameStating(t *testing.T, length uint64, plain []byte) []byte {
	t.Helper()
	encoder, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1))
	if err != nil {
		t.Fatalf("zstd.NewWriter: %v", err)
	}
	defer encoder.Close() //nolint:errcheck // an encoder with no stream has nothing to flush
	return encoder.EncodeAll(plain, binary.AppendUvarint([]byte{compressedFrameLead}, length))
}

func marshaled(t *testing.T, entry *storev1.StoreEntry) []byte {
	t.Helper()
	plain, err := proto.Marshal(entry)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	return plain
}

// settledProse is a page line whose frame is about SIZE bytes.
func settledProse(size int) *storev1.StoreEntry {
	var markdown strings.Builder
	for i := 0; markdown.Len() < size; i++ {
		fmt.Fprintf(&markdown, "line %d of the answer\n", i)
	}
	return pageEntry("w-big", "u-big", "agent-1", frameItem(activityFrame("agent-1", "act-big", proseSaying(markdown.String()))))
}

func TestAStoredFrameIsReadInEitherForm(t *testing.T) {
	small, large := settledProse(1), settledProse(40<<10)
	tests := []struct {
		name   string
		stored []byte
		want   *storev1.StoreEntry
	}{
		{"plain", marshaled(t, small), small},
		{"plain and large", marshaled(t, large), large},
		{"compressed", compressFrame(t, marshaled(t, small)), small},
		{"compressed and large", compressFrame(t, marshaled(t, large)), large},
		{"compressed and tiny", compressFrame(t, marshaled(t, &storev1.StoreEntry{WriteId: "w"})), &storev1.StoreEntry{WriteId: "w"}},
		{"plain and empty", nil, &storev1.StoreEntry{}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Act
			entry, err := readStoredFrame(test.stored)

			// Assert
			if err != nil {
				t.Fatalf("readStoredFrame: %v", err)
			}
			if !proto.Equal(entry, test.want) {
				t.Fatalf("the frame read back differs from the one stored")
			}
		})
	}
}

// The zstd header changes its form with the size of what it holds: whether and
// in how many bytes it states that size, and whether it has a window.
func TestACompressedFrameIsReadAtEverySizeWhereItsHeaderChanges(t *testing.T) {
	for _, size := range []int{255, 256, 257, 1024, 1025, 65_791, 65_792, 200 << 10, 9 << 20} {
		t.Run(fmt.Sprint(size, " bytes"), func(t *testing.T) {
			// Arrange: the id fills the entry to exactly SIZE bytes.
			entry := &storev1.StoreEntry{WriteId: strings.Repeat("w", size)}
			entry.WriteId = entry.WriteId[:size-(proto.Size(entry)-size)]
			plain := marshaled(t, entry)
			if len(plain) != size {
				t.Fatalf("the plain frame is %d bytes, want %d", len(plain), size)
			}

			// Act
			read, err := readStoredFrame(compressFrame(t, plain))

			// Assert
			if err != nil {
				t.Fatalf("readStoredFrame: %v", err)
			}
			if !proto.Equal(read, entry) {
				t.Fatal("the frame read back differs from the one stored")
			}
		})
	}
}

func TestADamagedCompressedFrameIsRefused(t *testing.T) {
	plain := marshaled(t, settledProse(4<<10))
	whole := compressFrame(t, plain)
	flipped := slices.Clone(whole)
	flipped[len(flipped)/2] ^= 0xff
	garbled := compressFrame(t, []byte{compressedFrameLead})
	claimsMore, err := (&zstd.Header{SingleSegment: true, HasFCS: true, FrameContentSize: 900_000_000}).AppendTo(binary.AppendUvarint([]byte{compressedFrameLead}, 10_000))
	if err != nil {
		t.Fatalf("AppendTo: %v", err)
	}
	// Below the decoder's own limit on a window, so that only the stated length
	// stands in its way.
	secondClaimsMore, err := (&zstd.Header{SingleSegment: true, HasFCS: true, FrameContentSize: 500_000_000}).AppendTo(slices.Clone(whole))
	if err != nil {
		t.Fatalf("AppendTo: %v", err)
	}
	claimsNothing, err := (&zstd.Header{WindowSize: 1 << 20}).AppendTo(binary.AppendUvarint([]byte{compressedFrameLead}, 900_000_000))
	if err != nil {
		t.Fatalf("AppendTo: %v", err)
	}
	tests := []struct {
		name   string
		stored []byte
		want   error
	}{
		{"a second compressed frame that claims far more", secondClaimsMore, errFrameLengthDisagrees},
		{"a great length over compressed bytes that claim none", claimsNothing, errFrameLengthDisagrees},
		{"a length one too long", compressedFrameStating(t, uint64(len(plain))+1, plain), errFrameLengthDisagrees},
		{"a length one too short", compressedFrameStating(t, uint64(len(plain))-1, plain), errFrameLengthDisagrees},
		{"a length no value can have", compressedFrameStating(t, maxPlainFrameBytes+1, plain), errFrameLengthDamaged},
		{"a length that never ends", append([]byte{compressedFrameLead}, 0xff, 0xff, 0xff), errFrameLengthDamaged},
		{"a length past 64 bits", append([]byte{compressedFrameLead}, slices.Repeat([]byte{0xff}, 11)...), errFrameLengthDamaged},
		{"a length of zero with nothing after it", []byte{compressedFrameLead, 0}, errFrameLengthDamaged},
		{"a length of zero over an empty frame", compressFrame(t, nil), errFrameLengthDamaged},
		{"nothing after the length", binary.AppendUvarint([]byte{compressedFrameLead}, uint64(len(plain))), io.ErrUnexpectedEOF},
		{"compressed bytes that claim far more than was stated", claimsMore, errFrameLengthDisagrees},
		{"bytes that are not zstd's", append([]byte{compressedFrameLead, 4}, "text"...), zstd.ErrMagicMismatch},
		{"a changed byte", flipped, nil},
		{"a second compressed frame after it", append(slices.Clone(whole), whole[3:]...), errFrameLengthDisagrees},
		{"contents that are no entry", garbled, nil},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Act
			entry, err := readStoredFrame(test.stored)

			// Assert
			if err == nil || entry != nil {
				t.Fatalf("readStoredFrame = %v, %v, want a refusal", entry, err)
			}
			if test.want != nil && !errors.Is(err, test.want) {
				t.Fatalf("readStoredFrame = %v, want %v", err, test.want)
			}
		})
	}
}

func TestACompressedFrameCutShortAnywhereIsRefused(t *testing.T) {
	// Arrange
	whole := compressFrame(t, marshaled(t, settledProse(2<<10)))

	for cut := 1; cut < len(whole); cut++ {
		// Act
		_, err := readStoredFrame(whole[:cut])

		// Assert
		if err == nil {
			t.Fatalf("a frame cut to %d of its %d bytes was read", cut, len(whole))
		}
	}
}

// TestNoSerializedMessageBeginsWithTheCompressedLead is what lets one byte say
// which form a frame is in. A message's first byte begins its first field's
// tag, so it is enough that no tag begins with one below 8: field numbers grow
// into the varint's later bytes, and every such first byte is at least 128.
func TestNoSerializedMessageBeginsWithTheCompressedLead(t *testing.T) {
	// Arrange
	types := []protowire.Type{protowire.VarintType, protowire.Fixed64Type, protowire.BytesType, protowire.StartGroupType, protowire.Fixed32Type}
	numbers := []protowire.Number{protowire.MaxValidNumber}
	for number := protowire.MinValidNumber; number <= 1<<15; number++ {
		numbers = append(numbers, number)
	}

	for _, number := range numbers {
		for _, wireType := range types {
			// Act
			first := protowire.AppendTag(nil, number, wireType)[0]

			// Assert
			if first < 8 {
				t.Fatalf("field %d of wire type %d begins with byte %d", number, wireType, first)
			}
		}
	}
}

func TestAFrameThatBeginsNeitherFormIsRefused(t *testing.T) {
	for lead := byte(1); lead < 8; lead++ {
		t.Run(fmt.Sprint("lead byte ", lead), func(t *testing.T) {
			// Arrange
			stored := append([]byte{lead}, compressFrame(t, marshaled(t, settledProse(1)))[1:]...)

			// Act
			_, err := readStoredFrame(stored)

			// Assert
			if err == nil {
				t.Fatal("the frame was read")
			}
		})
	}
}

// ---- a compressed row in the database ----

// storeCompressed writes ENTRY and puts its row's frame in the compressed form.
func storeCompressed(t *testing.T, d *DB, entry *storev1.StoreEntry) {
	t.Helper()
	if _, err := d.WriteBatch(ctx(), "test-producer", WriteInteractive, batch(entry), nil); err != nil {
		t.Fatalf("WriteBatch: %v", err)
	}
	plain := scalar[[]byte](t, d, `SELECT frame FROM entry WHERE upsert_key = ?`, entry.GetUpsertKey())
	setFrame(t, d, entry.GetUpsertKey(), compressFrame(t, plain))
}

func setFrame(t *testing.T, d *DB, upsertKey string, stored []byte) {
	t.Helper()
	if _, err := d.sql.Exec(`UPDATE entry SET frame = ? WHERE upsert_key = ?`, stored, upsertKey); err != nil {
		t.Fatalf("rewriting the frame: %v", err)
	}
}

func TestAPageServesACompressedRow(t *testing.T) {
	// Arrange
	d, _ := newStore(t)
	entry := settledProse(4 << 10)
	storeCompressed(t, d, entry)

	// Act
	opened, err := d.OpenPage(ctx(), "agent-1", Repaint())

	// Assert
	if err != nil {
		t.Fatalf("OpenPage: %v", err)
	}
	lines := opened.Page.GetLines()
	if len(lines) != 1 || !proto.Equal(lines[0].GetLine(), entry.GetAgentUpdate().GetServeableFrame()) {
		t.Fatalf("lines = %v, want the one stored", lines)
	}
}

func TestAWriteOverACompressedRowReadsWhatItHeld(t *testing.T) {
	// Arrange: the row holds a conclusion and its turn.
	d, _ := newStore(t)
	storeCompressed(t, d, stampedTurn(settledProse(4<<10), "turn-1"))

	// Act: a late start of the same unit, which must not reopen it.
	late := pageEntry("w-late", "u-big", "agent-1", frameItem(activityFrame("agent-1", "act-big", prose())))
	if _, err := d.WriteBatch(ctx(), "test-producer", WriteInteractive, batch(late), nil); err != nil {
		t.Fatalf("WriteBatch: %v", err)
	}

	// Assert
	stored, err := readStoredFrame(scalar[[]byte](t, d, `SELECT frame FROM entry WHERE upsert_key = 'u-big'`))
	if err != nil {
		t.Fatalf("readStoredFrame: %v", err)
	}
	if stored.GetTurn().GetValue() != "turn-1" || !activityIsSettled(pageLineActivity(stored.GetAgentUpdate().GetServeableFrame())) {
		t.Fatalf("the row holds %v, want its conclusion and its turn", stored)
	}
}

func TestAPageHoldingADamagedCompressedRowFailsLoudly(t *testing.T) {
	// Arrange
	d, s := newStore(t)
	entry := settledProse(4 << 10)
	storeCompressed(t, d, entry)
	whole := scalar[[]byte](t, d, `SELECT frame FROM entry WHERE upsert_key = 'u-big'`)
	setFrame(t, d, "u-big", whole[:len(whole)/2])

	// Act
	_, err := d.OpenPage(ctx(), "agent-1", Repaint())

	// Assert
	if !errors.Is(err, ErrStorage) {
		t.Fatalf("OpenPage = %v, want a storage failure", err)
	}
	s.assertLogged(t, "error", "cannot be decoded")
}

// ---- the one reader ----

const protoPackage = "google.golang.org/protobuf/proto"

// protoDecodes names every function of FILE that decodes a protobuf message
// itself: that reaches any name of the proto package beginning "Unmarshal".
func protoDecodes(file *ast.File) []string {
	alias := ""
	for _, spec := range file.Imports {
		if path, err := strconv.Unquote(spec.Path.Value); err == nil && path == protoPackage {
			alias = "proto"
			if spec.Name != nil {
				alias = spec.Name.Name
			}
		}
	}
	if alias == "" {
		return nil
	}
	var found []string
	for _, declaration := range file.Decls {
		name := "a package-level declaration"
		if fn, ok := declaration.(*ast.FuncDecl); ok {
			name = fn.Name.Name
		}
		ast.Inspect(declaration, func(node ast.Node) bool {
			selector, ok := node.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if pkg, ok := selector.X.(*ast.Ident); ok && pkg.Name == alias && strings.HasPrefix(selector.Sel.Name, "Unmarshal") {
				found = append(found, name)
			}
			return true
		})
	}
	return found
}

// eachProductionFile hands every production source file of the store's module to
// visit, parsed, with its path from the module's root.
func eachProductionFile(t *testing.T, visit func(rel string, file *ast.File)) {
	t.Helper()
	root := filepath.Join("..", "..")
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		visit(filepath.ToSlash(rel), file)
		return nil
	})
	if err != nil {
		t.Fatalf("walking the store's source: %v", err)
	}
}

// TestEveryStoredFrameIsReadThroughOneFunction: a frame decoded anywhere else
// would fail on the first compressed row it met. The one other decode in the
// store is of a batch's stored answer, which is no frame.
func TestEveryStoredFrameIsReadThroughOneFunction(t *testing.T) {
	// Arrange
	want := map[string]int{
		"internal/db/storedframe.go: readStoredFrame":   1,
		"internal/db/writerbatch.go: decodeBatchAnswer": 1,
		// cursor_keepalive.lines, which is no entry's frame.
		"internal/db/cursorkeepalive.go: servedCursorKeepalive": 1,
		// detached_work.terminal, in the two messages it may hold. It is stored
		// as written and never compressed (db.go says so where the column is).
		"internal/db/settlement.go: recordedEnding": 2,
	}

	// Act
	got := map[string]int{}
	eachProductionFile(t, func(rel string, file *ast.File) {
		for _, name := range protoDecodes(file) {
			got[rel+": "+name]++
		}
	})

	// Assert
	if !maps.Equal(got, want) {
		t.Fatalf("protobuf messages are decoded in %v, want %v; a stored frame is read through readStoredFrame", got, want)
	}
}

func TestTheFrameReadCheckSeesEveryWayToDecode(t *testing.T) {
	tests := []struct {
		name, source string
		want         []string
	}{
		{"a call", `import "google.golang.org/protobuf/proto"; func f() { proto.Unmarshal(nil, nil) }`, []string{"f"}},
		{"options", `import "google.golang.org/protobuf/proto"; func f() { proto.UnmarshalOptions{}.Unmarshal(nil, nil) }`, []string{"f"}},
		{"a renamed import", `import pb "google.golang.org/protobuf/proto"; func f() { pb.Unmarshal(nil, nil) }`, []string{"f"}},
		{"a function value", `import "google.golang.org/protobuf/proto"; var decode = proto.Unmarshal`, []string{"a package-level declaration"}},
		{"another package's", `import "encoding/json"; func f() { json.Unmarshal(nil, nil) }`, nil},
		{"an encode", `import "google.golang.org/protobuf/proto"; func f() { proto.Marshal(nil) }`, nil},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Arrange
			file, err := parser.ParseFile(token.NewFileSet(), "f.go", "package f; "+test.source, 0)
			if err != nil {
				t.Fatalf("ParseFile: %v", err)
			}

			// Act
			got := protoDecodes(file)

			// Assert
			if !slices.Equal(got, test.want) {
				t.Fatalf("protoDecodes = %v, want %v", got, test.want)
			}
		})
	}
}
