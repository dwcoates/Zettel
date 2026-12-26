package slugrule

import (
	"strings"
	"testing"
)

func TestFits(t *testing.T) {
	tests := []struct {
		name string
		slug string
		want bool
	}{
		{name: "four words", slug: "zettel-input-box-shorter", want: true},
		{name: "five words", slug: "zettel-input-box-much-shorter", want: false},
		{name: "over the length bound", slug: strings.Repeat("a", MaxLen+1), want: false},
		{name: "at the length bound", slug: strings.Repeat("a", MaxLen), want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Fits(tt.slug); got != tt.want {
				t.Fatalf("Fits(%q) = %v, want %v", tt.slug, got, tt.want)
			}
		})
	}
}

func TestWordCountCountsAlphanumericRuns(t *testing.T) {
	if got := WordCount("Fix the login-bug 2"); got != 5 {
		t.Fatalf("WordCount = %d, want 5", got)
	}
}

func TestFromAnswersTheShape(t *testing.T) {
	tests := []struct {
		name string
		text string
		want string
	}{
		{name: "a slug already", text: "agent-ack", want: "agent-ack"},
		{name: "underscores", text: "white_check_mark", want: "white-check-mark"},
		{name: "a plus", text: "+1", want: "1"},
		{name: "an apostrophe", text: "o'clock", want: "o-clock"},
		{name: "a skin tone", text: "wave::skin-tone-2", want: "wave-skin-tone-2"},
		{name: "capitals", text: "LGTM", want: "lgtm"},
		{name: "hyphens at the ends and doubled", text: "-a--b-", want: "a-b"},
		{name: "no ASCII letter or digit", text: "\u5bff\u53f8", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := From(tt.text)

			// Assert
			if got != tt.want || (got != "" && !Shaped(got)) {
				t.Fatalf("From(%q) = %q, want %q in the shape", tt.text, got, tt.want)
			}
		})
	}
}

func TestShapedRefusesWhatIsNoSlug(t *testing.T) {
	for _, slug := range []string{"", "a_b", "+1", "A", "-a", "a-", "a--b", "a/b"} {
		if Shaped(slug) {
			t.Errorf("Shaped(%q) = true, want false", slug)
		}
	}
}
