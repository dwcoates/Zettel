package daemonrules

import (
	"go/ast"
	"go/token"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"google.golang.org/protobuf/reflect/protoreflect"

	"zettel/daemon/reposcans/internal/sourcescan"
	frontendv1 "zettel/proto/frontend/v1"
)

// mergeStepWords are the step words no other sense of English spells by
// chance. The record's own table (internal/mergerecord) holds every word; a
// second spelling of one of these is a second wording of a merge step.
var mergeStepWords = []string{"resolving conflicts", "fixing tests"}

// TestOnlyTheMergeRecordWordsAMergeStep holds every step word to the one table
// in internal/mergerecord: a surface, a notice or a summary that needs one
// reads it from the record or asks mergerecord.WordOf.
func TestOnlyTheMergeRecordWordsAMergeStep(t *testing.T) {
	// Arrange
	var spelled []string

	// Act
	sourcescan.EachDaemonSource(t, sourcescan.DaemonRoot(t), []string{"internal/mergerecord"}, func(fset *token.FileSet, file *ast.File) {
		ast.Inspect(file, func(n ast.Node) bool {
			literal, ok := n.(*ast.BasicLit)
			if !ok || literal.Kind != token.STRING {
				return true
			}
			text, err := strconv.Unquote(literal.Value)
			if err != nil {
				t.Fatalf("unquote %s: %v", literal.Value, err)
			}
			for _, word := range mergeStepWords {
				if strings.Contains(text, word) {
					at := fset.Position(literal.Pos())
					spelled = append(spelled, filepath.Base(at.Filename)+":"+strconv.Itoa(at.Line)+" "+literal.Value)
				}
			}
			return true
		})
	})

	// Assert
	if len(spelled) > 0 {
		t.Errorf("a merge step is worded outside internal/mergerecord; use mergerecord.WordOf or the record's word:\n%s", strings.Join(spelled, "\n"))
	}
}

// mergeSurfaces are the messages that draw a merge's status, and every field
// of each that speaks of a merge: the merge-named fields of the footer and the
// row, and every field of the bubble head, which is a merge's throughout.
// `merge`/`record` is the record itself; the others are the row's colour and
// position arms and marks, and the head's glyph, clock and provenance, which
// carry no word and no step. A field joining this list is a second statement of
// a merge's status until shown otherwise.
var mergeSurfaces = []struct {
	message protoreflect.ProtoMessage
	// whole says the message is a merge's throughout: every field is listed.
	whole  bool
	fields []string
}{
	{&frontendv1.FooterStatus{}, false, []string{"merging", "merge_failed", "merged", "merge"}},
	{&frontendv1.RosterRow{}, false, []string{"merge_paused", "merge_turn", "merge", "merging", "merge_queued", "merge_failed", "merged"}},
	{&frontendv1.FeedMergeHead{}, true, []string{"glyph", "runtime", "version", "branch_line", "shared_bubble", "record"}},
}

// TestEveryMergeSurfaceSpeaksOfAMergeThroughItsRecord pins what the footer,
// the sidebar row and the bubble head say of a merge.
func TestEveryMergeSurfaceSpeaksOfAMergeThroughItsRecord(t *testing.T) {
	for _, surface := range mergeSurfaces {
		// Arrange
		descriptor := surface.message.ProtoReflect().Descriptor()

		// Act
		var named []string
		fields := descriptor.Fields()
		for i := range fields.Len() {
			field := fields.Get(i)
			name := string(field.Name())
			typed := field.Message() != nil && strings.Contains(string(field.Message().Name()), "Merge")
			if surface.whole || strings.Contains(name, "merg") || typed {
				named = append(named, name)
			}
		}

		// Assert
		want := slices.Sorted(slices.Values(surface.fields))
		slices.Sort(named)
		if !slices.Equal(named, want) {
			t.Errorf("%s speaks of a merge through %v, want %v: its merge status is drawn from MergeRecord alone", descriptor.Name(), named, want)
		}
	}
}

// TestNoMergeSurfaceCarriesAPieceOfTheRecord walks what each surface holds: a
// word, step or tab of a merge reaches a surface only inside its MergeRecord.
func TestNoMergeSurfaceCarriesAPieceOfTheRecord(t *testing.T) {
	record := (&frontendv1.MergeRecord{}).ProtoReflect().Descriptor().FullName()
	pieces := map[protoreflect.FullName]bool{
		(&frontendv1.MergeWord{}).ProtoReflect().Descriptor().FullName(): true,
		(&frontendv1.MergeStep{}).ProtoReflect().Descriptor().FullName(): true,
		(&frontendv1.MergeTab{}).ProtoReflect().Descriptor().FullName():  true,
	}
	for _, surface := range mergeSurfaces {
		// Arrange
		root := surface.message.ProtoReflect().Descriptor()
		seen := map[protoreflect.FullName]bool{}

		// Act / Assert
		var walk func(message protoreflect.MessageDescriptor, path string)
		walk = func(message protoreflect.MessageDescriptor, path string) {
			if seen[message.FullName()] || message.FullName() == record {
				return
			}
			seen[message.FullName()] = true
			if pieces[message.FullName()] {
				t.Errorf("%s carries a %s outside its MergeRecord", path, message.Name())
				return
			}
			fields := message.Fields()
			for i := range fields.Len() {
				if next := fields.Get(i).Message(); next != nil {
					walk(next, path+"."+string(fields.Get(i).Name()))
				}
			}
		}
		walk(root, string(root.Name()))
	}
}

// retiredMergeRows are the rows the record's tabs replaced: the ones that only
// grouped others, and a merge queue lead's landing. Stored ones are still read
// (internal/wsm), and none is made.
var retiredMergeRows = []string{"FeedMergeTab_Tests", "FeedMergeTab_ResolvingConflicts", "FeedMergeTab_FixingTests", "FeedLanding"}

// TestNoRowStatesAMergesTabsBesideItsRecord fails a daemon source that makes one of
// them again, which would be a second statement of a merge's tabs.
func TestNoRowStatesAMergesTabsBesideItsRecord(t *testing.T) {
	// Arrange
	var made []string

	// Act
	sourcescan.EachDaemonSource(t, sourcescan.DaemonRoot(t), []string{"internal/wsm"}, func(fset *token.FileSet, file *ast.File) {
		ast.Inspect(file, func(n ast.Node) bool {
			literal, ok := n.(*ast.CompositeLit)
			if !ok {
				return true
			}
			if named, ok := literal.Type.(*ast.SelectorExpr); ok && slices.Contains(retiredMergeRows, named.Sel.Name) {
				made = append(made, fset.Position(literal.Pos()).String())
			}
			return true
		})
	})

	// Assert
	if len(made) > 0 {
		t.Errorf("a merge's tabs are drawn beside its record (frontend.v1.MergeRecord.tabs):\n%s", strings.Join(made, "\n"))
	}
}
