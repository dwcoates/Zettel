package watchtest

import (
	"errors"
	"io"
	"testing"
)

// reader is a watcher's reader over STREAM: it hands every frame it reads to
// route, on its own goroutine, until the stream ends.
func reader(stream *Stream[string], route func(string)) (ended <-chan error) {
	out := make(chan error, 1)
	go func() {
		for {
			frame, err := stream.Recv()
			if err != nil {
				out <- err
				return
			}
			route(frame)
		}
	}()
	return out
}

func TestSendRoutedReturnsOnlyOnceTheFrameIsRouted(t *testing.T) {
	// Arrange: a reader held inside its routing of the frame.
	stream := NewStream[string]()
	routing, release := make(chan string), make(chan struct{})
	ended := reader(stream, func(frame string) { routing <- frame; <-release })
	sent := make(chan error, 1)

	// Act.
	go func() { sent <- stream.SendRouted("a") }()
	got := <-routing

	// Assert: received but still routing, the send has not returned.
	if got != "a" {
		t.Fatalf("the reader routed %q, want the sent frame", got)
	}
	select {
	case err := <-sent:
		t.Fatalf("SendRouted returned (%v) while the reader was still routing the frame", err)
	default:
	}
	close(release)
	if err := <-sent; err != nil {
		t.Fatalf("SendRouted = %v, want nil once the frame was routed", err)
	}
	stream.Close()
	if err := <-ended; !errors.Is(err, io.EOF) {
		t.Fatalf("the reader ended with %v, want io.EOF", err)
	}
}

func TestSendRoutedCountsAFrameThatClosesItsOwnStreamAsRouted(t *testing.T) {
	// Arrange: a reader whose routing closes the stream, as a reaping terminal's
	// does.
	stream := NewStream[string]()
	ended := reader(stream, func(string) { stream.Close() })

	// Act.
	err := stream.SendRouted("terminal")

	// Assert.
	if err != nil {
		t.Fatalf("SendRouted = %v, want nil: the frame was routed, and its stream ended after it", err)
	}
	if err := <-ended; !errors.Is(err, io.EOF) {
		t.Fatalf("the reader ended with %v, want io.EOF", err)
	}
}

func TestSendRoutedRefusesAStreamTheWatcherClosed(t *testing.T) {
	// Arrange.
	stream := NewStream[string]()
	stream.Close()

	// Act.
	err := stream.SendRouted("late")

	// Assert.
	if err == nil {
		t.Fatal("SendRouted = nil on a closed stream, want the send refused")
	}
}

func TestSendAndSendRoutedReachTheReaderInOrder(t *testing.T) {
	// Arrange.
	stream := NewStream[string]()
	var routed []string
	ended := reader(stream, func(frame string) { routed = append(routed, frame) })

	// Act.
	stream.Send(t, "a")
	err := stream.SendRouted("b")
	stream.Close()
	<-ended

	// Assert.
	if err != nil || len(routed) != 2 || routed[0] != "a" || routed[1] != "b" {
		t.Fatalf("routed %v with %v, want a then b", routed, err)
	}
}
