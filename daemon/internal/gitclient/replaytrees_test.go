package gitclient

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// picksNamed answers one commit to replay per name, each on the one before it:
// the commit "b" has the tree "tb", and its parent, "a", the tree "ta". The
// first one's parent has the tree "tbase".
func picksNamed(names ...string) []replayPick {
	picks := make([]replayPick, len(names))
	parent := "base"
	for i, name := range names {
		picks[i] = replayPick{commit: name, tree: "t" + name, parent: parent, parentTree: "t" + parent}
		parent = name
	}
	return picks
}

// scriptedMerges answers merges from a table, recording each batch. A merge
// the table does not hold fails the test.
type scriptedMerges struct {
	t       *testing.T
	answers map[treeMerge]mergedTree
	batches [][]treeMerge
}

func (s *scriptedMerges) run(merges []treeMerge) ([]mergedTree, error) {
	s.t.Helper()
	s.batches = append(s.batches, merges)
	var out []mergedTree
	for _, m := range merges {
		answer, scripted := s.answers[m]
		if !scripted {
			s.t.Fatalf("batch %d asked for the merge %+v, which is not one of the script's", len(s.batches), m)
		}
		out = append(out, answer)
	}
	return out, nil
}

func TestSettleTreesReplaysEachCommitOntoTheTreeBeforeIt(t *testing.T) {
	clean := func(tree string) mergedTree { return mergedTree{tree: tree} }
	conflict := func(tree, path string) mergedTree {
		return mergedTree{tree: tree, conflict: true, conflicted: []string{path}}
	}
	tests := []struct {
		name    string
		picks   []replayPick
		answers map[treeMerge]mergedTree
		want    replayedTrees
	}{
		{
			name:    "one commit needs no guess",
			picks:   picksNamed("a"),
			answers: map[treeMerge]mergedTree{{"tbase", "tip", "a"}: clean("A")},
			want:    replayedTrees{trees: []string{"A"}, batches: 1},
		},
		{
			name:  "one commit that conflicts",
			picks: picksNamed("a"),
			answers: map[treeMerge]mergedTree{
				{"tbase", "tip", "a"}: conflict("X", "f.go"),
			},
			want: replayedTrees{conflict: true, conflicted: []string{"f.go"}, batches: 1},
		},
		{
			name:  "guesses that hold settle everything in the second batch",
			picks: picksNamed("a", "b", "c"),
			answers: map[treeMerge]mergedTree{
				{"tbase", "tip", "a"}: clean("A"),
				{"tbase", "tip", "b"}: clean("B"),
				{"ta", "A", "b"}:      clean("B"),
				{"tb", "B", "c"}:      clean("C"),
			},
			want: replayedTrees{trees: []string{"A", "B", "C"}, batches: 2},
		},
		{
			name:  "the first commit's own merge conflicts in the guess, which is its real merge",
			picks: picksNamed("a", "b"),
			answers: map[treeMerge]mergedTree{
				{"tbase", "tip", "a"}: conflict("X", "f.go"),
			},
			want: replayedTrees{conflict: true, conflicted: []string{"f.go"}, batches: 1},
		},
		{
			// The guess for b merges a and b at once and conflicts; b alone on
			// a's true tree is clean.
			name:  "a guess that conflicts while the real merge is clean",
			picks: picksNamed("a", "b", "c"),
			answers: map[treeMerge]mergedTree{
				{"tbase", "tip", "a"}: clean("A"),
				{"tbase", "tip", "b"}: conflict("X", "f.go"),
				{"ta", "A", "b"}:      clean("B"),
				{"tb", "X", "c"}:      conflict("Y", "f.go"),
				{"tb", "B", "c"}:      clean("C"),
			},
			want: replayedTrees{trees: []string{"A", "B", "C"}, batches: 3},
		},
		{
			// The guess for b is clean because b undoes what a did.
			name:  "a guess that is clean while the real merge conflicts",
			picks: picksNamed("a", "b", "c"),
			answers: map[treeMerge]mergedTree{
				{"tbase", "tip", "a"}: clean("A"),
				{"tbase", "tip", "b"}: clean("G"),
				{"ta", "A", "b"}:      conflict("X", "f.go"),
				{"tb", "G", "c"}:      clean("C"),
			},
			want: replayedTrees{trees: []string{"A"}, conflict: true, conflicted: []string{"f.go"}, batches: 2},
		},
		{
			// A directory a rename splits conflicts with no path named.
			name:  "a guess that conflicts naming no path while the real merge is clean",
			picks: picksNamed("a", "b", "c"),
			answers: map[treeMerge]mergedTree{
				{"tbase", "tip", "a"}: clean("A"),
				{"tbase", "tip", "b"}: {tree: "X", conflict: true},
				{"ta", "A", "b"}:      clean("B"),
				{"tb", "X", "c"}:      clean("Y"),
				{"tb", "B", "c"}:      clean("C"),
			},
			want: replayedTrees{trees: []string{"A", "B", "C"}, batches: 3},
		},
		{
			name:  "a real conflict that names no path",
			picks: picksNamed("a", "b"),
			answers: map[treeMerge]mergedTree{
				{"tbase", "tip", "a"}: clean("A"),
				{"ta", "A", "b"}:      {tree: "X", conflict: true},
			},
			want: replayedTrees{trees: []string{"A"}, conflict: true, batches: 2},
		},
		{
			// c's first real merge ran on the guess G, not on b's true tree.
			name:  "a clean merge onto a wrong guess does not count",
			picks: picksNamed("a", "b", "c"),
			answers: map[treeMerge]mergedTree{
				{"tbase", "tip", "a"}: clean("A"),
				{"tbase", "tip", "b"}: clean("G"),
				{"ta", "A", "b"}:      clean("B"),
				{"tb", "G", "c"}:      clean("wrong"),
				{"tb", "B", "c"}:      conflict("X", "g.go"),
			},
			want: replayedTrees{trees: []string{"A", "B"}, conflict: true, conflicted: []string{"g.go"}, batches: 3},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			// THE FIRST COMMIT THAT CONFLICTS ENDS IT, so a guess the script
			// does not name is answered as a clean merge nobody reads.
			answers := map[treeMerge]mergedTree{}
			for k := range tt.picks[:len(tt.picks)-1] {
				answers[treeMerge{"tbase", "tip", tt.picks[k].commit}] = clean("unread")
			}
			for m, answer := range tt.answers {
				answers[m] = answer
			}
			merges := &scriptedMerges{t: t, answers: answers}

			// Act.
			got, err := settleTrees("tip", tt.picks, merges.run)

			// Assert.
			if err != nil || !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("settleTrees = (%+v, %v), want %+v", got, err, tt.want)
			}
			if len(merges.batches) != tt.want.batches {
				t.Fatalf("%d batches ran, want %d: %v", len(merges.batches), tt.want.batches, merges.batches)
			}
		})
	}
}

func TestSettleTreesTakesNoMoreBatchesThanCommitsAfterTheGuess(t *testing.T) {
	for n := 1; n <= 6; n++ {
		t.Run(fmt.Sprintf("%d commits", n), func(t *testing.T) {
			// Arrange: every merge's tree depends on the exact tree it took, so
			// no guess ever holds.
			names := make([]string, n)
			want := make([]string, n)
			for i := range names {
				names[i] = string(rune('a' + i))
				want[i] = "tip+" + strings.Join(names[:i+1], "+")
			}
			batches := 0
			merge := func(merges []treeMerge) ([]mergedTree, error) {
				batches++
				out := make([]mergedTree, len(merges))
				for i, m := range merges {
					out[i] = mergedTree{tree: m.input + "+" + m.commit}
				}
				return out, nil
			}

			// Act.
			got, err := settleTrees("tip", picksNamed(names...), merge)

			// Assert.
			if err != nil || !reflect.DeepEqual(got.trees, want) || got.conflicted != nil {
				t.Fatalf("settleTrees = (%+v, %v), want the trees %v", got, err, want)
			}
			if got.batches != batches || batches > n+1 {
				t.Fatalf("%d batches ran and %d were counted, want no more than %d", batches, got.batches, n+1)
			}
		})
	}
}

func TestABatchThatSettlesNoCommitIsAnError(t *testing.T) {
	tests := []struct {
		name          string
		batch         int
		before, after int
		wantErr       bool
	}{
		{name: "the guess may settle none", batch: 1},
		{name: "a later batch that settles one", batch: 2, before: 1, after: 2},
		{name: "a later batch that settles none", batch: 3, before: 2, after: 2, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act.
			err := settledMore(tt.batch, tt.before, tt.after, 5)

			// Assert.
			if (err != nil) != tt.wantErr {
				t.Fatalf("settledMore = %v, want an error: %t", err, tt.wantErr)
			}
			if tt.wantErr && !strings.Contains(err.Error(), "batch 3 of a replay of 5 commits settled none beyond the first 2") {
				t.Fatalf("settledMore = %v, want the batch and the commits named", err)
			}
		})
	}
}

func TestSettleTreesFailsOnABatchItCannotUse(t *testing.T) {
	boom := errors.New("boom")
	answer := func(n int, err error) func([]treeMerge) ([]mergedTree, error) {
		return func([]treeMerge) ([]mergedTree, error) { return make([]mergedTree, n), err }
	}
	tests := []struct {
		name  string
		picks []replayPick
		// failing is the batch, counted from 1, that answers bad.
		failing int
		bad     func([]treeMerge) ([]mergedTree, error)
		want    string
	}{
		{name: "a guess that fails", picks: picksNamed("a", "b"), failing: 1, bad: answer(0, boom), want: "boom"},
		{name: "a real batch that fails", picks: picksNamed("a", "b"), failing: 2, bad: answer(0, boom), want: "boom"},
		{name: "too few answers", picks: picksNamed("a", "b", "c"), failing: 1, bad: answer(1, nil), want: "answered 1 of 2 merges"},
		{name: "too many answers", picks: picksNamed("a"), failing: 1, bad: answer(2, nil), want: "answered 2 of 1 merges"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			batch := 0
			merge := func(merges []treeMerge) ([]mergedTree, error) {
				batch++
				if batch == tt.failing {
					return tt.bad(merges)
				}
				out := make([]mergedTree, len(merges))
				for i := range out {
					out[i].tree = fmt.Sprintf("T%d.%d", batch, i)
				}
				return out, nil
			}

			// Act.
			got, err := settleTrees("tip", tt.picks, merge)

			// Assert.
			if err == nil || !strings.Contains(err.Error(), tt.want) || !reflect.DeepEqual(got, replayedTrees{}) {
				t.Fatalf("settleTrees = (%+v, %v), want nothing and an error naming %q", got, err, tt.want)
			}
		})
	}
}

func TestParseMergedTreesReadsEveryMerge(t *testing.T) {
	a, b := oid(1), oid(2)
	tests := []struct {
		name string
		out  string
		want []mergedTree
	}{
		{name: "nothing merged"},
		{name: "a clean merge", out: "1\x00" + a + "\x00\x00", want: []mergedTree{{tree: a}}},
		{name: "a conflicted merge", out: "0\x00" + a + "\x00f.go\x00dir/a b\n.go\x00\x00",
			want: []mergedTree{{tree: a, conflict: true, conflicted: []string{"f.go", "dir/a b\n.go"}}}},
		{name: "a conflicted merge that names no path", out: "0\x00" + a + "\x00\x00", want: []mergedTree{{tree: a, conflict: true}}},
		{name: "several merges", out: "1\x00" + a + "\x00\x000\x00" + b + "\x00f.go\x00\x001\x00" + b + "\x00\x00",
			want: []mergedTree{{tree: a}, {tree: b, conflict: true, conflicted: []string{"f.go"}}, {tree: b}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act.
			got, err := parseMergedTrees(tt.out)

			// Assert.
			if err != nil || !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("parseMergedTrees = (%+v, %v), want %+v", got, err, tt.want)
			}
		})
	}
}

func TestParseMergedTreesRefusesWhatItCannotRead(t *testing.T) {
	a := oid(1)
	tests := []struct {
		name string
		out  string
		want string
	}{
		{name: "no final NUL", out: "1\x00" + a + "\x00", want: "cut short"},
		{name: "a merge with no tree", out: "1\x00\x00", want: "cut short"},
		{name: "a tree that is none", out: "1\x00nothing\x00\x00", want: `"nothing" where a tree belongs`},
		{name: "a status that is none", out: "2\x00" + a + "\x00\x00", want: `status "2"`},
		{name: "a clean merge with conflicts", out: "1\x00" + a + "\x00f.go\x00\x00", want: `status "1" with 1 conflicted`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act.
			got, err := parseMergedTrees(tt.out)

			// Assert.
			if err == nil || !strings.Contains(err.Error(), tt.want) || got != nil {
				t.Fatalf("parseMergedTrees = (%+v, %v), want an error naming %q", got, err, tt.want)
			}
		})
	}
}

func TestTailKeepsTheEndOfALongText(t *testing.T) {
	tests := []struct{ name, in, want string }{
		{name: "a short text whole", in: "short", want: "short"},
		{name: "a long text's end", in: strings.Repeat("a", 50) + strings.Repeat("b", 200), want: strings.Repeat("b", 200)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act and assert.
			if got := tail(tt.in); got != tt.want {
				t.Fatalf("tail = %q, want %q", got, tt.want)
			}
		})
	}
}
