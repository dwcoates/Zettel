package vitestmeasure

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// matcher answers whether the globs of a flag name a package-relative path:
// matched by one, and by no "!" one.
type matcher struct {
	include, exclude []*regexp.Regexp
	// named are the globs of include, as they were given.
	named []string
}

func newMatcher(flag string, globs []string) (*matcher, error) {
	m := &matcher{}
	for _, g := range globs {
		neg := strings.HasPrefix(g, "!")
		re, err := globRegexp(strings.TrimPrefix(g, "!"))
		if err != nil {
			return nil, fmt.Errorf("vitestmeasure: the %s glob %q: %w", flag, g, err)
		}
		if neg {
			m.exclude = append(m.exclude, re)
		} else {
			m.include, m.named = append(m.include, re), append(m.named, g)
		}
	}
	if len(m.include) == 0 {
		return nil, fmt.Errorf("vitestmeasure: the %s globs %v include nothing", flag, globs)
	}
	return m, nil
}

// idle is the first glob none of the paths match, "" where each has one.
func (m *matcher) idle(paths []string) string {
	for i, re := range m.include {
		if !slices.ContainsFunc(paths, re.MatchString) {
			return m.named[i]
		}
	}
	return ""
}

func (m *matcher) match(rel string) bool {
	in := false
	for _, re := range m.include {
		in = in || re.MatchString(rel)
	}
	for _, re := range m.exclude {
		if re.MatchString(rel) {
			return false
		}
	}
	return in
}

// globRegexp compiles a glob: "**" any run of directories, "*" and
// "?" within one path segment.
func globRegexp(glob string) (*regexp.Regexp, error) {
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(glob); i++ {
		switch c := glob[i]; {
		case strings.HasPrefix(glob[i:], "**/"):
			b.WriteString("(?:.*/)?")
			i += 2
		case strings.HasPrefix(glob[i:], "**"):
			b.WriteString(".*")
			i++
		case c == '*':
			b.WriteString("[^/]*")
		case c == '?':
			b.WriteString("[^/]")
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	b.WriteString("$")
	return regexp.Compile(b.String())
}
