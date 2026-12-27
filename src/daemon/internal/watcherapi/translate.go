package watcherapi

import (
	"fmt"

	"google.golang.org/protobuf/proto"
)

// Translate answers FROM, a watcher.v1 message, as its core mirror TO, by
// their shared wire form. A message that does not unmarshal as its mirror is
// a mirror that diverged, which internal/watcherpass's parity test exists to
// catch first: it panics.
func Translate[T proto.Message](from proto.Message, to T) T {
	wire, err := proto.Marshal(from)
	if err != nil {
		panic(fmt.Sprintf("watcherapi: marshal %s: %v", from.ProtoReflect().Descriptor().FullName(), err))
	}
	if err := proto.Unmarshal(wire, to); err != nil {
		panic(fmt.Sprintf("watcherapi: %s does not read as its mirror %s: %v", from.ProtoReflect().Descriptor().FullName(), to.ProtoReflect().Descriptor().FullName(), err))
	}
	return to
}
