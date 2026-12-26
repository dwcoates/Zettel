// Package transportcut answers whether a Connect call's or stream's failure
// was the link to its peer breaking under it, rather than anything the peer
// answered. It is the one judgement every client of a peer that can die
// (a shim, an incumbent daemon) reads a dead peer from. It also renders what
// the peer did answer, without the transport's framing (Detail).
package transportcut

import (
	"errors"
	"io"

	"connectrpc.com/connect"
)

// Is answers whether err is the link breaking under a call rather than
// anything the peer answered: `unavailable`; a streamed response the peer
// cut partway through an envelope, which connect reports as invalid_argument
// "protocol error: incomplete envelope" wrapping io.ErrUnexpectedEOF; or a
// unary response cut partway through its body, which connect reports as
// unknown "read message" wrapping the same.
//
// AN ANSWER THE PEER SENT CAN NEVER WRAP io.ErrUnexpectedEOF: a refusal that
// crossed the wire is rebuilt on this side from its code and message alone,
// so only this side's own read of a cut stream carries the cause.
// MEASURED, merge gate 2026-10-15:
// TestAShimThatDiesAgainBeforeAnyTurnEndsIsLeftDownUntilTheNextPrompt caught
// `daemon.shimclient.watch_agent` ERROR "shim stream refused {error=
// invalid_argument: protocol error: incomplete envelope: unexpected EOF}" for
// the shim it had SIGKILLed. MEASURED, merge gate 2026-10-16:
// the handover of a workspace whose shim had just died caught
// `daemon.shimclient.gather_title_digest` ERROR "shim call failed {error=
// unknown: read message: unexpected EOF}" for a shim dying under the call.
func Is(err error) bool {
	switch connect.CodeOf(err) {
	case connect.CodeUnavailable:
		return true
	case connect.CodeInvalidArgument, connect.CodeUnknown:
		return EndedEarly(err)
	}
	return false
}

// EndedEarly answers whether err carries this side's own read of a stream
// that ended before it was whole. It is narrower than Is, for a client that
// tells a connection ended mid-call from the other causes of `unavailable`: a
// peer that is not up, a dial that timed out, or an answer the peer gave.
func EndedEarly(err error) bool { return errors.Is(err, io.ErrUnexpectedEOF) }

// Detail renders a failed call's own words, without the transport's framing. A
// Connect error's Error() prefixes its code ("internal: ..."), and the code is
// the transport's business: a refusal relayed to a client carries what the PEER
// said, so the caller reads the peer's account and not ours.
func Detail(err error) string {
	if err == nil {
		return ""
	}
	var cerr *connect.Error
	if errors.As(err, &cerr) {
		return cerr.Message()
	}
	return err.Error()
}
