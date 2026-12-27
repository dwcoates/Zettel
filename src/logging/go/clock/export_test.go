package clock

import "testing"

// SitesUnderCensus runs the test under a census, for the tests outside this
// package, which are the ones whose own functions are sites. It answers the
// site of each wait as it is counted.
func SitesUnderCensus(t *testing.T) <-chan string { return underCensus(t).sites }
