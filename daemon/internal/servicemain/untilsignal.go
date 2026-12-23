package servicemain

import (
	"context"
	"errors"
	"os"
)

// ErrStopped is UntilSignal's answer when a termination signal ended the wait.
var ErrStopped = errors.New("servicemain: stopped by a signal before the service began")

// UntilSignal runs WAIT, a wait a service makes before it serves (Serve reads
// SIGC itself), and ends its context when a signal lands on SIGC, answering
// ErrStopped then and WAIT's own error otherwise.
//
// NO SIGNAL IS LOST. SIGC is Serve's again only once nothing here can take
// from it, so a signal that lands as WAIT ends is either answered as ErrStopped
// or still there for Serve.
func UntilSignal(ctx context.Context, sigc <-chan os.Signal, wait func(context.Context) error) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	waited, listened := make(chan struct{}), make(chan struct{})
	// inflight: joined: the function that starts it waits for it.
	go func() {
		defer close(listened)
		select {
		case <-sigc:
			cancel(ErrStopped)
		case <-waited:
		}
	}()
	err := wait(ctx)
	close(waited)
	<-listened
	if errors.Is(context.Cause(ctx), ErrStopped) {
		return ErrStopped
	}
	return err
}
