// Package outputtext reads the parts of a command's captured output that a
// record or a reader-facing line quotes: its last line, its last lines, and its
// last bytes.
//
// ONE PLACE for them, because every caller that runs a command and reports
// its failure needs one of these cuts, and two spellings of "the last
// line" disagree at the edges (a trailing blank line, an empty output).
package outputtext

import "strings"

// LastLine answers text's last non-blank line, trimmed, or "" when text has
// none.
func LastLine(text string) string {
	lines := strings.Split(text, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if line := strings.TrimSpace(lines[i]); line != "" {
			return line
		}
	}
	return ""
}

// TailLines answers text's last n lines, with its trailing newlines dropped.
func TailLines(text string, n int) string {
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// End answers text's last n bytes, all of it when it has no more: the cut for
// output that is not lines, such as git's NUL-separated answers.
func End(text string, n int) string {
	return text[max(0, len(text)-n):]
}
