package loginrpc

import (
	"context"
	"net/http"
	"path/filepath"
	"testing"

	"connectrpc.com/connect"

	loginv1 "zettel/proto/login/v1"
	"zettel/proto/login/v1/loginv1connect"

	"zettel/services/login/loginfixture/loginfake"
	"zettel/shared/dlog"
	"zettel/shared/h2cclient"
	"zettel/shared/heldlistenertest"
	"zettel/shared/tempdirs/tempdirstest"
)

// served starts a Server over manager on a held unix socket and answers a raw
// client of it.
func served(t *testing.T, manager *loginfake.Manager, log dlog.Logger) loginv1connect.LoginClient {
	t.Helper()
	held := heldlistenertest.Listen(t, filepath.Join(tempdirstest.ShortDir(t, "lr"), "l.sock"))
	srv := NewServer(manager, NewFlows(), log)
	held.Serve(srv.Serve)
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })
	transport := h2cclient.UnixTransport(held.Addr().String(), nil)
	t.Cleanup(transport.CloseIdleConnections)
	return loginv1connect.NewLoginClient(&http.Client{Transport: transport}, "http://login.uds")
}

func TestServerRefusesARequestNamingNoAccountRootAndRecordsIt(t *testing.T) {
	// Arrange.
	manager := &loginfake.Manager{}
	log := dlog.NewTestLogger()
	rpc := served(t, manager, log)

	// Act.
	_, err := rpc.Open(context.Background(), connect.NewRequest(&loginv1.OpenRequest{}))

	// Assert.
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("Open(\"\") = %v, want InvalidArgument", err)
	}
	if len(manager.Opened()) != 0 {
		t.Fatalf("the manager opened %v, want nothing", manager.Opened())
	}
	if got := dlog.FilterRecords(log.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: opOpen}); len(got) != 1 {
		t.Fatalf("ERROR %s records = %+v, want the one refusal", opOpen, got)
	}
}

func TestServerSendInputRefusesARequestCarryingNoInputAndRecordsIt(t *testing.T) {
	// Arrange.
	log := dlog.NewTestLogger()
	rpc := served(t, &loginfake.Manager{}, log)

	// Act.
	_, err := rpc.SendInput(context.Background(), connect.NewRequest(&loginv1.SendInputRequest{ConfigDir: "/roots/a"}))

	// Assert.
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("SendInput() = %v, want InvalidArgument", err)
	}
	if got := dlog.FilterRecords(log.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: opSendInput}); len(got) != 1 {
		t.Fatalf("ERROR %s records = %+v, want the one refusal", opSendInput, got)
	}
}
