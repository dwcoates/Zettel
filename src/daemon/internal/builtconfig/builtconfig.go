// Package builtconfig is the repository's own deploy config,
// `.zettel/lifecycle.yaml`, as the build that made this binary read it.
//
// THE CONFIG TRAVELS INSIDE THE DAEMON BINARY, so a daemon and the config it
// acts on cannot disagree: the deploy that installs the one installs the
// other, a daemon handing over keeps its own until it exits, and a rollback
// brings both back. A copy beside the binary was neither: the deploy never
// installed it, and installing it would have put a config the daemon still
// serving may not understand under that daemon.
//
// tools/build/build-frontend.sh is what puts it there. It builds with the tag
// `zettel_built_config` and hands the go command an overlay that answers this
// package's lifecycle.yaml with the checkout's own `.zettel/lifecycle.yaml`, so
// the file is embedded with no copy of it ever written into the source tree. The compiled package,
// and so the binary's build ID, is a function of the config's bytes and never
// of the overlay's path. A build with the tag and no overlay does not compile:
// a binary can never claim a config it lacks.
//
// The package imports nothing, so a harness can build it by itself.
package builtconfig

// Lifecycle answers the config this binary carries, as its file's bytes, and
// false for a binary built without one (a test harness's or a hand-run `go
// build`, or a repository that has no config).
func Lifecycle() (config []byte, carried bool) { return lifecycle, carriesLifecycle }
