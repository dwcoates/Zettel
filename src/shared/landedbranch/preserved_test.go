package landedbranch

import "testing"

func TestPreservedRefsIsTheWorkspacesOwnPrefix(t *testing.T) {
	// Act.
	got := PreservedRefs("0123456789abcdef")

	// Assert: it ends in a slash, so another workspace's id never matches.
	if want := "refs/zettel/expired/0123456789abcdef/"; got != want {
		t.Fatalf("PreservedRefs = %q, want %q", got, want)
	}
}
