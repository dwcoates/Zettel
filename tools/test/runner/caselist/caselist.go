// Package caselist reads the case lists `testrun redundancy` takes: a
// comma-separated flag and a -delete file. It is public because the daemon's
// command line (zettel test redundancy) reads the same lists into its
// request, and the two must read them alike.
package caselist

import (
	"fmt"
	"os"
	"strings"
)

// SplitList splits a comma-separated flag, dropping empty entries. An entry
// writes a comma of its own as `\,` and a backslash before a comma as `\\`, as
// JoinList does; any other backslash is itself.
func SplitList(s string) []string {
	var out []string
	var entry strings.Builder
	end := func() {
		if p := strings.TrimSpace(entry.String()); p != "" {
			out = append(out, p)
		}
		entry.Reset()
	}
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == ',':
			end()
		case s[i] == '\\' && i+1 < len(s) && (s[i+1] == ',' || s[i+1] == '\\'):
			i++
			entry.WriteByte(s[i])
		default:
			entry.WriteByte(s[i])
		}
	}
	end()
	return out
}

// escaper writes the two characters SplitList gives meaning to.
var escaper = strings.NewReplacer(`\`, `\\`, ",", `\,`)

// JoinList writes items as the flag SplitList reads them back from.
func JoinList(items []string) string {
	escaped := make([]string, len(items))
	for i, item := range items {
		escaped[i] = escaper.Replace(item)
	}
	return strings.Join(escaped, ",")
}

// ReadDeleteSet reads a -delete file: one case per line; blank lines and
// lines starting with # are skipped.
func ReadDeleteSet(path string) ([]string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read -delete %s: %w", path, err)
	}
	var out []string
	for _, l := range strings.Split(string(b), "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
			out = append(out, l)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("-delete %s names no case", path)
	}
	return out, nil
}
