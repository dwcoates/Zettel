package mergeapi

import (
	"testing"
)

func TestDetachedOutcomeBannerLine(t *testing.T) {
	tests := []struct {
		name string
		out  Ending
		want string
	}{
		{name: "a landing names its target", out: Ending{Kind: EndingLanded, Summary: "it landed as commit abc", MergedInto: "master"}, want: "Merged into master"},
		{name: "a branch already on its target keeps its summary", out: Ending{Kind: EndingLanded, Summary: "the branch was already on master; nothing needed merging"}, want: "the branch was already on master; nothing needed merging"},
		{name: "a failure keeps its summary", out: Ending{Kind: EndingFailed, Summary: "the tests failed"}, want: "the tests failed"},
		{name: "an abandonment keeps its summary", out: Ending{Kind: EndingAbandoned, Summary: "taken off the queue"}, want: "taken off the queue"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := tt.out.BannerLine()

			// Assert
			if got != tt.want {
				t.Fatalf("bannerLine() = %q, want %q", got, tt.want)
			}
		})
	}
}
