package workspace

import (
	"context"
	"errors"
	"io"
	"testing"

	conversationv1 "zettel/proto/conversation/v1"
	shimv1 "zettel/proto/shim/v1"

	"zettel/daemon/internal/shimclient"
)

func TestWatchSessionUpdatesHandsOverEachUpdate(t *testing.T) {
	// Arrange.
	client := &fakeClient{}
	got := make(chan *conversationv1.SessionUpdate, 1)
	stop, err := watchSessionUpdates(context.Background(), client, func(u *conversationv1.SessionUpdate) { got <- u }, func(error) {})
	if err != nil {
		t.Fatalf("arrange: %v", err)
	}
	defer stop()

	// Act: a re-announcement is no update, and is passed over.
	client.sessionStream <- &shimv1.WatchSessionResponse{Frame: &shimv1.WatchSessionResponse_SessionStarted{SessionStarted: &conversationv1.SessionStarted{}}}
	client.sessionStream <- summarizerRunningFrame("summary-1")

	// Assert.
	if u := <-got; u.GetSummarizerRunning() == nil {
		t.Fatalf("handed over %v first, want the one update", u)
	}
}

func TestWatchSessionUpdatesSaysOnlyAnEndItDidNotAskFor(t *testing.T) {
	tests := []struct {
		name string
		end  func(stop func(), stream *fakeSessionStream)
		want error
	}{
		{name: "a stream that ended by itself", end: func(_ func(), stream *fakeSessionStream) { stream.Close() }, want: io.EOF},
		{name: "a watch that was stopped", end: func(stop func(), _ *fakeSessionStream) { stop() }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			client := &streamKeepingClient{fakeClient: &fakeClient{}}
			ended := make(chan error, 1)
			stop, err := watchSessionUpdates(context.Background(), client, func(*conversationv1.SessionUpdate) {}, func(err error) { ended <- err })
			if err != nil {
				t.Fatalf("arrange: %v", err)
			}

			// Act.
			tt.end(stop, client.stream)
			var got error
			if tt.want != nil {
				got = <-ended
			}
			stop()

			// Assert: the join means nothing more can be said.
			if !errors.Is(got, tt.want) || len(ended) != 0 {
				t.Fatalf("ended with %v and %d more, want %v alone", got, len(ended), tt.want)
			}
		})
	}
}

func TestWatchSessionUpdatesAnswersAWatchThatDoesNotOpen(t *testing.T) {
	// Arrange.
	refused := errors.New("refused")

	// Act.
	stop, err := watchSessionUpdates(context.Background(), &fakeClient{watchSessionErr: refused}, nil, nil)

	// Assert.
	if !errors.Is(err, refused) || stop != nil {
		t.Fatalf("watchSessionUpdates = %v (a stop: %v), want the refusal and nothing to stop", err, stop != nil)
	}
}

// streamKeepingClient keeps the stream it opened, for a test to end.
type streamKeepingClient struct {
	*fakeClient
	stream *fakeSessionStream
}

func (c *streamKeepingClient) WatchSession(ctx context.Context) (shimclient.Stream[*shimv1.WatchSessionResponse], error) {
	stream, err := c.fakeClient.WatchSession(ctx)
	if err != nil {
		return nil, err
	}
	c.stream = stream.(*fakeSessionStream)
	return stream, nil
}

// summarizerRunningFrame is the shim saying the process of the summary
// SUMMARYID is up.
func summarizerRunningFrame(summaryID string) *shimv1.WatchSessionResponse {
	return &shimv1.WatchSessionResponse{Frame: &shimv1.WatchSessionResponse_Update{Update: &conversationv1.SessionUpdate{
		Update: &conversationv1.SessionUpdate_SummarizerRunning{SummarizerRunning: &conversationv1.SessionSummarizerRunning{SummaryId: summaryID}},
	}}}
}
