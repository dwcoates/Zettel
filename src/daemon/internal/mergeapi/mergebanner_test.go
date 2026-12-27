package mergeapi

import (
	"testing"
)

func TestMergeEndString(t *testing.T) {
	cases := []struct {
		end  MergeEnd
		want string
	}{
		{end: MergeLanded, want: "landed"},
		{end: MergeFailed, want: "failed"},
		{end: MergeAbandoned, want: "abandoned"},
		{end: MergeEnd(7), want: "MergeEnd(7)"},
	}
	for _, tc := range cases {
		t.Run(tc.want, func(t *testing.T) {
			// Act
			got := tc.end.String()

			// Assert
			if got != tc.want {
				t.Fatalf("String() = %q, want %q", got, tc.want)
			}
		})
	}
}
