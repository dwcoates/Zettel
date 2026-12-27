// Package clocktest is the one clock a test drives by hand (Fake), so no test
// waits for time. A test whose code only reads an instant hands it a fixed one.
package clocktest

import "time"

// SameInstant reports whether two optional instants are the same: both nil,
// or both set and equal. It is THE ONE comparison of optional instants the
// tests use (TestOptionalInstantComparisonsHaveOneHome).
func SameInstant(a, b *time.Time) bool {
	return (a == nil) == (b == nil) && (a == nil || a.Equal(*b))
}
