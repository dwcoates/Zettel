// Package naming writes a list of names into a line a person reads.
package naming

import (
	"fmt"
	"strings"
)

// First names the first N of NAMES, in their order, and says how many more
// there are.
func First(n int, names []string) string {
	if len(names) <= n {
		return strings.Join(names, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(names[:n], ", "), len(names)-n)
}
