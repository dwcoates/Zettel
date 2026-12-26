package clock

import (
	"fmt"
	"os"
	"testing"
	"time"
)

// childMode asks a re-execution of this test binary to be a process under a
// census, which counts one callback and then ends as the mode says.
const childMode = "ZETTEL_CLOCK_TEST_CHILD"

const (
	// childExits leaves through os.Exit the moment its callback ran.
	childExits = "exits"
	// childHangs says its callback ran, and then never ends by itself.
	childHangs = "hangs"
)

func TestMain(m *testing.M) {
	mode := os.Getenv(childMode)
	if mode == "" {
		// The runner asks this binary for a census as it does every unit's. A
		// test here says itself whether it is under one (underCensus).
		recorder = nil
		os.Exit(m.Run())
	}
	ran := make(chan struct{})
	System{}.AfterFunc(time.Millisecond, func() { close(ran) })
	<-ran
	if mode == childExits {
		os.Exit(0)
	}
	fmt.Println("ran")
	select {}
}
