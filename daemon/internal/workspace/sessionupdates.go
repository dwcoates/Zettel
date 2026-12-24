package workspace

import (
	"context"

	conversationv1 "zettel/proto/conversation/v1"

	"zettel/daemon/internal/inflight"
	"zettel/daemon/internal/shimclient"
)

// watchSessionUpdates opens a WatchSession on CLIENT for as long as one call to
// that shim runs, handing every session update to EACH on one goroutine. ENDED
// is told, on the same goroutine, when the stream ends before it was stopped.
//
// A FACT STATED DURING A CALL NEEDS ITS WATCH OPEN BEFORE THE CALL, so the
// caller opens this first and stops it once the call has answered. The returned
// func ends the watch and JOINS its reader: once it returns, neither EACH nor
// ENDED runs again.
func watchSessionUpdates(ctx context.Context, client shimclient.Client, each func(*conversationv1.SessionUpdate), ended func(error)) (func(), error) {
	watchCtx, cancel := context.WithCancel(ctx)
	stream, err := client.WatchSession(watchCtx)
	if err != nil {
		cancel()
		return nil, err
	}
	done := make(chan struct{})
	inflight.Standing(func() {
		defer close(done)
		for {
			frame, err := stream.Recv()
			if err != nil {
				// The ordinary end is the caller's own stop, which is not news.
				if watchCtx.Err() == nil {
					ended(err)
				}
				return
			}
			if update := frame.GetUpdate(); update != nil {
				each(update)
			}
		}
	})
	return func() {
		// BOTH, IN THIS ORDER. The cancel ends the request the stream was
		// opened under; the Close ends the stream from this side, which is
		// what unblocks a Recv that is already parked on a frame that will
		// never come. Either alone has left the reader goroutine parked.
		cancel()
		stream.Close()
		<-done
	}, nil
}
