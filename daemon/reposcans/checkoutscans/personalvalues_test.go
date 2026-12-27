package checkoutscans

import (
	"testing"
	"time"
)

// personalValuesBound is three times the check's worst wall time over the whole
// checkout, 7.1s at a load average of 73-100 (2026-12-23).
const personalValuesBound = 21 * time.Second

// No file of Zettel names a person: tools/lint/check-personal-values.mjs, whose own
// cases are tools/lint/test-check-personal-values.sh, says what is looked for and why.
// Its verdict is this machine's too, since it looks for the values of whoever
// is signed in here, so the suite keys this package on them (tools/test/runner/roster,
// HostFacts).
func TestNoSourceCarriesAPersonalValue(t *testing.T) {
	// Arrange
	root, files := realSources(t)

	// Act
	out, err := runCheck(t, root, files, personalValuesBound, "node", "tools/lint/check-personal-values.mjs", "--files-from")

	// Assert
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
