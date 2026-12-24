package server

import (
	"fmt"
	"net/http"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	"zettel/daemon/internal/dlog"
)

// ONE CLIENT CARRIES EVERY RPC. connect's client is generic over its messages,
// so a client per rpc made the compiler write connect's whole client stack for
// each of the daemon's rpcs into this package, compiled again on every branch
// that changed anything under it. Measured 2026-12-23, without debug
// information: 89 MB and 9.1 CPU-seconds a compile with a client per rpc, 41
// and 5.7 with one. A carried message is any rpc's, so there is one
// instantiation.

// carriedMsg is a message of any rpc, as the forwarding client sends and receives
// it. It never leaves the server package's forwarding: the typed request and
// response are made and read at its edges.
type carriedMsg struct {
	message proto.Message
}

// carriedCodec encodes the message a carriedMsg holds exactly as connect encodes a
// proto message itself: the same codec name, so the same content type, and the
// same bytes, unknown fields included.
type carriedCodec struct{}

func (carriedCodec) Name() string { return "proto" }

func (c carriedCodec) Marshal(message any) ([]byte, error) { return c.MarshalAppend(nil, message) }

// MarshalAppend is the call connect prefers, which encodes into its own pooled
// buffer.
func (carriedCodec) MarshalAppend(dst []byte, message any) ([]byte, error) {
	m, err := carriedMessage(message)
	if err != nil {
		return nil, err
	}
	return proto.MarshalOptions{}.MarshalAppend(dst, m)
}

func (carriedCodec) Unmarshal(data []byte, message any) error {
	m, err := carriedMessage(message)
	if err != nil {
		return err
	}
	if err := proto.Unmarshal(data, m); err != nil {
		return fmt.Errorf("unmarshal into %T: %w", m, err)
	}
	return nil
}

// carriedMessage is the message inside what connect hands the codec. Anything
// else, a carriedMsg with no message included, is refused: encoded as it stands,
// it would reach the other daemon as an empty message.
func carriedMessage(message any) (proto.Message, error) {
	c, ok := message.(*carriedMsg)
	if !ok {
		return nil, fmt.Errorf("server: the forwarding client was handed %T, not a carried message", message)
	}
	if c.message == nil {
		return nil, fmt.Errorf("server: the forwarding client was handed a carried message with nothing in it")
	}
	return c.message, nil
}

// messageOf is MSG as the proto message every rpc's messages are.
func messageOf[M any](msg *M) (proto.Message, error) {
	m, ok := any(msg).(proto.Message)
	if !ok {
		return nil, fmt.Errorf("server: an rpc's message %T is not a protobuf message", msg)
	}
	return m, nil
}

// freshMessages makes an empty M at each call, to receive into.
func freshMessages[M any]() (func() proto.Message, error) {
	m, err := messageOf(new(M))
	if err != nil {
		return nil, err
	}
	kind := m.ProtoReflect().Type()
	return func() proto.Message { return kind.New().Interface() }, nil
}

// carriedAs is the M a carried message received into one of freshMessages[M]
// holds.
func carriedAs[M any](c *carriedMsg) (*M, error) {
	m, ok := any(c.message).(*M)
	if !ok {
		return nil, fmt.Errorf("server: a call carried to receive %T answered %T", new(M), c.message)
	}
	return m, nil
}

// carryRequest is REQ for the forwarding client, its headers shared with REQ.
func carryRequest[Req any](req *connect.Request[Req]) (*connect.Request[carriedMsg], error) {
	m, err := messageOf(req.Msg)
	if err != nil {
		return nil, err
	}
	out := connect.NewRequest(&carriedMsg{message: m})
	shareHeader(out.Header(), req.Header())
	return out, nil
}

// uncarryResponse is RESP as the rpc's own response, headers and trailers with
// it.
func uncarryResponse[Resp any](resp *connect.Response[carriedMsg]) (*connect.Response[Resp], error) {
	m, err := carriedAs[Resp](resp.Msg)
	if err != nil {
		return nil, err
	}
	out := connect.NewResponse(m)
	shareHeader(out.Header(), resp.Header())
	shareHeader(out.Trailer(), resp.Trailer())
	return out, nil
}

// miscarried answers a call whose message is of the wrong type, CAUSE saying
// which: a defect of this daemon, recorded here because a stream's callers
// record its errors as their target's.
func (s *server) miscarried(rpc, target string, cause error) error {
	s.log.Error("daemon.server.forward", "a call carried to another daemon held a message of the wrong type; it is failed", dlog.Context{
		"rpc": rpc, "target": target, "cause": cause.Error(), "invariant_violation": "a carried call sends its rpc's request and receives its rpc's response",
	})
	return connect.NewError(connect.CodeInternal, cause)
}

// shareHeader puts FROM's values into TO, which holds none yet.
func shareHeader(to, from http.Header) {
	for name, values := range from {
		to[name] = values
	}
}

// carrier is the client that carries calls of PROCEDURE to the daemon at
// TARGET, receiving each answer into a new message FRESH makes.
func (s *server) carrier(target, procedure string, fresh func() proto.Message) *connect.Client[carriedMsg, carriedMsg] {
	return connect.NewClient[carriedMsg, carriedMsg](s.deps.Forward, "http://"+target+procedure,
		connect.WithCodec(carriedCodec{}),
		connect.WithResponseInitializer(func(_ connect.Spec, message any) error {
			c, ok := message.(*carriedMsg)
			if !ok {
				return fmt.Errorf("server: the forwarding client receives into %T, not a carried message", message)
			}
			c.message = fresh()
			return nil
		}))
}
