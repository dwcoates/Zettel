package unitout

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

// The bounds a failure's text is held to (testrun.v1.TestRunTestFailureText).
const (
	// TextBytes bounds one test's failure text, its cut mark included.
	TextBytes = 4000
	// UnitTextBytes bounds what a unit's failed tests carry together: a
	// unit's verdict is one event, which its readers read with protodelim's
	// 4 MiB default limit.
	UnitTextBytes = 256 << 10
)

// Unattributed is why a failed test carries no text.
type Unattributed int

// The reasons, of which a failure with text has none.
const (
	Attributed Unattributed = iota
	NothingSaid
	OnSubtests
	OverUnitBudget
)

// Failure is what a failed test's own failure said.
type Failure struct {
	// Text is the test's own failure, bounded; "" when Why says why not.
	Text string
	// Omitted is how many bytes the bound cut out of Text.
	Omitted int
	Why     Unattributed
	// CutOff says the test was still running when its unit ended.
	CutOff bool
}

// escapes are a terminal's color and cursor sequences.
var escapes = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)

// budget is what a unit's failed tests may still carry.
type budget struct{ used int }

// failure is the Failure of a test whose own failure reads LINES, charged to
// the unit's budget.
func (b *budget) failure(lines []string, cutOff bool) *Failure {
	text := escapes.ReplaceAllString(strings.Join(lines, "\n"), "")
	text = strings.Trim(strings.ToValidUTF8(text, "�"), "\n")
	if strings.TrimSpace(text) == "" {
		return &Failure{Why: NothingSaid, CutOff: cutOff}
	}
	text, omitted := Bound(text)
	if b.used+len(text) > UnitTextBytes {
		return &Failure{Why: OverUnitBudget, CutOff: cutOff}
	}
	b.used += len(text)
	return &Failure{Text: text, Omitted: omitted, CutOff: cutOff}
}

// cutMark is the line standing for what Bound left out.
const cutMark = "[... %d bytes cut ...]"

// Bound holds TEXT to TextBytes, cutting from its middle (a framework states
// an assertion first and ERT its condition last), and answers how many bytes
// it left out.
func Bound(text string) (string, int) {
	if len(text) <= TextBytes {
		return text, 0
	}
	room := TextBytes - len(cutMark) - 20
	head, tail := room*2/3, len(text)-room/3
	for head > 0 && !utf8.RuneStart(text[head]) {
		head--
	}
	for tail < len(text) && !utf8.RuneStart(text[tail]) {
		tail++
	}
	// At a line's edge where one is near.
	if i := strings.LastIndexByte(text[:head], '\n'); i > head/2 {
		head = i
	}
	if i := strings.IndexByte(text[tail:], '\n'); i >= 0 && i < (len(text)-tail)/2 {
		tail += i + 1
	}
	omitted := tail - head
	return text[:head] + "\n" + fmt.Sprintf(cutMark, omitted) + "\n" + text[tail:], omitted
}
