package transportcut

import (
	"errors"

	"connectrpc.com/connect"
)

// Detail renders a shim call failure's own words, without the transport's
// framing. A Connect error's Error() prefixes its code ("internal: ..."), and
// the code is the transport's business: a refusal relayed to a client carries
// what the SHIM said, so the caller reads the shim's account and not ours.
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
