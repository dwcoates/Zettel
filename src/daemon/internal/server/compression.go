package server

import "connectrpc.com/connect"

// withoutCompression leaves gzip, which Connect offers by default, out of a
// service's handler: no answer is compressed, and a request sent as gzip is
// refused.
//
// EVERY CLIENT OF THIS DAEMON IS ON THIS MACHINE: it listens on loopback
// alone (daemonaddr.LoopbackHost), where bytes cost nothing to carry and
// compressing them costs CPU on both ends. A client that names no encoding of
// its own still accepts gzip (connect-go's and fetch's defaults), so the
// daemon compressed answers nobody asked to have compressed. Measured
// 2026-12-24 on the live daemon: 4% of all it allocated, and 36 MB of its
// 347 MB of live heap, was gzip writers.
func withoutCompression() connect.HandlerOption {
	return connect.WithCompression("gzip", nil, nil)
}
