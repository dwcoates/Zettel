package wsm

import (
	"fmt"
	"strings"
)

// placeholders spells N bound parameters of an SQL list, an IN or a VALUES:
// "?, ?, ?". Every list whose length is not written in its statement is
// spelled here, an IN list through inList.
// AN EMPTY LIST IS THE CALLER'S BUG, not an empty string: `IN ()` matches no
// row in silence, so a caller answers for its own empty set before it asks.
func placeholders(n int) string {
	if n < 1 {
		panic(fmt.Sprintf("wsm: an SQL list of %d parameters", n))
	}
	return strings.TrimSuffix(strings.Repeat("?, ", n), ", ")
}
