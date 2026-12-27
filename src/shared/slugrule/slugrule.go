// Package slugrule holds the limits of a workspace name's slug: the one place
// the daemon's naming call, its validator and the names the daemon mints
// itself (the repository lead's children) read them from. The rule's
// wording is harness/prompts/workspace-name-rule.md, which every brief that asks an
// agent for a workspace name splices in.
package slugrule

import (
	"regexp"
	"strings"
)

const (
	// WordLimit is the "4 words max" the naming rule states. Raised from
	// three (owner ruling, 2026-10-11).
	WordLimit = 4
	// MaxLen bounds the slug's length in characters.
	MaxLen = 40
)

// shape is a slug's: hyphen-separated lowercase alphanumeric words, with no
// leading or trailing hyphen, no slash and no path component.
var shape = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// Shaped reports whether SLUG has the shape, whatever its word count or
// length.
func Shaped(slug string) bool { return shape.MatchString(slug) }

// From answers TEXT in the shape: its runs of ASCII letters and digits,
// lowercased and joined by hyphens. It is empty when TEXT has none, and two
// texts can answer one slug, so a caller that needs a name of its own per text
// adds what tells them apart. It is for names the daemon's services mint; a
// name a person or a model gave is validated, never repaired.
func From(text string) string {
	return strings.ToLower(strings.Join(words(text), "-"))
}

// WordCount counts the words in a naming answer: its runs of ASCII letters
// and digits.
func WordCount(answer string) int {
	return len(words(answer))
}

// Fits reports whether SLUG is within both limits.
func Fits(slug string) bool {
	return WordCount(slug) <= WordLimit && len(slug) <= MaxLen
}

// words are TEXT's runs of ASCII letters and digits.
func words(text string) []string {
	return strings.FieldsFunc(text, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9')
	})
}
