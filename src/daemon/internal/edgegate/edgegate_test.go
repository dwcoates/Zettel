package edgegate

import "testing"

func TestSettleReturnsWithNothingUnderWay(t *testing.T) {
	// Arrange
	var g Gate
	g.Telling()()

	// Act and assert: it returns.
	g.Settle()
}

func TestSettleWaitsForAChangeUnderWay(t *testing.T) {
	// Arrange
	var g Gate
	reported := false
	told := g.Telling()
	settled := make(chan bool)

	// Act: the change is reported only after the wait was asked for.
	go func() {
		g.Settle()
		settled <- reported
	}()
	reported = true
	told()

	// Assert: a Settle that did not wait would also be a data race on reported.
	if !<-settled {
		t.Fatal("Settle returned before the change under way was reported")
	}
}

func TestChangesAreToldSideBySide(t *testing.T) {
	// Arrange
	var g Gate
	first := g.Telling()

	// Act and assert: a second change does not wait for the first.
	second := g.Telling()
	second()
	first()
	g.Settle()
}
