package sidebar

import (
	"slices"
	"testing"
)

func TestFlatten(t *testing.T) {
	tests := []struct {
		name   string
		own    []string
		blocks []repoGroup[string]
		want   []string
	}{
		{name: "a family with no block is its own members", own: []string{"a", "b"}, want: []string{"a", "b"}},
		{name: "every block's members follow the family's own", own: []string{"a"},
			blocks: []repoGroup[string]{{members: []string{"b", "c"}}, {members: []string{"d"}}}, want: []string{"a", "b", "c", "d"}},
		{name: "a family of blocks alone", blocks: []repoGroup[string]{{members: []string{"b"}}}, want: []string{"b"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: room behind the family's own members, which a write
			// through a shared array would show in.
			own := append(slices.Grow([]string(nil), len(tt.own)+4), tt.own...)
			behind := own[len(own):cap(own)]

			// Act
			got := flatten(own, tt.blocks)

			// Assert
			if !slices.Equal(got, tt.want) {
				t.Fatalf("flatten = %v, want %v", got, tt.want)
			}
			if slices.ContainsFunc(behind, func(s string) bool { return s != "" }) {
				t.Fatalf("flatten wrote %v behind the family's own members, which other readers share", behind)
			}
		})
	}
}
