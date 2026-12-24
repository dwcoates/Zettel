package scripttest

import (
	"context"
	"os/exec"
	"testing"
)

func TestReportsRunsReachedOnceTheScriptGetsThere(t *testing.T) {
	// Arrange
	reached := make(chan struct{})
	script := Reports(t, func() { close(reached) })

	// Act
	out, err := exec.Command("/bin/sh", "-c", script).CombinedOutput()

	// Assert
	if err != nil {
		t.Fatalf("the script = %v: %s", err, out)
	}
	<-reached
}

func TestReportsNeverRunsReachedForAScriptThatNeverGotThere(t *testing.T) {
	// Arrange
	ran := false

	// Act: the subtest's end waits for the goroutine that would run it.
	t.Run("a script that never runs", func(t *testing.T) { Reports(t, func() { ran = true }) })

	// Assert
	if ran {
		t.Fatal("reached ran, want it left alone")
	}
}

func TestHangsRunsUntilItIsKilled(t *testing.T) {
	// Arrange: the script is killed once it says it hangs.
	ctx, kill := context.WithCancel(context.Background())
	defer kill()

	// Act
	err := exec.CommandContext(ctx, "/bin/sh", "-c", Hangs(t, kill)).Run()

	// Assert
	if err == nil || ctx.Err() == nil {
		t.Fatalf("the script = %v, killed %v; want it to hang until it is killed", err, ctx.Err())
	}
}

func TestHeldWaitsUntilReleased(t *testing.T) {
	// Arrange
	wait, release := Held(t)
	atTheWait := make(chan struct{})
	cmd := exec.Command("/bin/sh", "-c", Reports(t, func() { close(atTheWait) })+"; "+wait+"; echo released")

	// Act
	ended := make(chan string, 1)
	go func() {
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Errorf("the script = %v: %s", err, out)
		}
		ended <- string(out)
	}()
	<-atTheWait
	select {
	case out := <-ended:
		t.Fatalf("the script ended with %q before its release", out)
	default:
	}
	release()

	// Assert
	if out := <-ended; out != "released\n" {
		t.Fatalf("the script said %q, want it to go on once released", out)
	}
}
