package server

import (
	"connectrpc.com/connect"
	"google.golang.org/protobuf/reflect/protoreflect"

	"zettel/daemon/internal/dlog"
	"zettel/protohelpers/carry"
)

// ONE CLIENT CARRIES EVERY FORWARDED RPC (zettel/protohelpers/carry, which says
// what a client per rpc costs to compile). Measured 2026-12-23 for this
// package, without debug information: 89 MB and 9.1 CPU-seconds a compile with
// a client per rpc, 41 and 5.7 with one.

// miscarried answers a call whose message is of the wrong type, CAUSE saying
// which: a defect of this daemon, recorded here because a stream's callers
// record its errors as their target's.
func (s *server) miscarried(rpc, target string, cause error) error {
	s.log.Error("daemon.server.forward", "a call carried to another daemon held a message of the wrong type; it is failed", dlog.Context{
		"rpc": rpc, "target": target, "cause": cause.Error(), "invariant_violation": "a carried call sends its rpc's request and receives its rpc's response",
	})
	return connect.NewError(connect.CodeInternal, cause)
}

// carrier is the client that carries calls of PROCEDURE to the daemon at
// TARGET, receiving each answer into a new message of KIND.
func (s *server) carrier(target, procedure string, kind protoreflect.MessageType) *connect.Client[carry.Message, carry.Message] {
	return carry.NewCarrier(s.deps.Forward, "http://"+target+procedure, kind)
}
