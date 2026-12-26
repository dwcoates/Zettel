package harness

import (
	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"
)

// fataler is the slice of *testing.T RequireRPCSuccess reports through, so
// its own failure arms can be tested without failing the test that tests them.
type fataler interface {
	Helper()
	Fatalf(format string, args ...any)
}

// RequireRPCAnswered fails the test when an rpc did not answer at all, and is
// the ONE step every assertion on an rpc's answer takes before it reads
// resp.Msg.
//
// A failed rpc answers a NIL response. The hand-rolled
// `if err != nil || resp.Msg... { t.Fatalf(..., resp.Msg, err) }` formatted
// resp.Msg into its own failure line, so a failed rpc PANICKED instead of
// failing, which killed the whole package run and with it every sibling
// test's verdict and the failing test's preserved logs.
func RequireRPCAnswered[T any](t fataler, label string, resp *connect.Response[T], err error) bool {
	t.Helper()
	if err != nil {
		t.Fatalf("%s = error %v, want an answer", label, err)
		return false
	}
	return true
}

// RequireRPCSuccess fails the test unless an rpc SUCCEEDED, and answers its
// message: it answered (RequireRPCAnswered), and the response's `error` arm is
// unset.
func RequireRPCSuccess[T any, PT interface {
	*T
	proto.Message
}](t fataler, label string, resp *connect.Response[T], err error) *T {
	t.Helper()
	if !RequireRPCAnswered(t, label, resp, err) {
		return nil
	}
	msg := PT(resp.Msg).ProtoReflect()
	if field := msg.Descriptor().Fields().ByName("error"); field != nil && msg.Has(field) {
		t.Fatalf("%s = %v, want a success", label, resp.Msg)
		return nil
	}
	return resp.Msg
}
