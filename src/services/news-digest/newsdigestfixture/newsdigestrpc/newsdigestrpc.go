// Package newsdigestrpc re-exports what the daemon's tests take from the service's
// newsdigestrpc package. Only tests import it.
package newsdigestrpc

import src "zettel/services/news-digest/internal/newsdigestrpc"

type (
	Digest = src.Digest
	Server = src.Server
)

var (
	NewServer = src.NewServer
)
