package h2cclienttest

import (
	"context"
	"errors"
	"net"
	"net/http"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"zettel/daemon/internal/h2cserver"
	"zettel/daemon/internal/tempdirs/tempdirstest"
)

func TestRefusedDialsRefusesTheFirstDialsThenConnects(t *testing.T) {
	// Arrange
	socket := filepath.Join(tempdirstest.ShortDir(t, "hct"), "s.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	srv := h2cserver.New(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }), time.Second, nil)
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })
	client, closeIdle := RefusedDials(socket, 1, syscall.ENFILE)
	t.Cleanup(closeIdle)

	// Act
	_, refused := client.Get("http://x/")
	resp, err := client.Get("http://x/")

	// Assert
	if !errors.Is(refused, syscall.ENFILE) {
		t.Fatalf("first request = %v, want ENFILE", refused)
	}
	if err != nil {
		t.Fatalf("second request = %v, want a connection", err)
	}
	_ = resp.Body.Close()
}
