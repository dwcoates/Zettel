// Package carry calls any rpc through one instantiation of connect's client.
//
// connect.Client IS GENERIC OVER ITS MESSAGES, so a client per rpc makes the
// compiler write connect's whole client stack for each one: every streaming
// type it can answer with as well as the one call used. Measured 2026-12-24,
// without debug information: zettelv1connect, with 191 rpcs, compiled to 79 MB
// in 6.7 CPU-seconds, and to 38 MB in 3.8 with its unary clients carried. Every
// branch that changed a zettel.v1 message compiled it again.
//
// A Message holds any rpc's message and is itself the protobuf message it
// holds, so connect's own codecs encode and decode it as they do the message:
// the same bytes, the same content type, unknown fields included, in the
// binary and the JSON form alike.
//
// WHAT IS NOT AS WITH A CLIENT PER RPC, none of which a caller here relies on:
//   - The caller's own request learns nothing of its call: its Spec, Peer and
//     HTTPMethod stay empty, and it gains no header connect or an interceptor
//     adds.
//   - An interceptor's Any() is a *Message, not the rpc's own Go type, and an
//     answer it makes itself must hold one.
//   - A failure to decode a JSON answer names Message, not the message.
//
// The generated clients carry their unary calls (src/proto/scripts/
// carry-unary-clients.sh). Their server streams keep connect's client, whose
// stream type no other package can make.
package carry

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// ErrWrongMessage is a call whose message is not what its rpc sends or
// receives: a defect of the caller's code. A Client and Request find it before
// anything is sent.
var ErrWrongMessage = errors.New("carry: a message of the wrong type")

// Message is a message of any rpc. Request and a client's answers make them;
// As reads one. One made any other way holds nothing: sending it in binary is an
// error, and in JSON a panic.
type Message struct {
	of proto.Message
}

// ProtoReflect is the held message's, which makes a Message that message to
// everything that reads one: a codec, or an interceptor printing it.
func (m *Message) ProtoReflect() protoreflect.Message { return m.of.ProtoReflect() }

// String is the held message's text, for whatever prints a message with fmt.
func (m *Message) String() string { return fmt.Sprint(m.of) }

// binary is connect's own binary codec, but that it says which message an
// answer could not be decoded into, where connect's would name Message, and
// refuses a Message holding none. It is connect's protobuf codec for the whole
// call, so it is handed more than Messages: a gRPC status, for one.
type binary struct{}

func (binary) Name() string   { return "proto" }
func (binary) IsBinary() bool { return true }

func (c binary) Marshal(message any) ([]byte, error) { return c.MarshalAppend(nil, message) }

func (binary) MarshalAppend(dst []byte, message any) ([]byte, error) {
	return appended(proto.MarshalOptions{}, dst, message)
}

func (binary) MarshalStable(message any) ([]byte, error) {
	return appended(proto.MarshalOptions{Deterministic: true}, nil, message)
}

func appended(options proto.MarshalOptions, dst []byte, message any) ([]byte, error) {
	m, err := held(message)
	if err != nil {
		return nil, err
	}
	return options.MarshalAppend(dst, m)
}

func (binary) Unmarshal(data []byte, message any) error {
	m, err := held(message)
	if err != nil {
		return err
	}
	if err := proto.Unmarshal(data, m); err != nil {
		return fmt.Errorf("unmarshal into %T: %w", m, err)
	}
	return nil
}

// held is the protobuf message in what connect hands a codec.
func held(message any) (proto.Message, error) {
	carried, ok := message.(*Message)
	if !ok {
		return messageOf(message)
	}
	if carried.of == nil {
		return nil, fmt.Errorf("%w: a Message that holds nothing", ErrWrongMessage)
	}
	return carried.of, nil
}

// WHAT IS GENERIC BELOW IS COMPILED ONCE PER RPC, so it only names the rpc's
// types; whatever it does goes in a function that is not.

// messageOf is MSG, a pointer to one, as the protobuf message every rpc's
// messages are.
func messageOf(msg any) (proto.Message, error) {
	m, ok := msg.(proto.Message)
	if !ok {
		return nil, fmt.Errorf("%w: %T is not a protobuf message", ErrWrongMessage, msg)
	}
	return m, nil
}

// KindOf is the type of the message M.
func KindOf[M any]() (protoreflect.MessageType, error) { return kindOf(new(M)) }

func kindOf(msg any) (protoreflect.MessageType, error) {
	m, err := messageOf(msg)
	if err != nil {
		return nil, err
	}
	return m.ProtoReflect().Type(), nil
}

// As is the M that MSG, received by a carrier of KindOf[M], holds.
func As[M any](msg *Message) (*M, error) {
	m, ok := any(msg.of).(*M)
	if !ok {
		return nil, wrongAnswer(m, msg)
	}
	return m, nil
}

func wrongAnswer(want any, got *Message) error {
	return fmt.Errorf("%w: a call that receives %T was answered %T", ErrWrongMessage, want, got.of)
}

// Request is REQ for a carrier, with its headers.
func Request[Req any](req *connect.Request[Req]) (*connect.Request[Message], error) {
	return request(req.Msg, req.Header())
}

func request(msg any, header http.Header) (*connect.Request[Message], error) {
	m, err := messageOf(msg)
	if err != nil {
		return nil, err
	}
	out := connect.NewRequest(&Message{of: m})
	shareHeader(out.Header(), header)
	return out, nil
}

// shareHeader puts FROM's values into TO, which holds none yet.
func shareHeader(to, from http.Header) {
	for name, values := range from {
		to[name] = values
	}
}

// NewCarrier is the client of the one rpc at URL, receiving each answer into a
// new message of KIND. A response initializer among OPTIONS is replaced by the
// carrier's own.
func NewCarrier(client connect.HTTPClient, url string, kind protoreflect.MessageType, options ...connect.ClientOption) *connect.Client[Message, Message] {
	return connect.NewClient[Message, Message](client, url,
		connect.WithCodec(binary{}),
		connect.WithClientOptions(options...),
		connect.WithResponseInitializer(func(_ connect.Spec, message any) error {
			m, ok := message.(*Message)
			if !ok {
				return fmt.Errorf("%w: a carrier receives into %T", ErrWrongMessage, message)
			}
			m.of = kind.New().Interface()
			return nil
		}))
}

// Client is a unary rpc's client, a carrier under the rpc's own types.
type Client[Req, Resp any] struct {
	caller caller
}

// caller is a Client without its types.
type caller struct {
	carrier *connect.Client[Message, Message]
	// err is why no call can be made; carrier is nil then.
	err error
}

// NewClient is connect.NewClient for a unary rpc.
func NewClient[Req, Resp any](client connect.HTTPClient, url string, options ...connect.ClientOption) *Client[Req, Resp] {
	return &Client[Req, Resp]{caller: newCaller(client, url, new(Resp), options)}
}

// newCaller makes the caller of an rpc that answers messages of ANSWER's type.
func newCaller(client connect.HTTPClient, url string, answer any, options []connect.ClientOption) caller {
	kind, err := kindOf(answer)
	if err != nil {
		return caller{err: err}
	}
	return caller{carrier: NewCarrier(client, url, kind, options...)}
}

// CallUnary is connect.Client's: the rpc's answer, or its error as connect
// answers it.
func (c *Client[Req, Resp]) CallUnary(ctx context.Context, req *connect.Request[Req]) (*connect.Response[Resp], error) {
	resp, err := c.caller.call(ctx, req.Msg, req.Header())
	if err != nil {
		return nil, err
	}
	m, err := As[Resp](resp.Msg)
	if err != nil {
		return nil, err
	}
	out := connect.NewResponse(m)
	shareHeader(out.Header(), resp.Header())
	shareHeader(out.Trailer(), resp.Trailer())
	return out, nil
}

func (c caller) call(ctx context.Context, msg any, header http.Header) (*connect.Response[Message], error) {
	if c.err != nil {
		return nil, c.err
	}
	out, err := request(msg, header)
	if err != nil {
		return nil, err
	}
	return c.carrier.CallUnary(ctx, out)
}
