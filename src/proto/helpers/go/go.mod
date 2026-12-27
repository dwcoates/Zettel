module zettel/protohelpers

go 1.24.0

require zettel/proto v0.0.0

require (
	connectrpc.com/connect v1.17.0
	google.golang.org/protobuf v1.36.11
)

replace zettel/proto => ../../gen/go
