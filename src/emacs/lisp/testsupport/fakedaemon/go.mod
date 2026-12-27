module zettel/fakedaemon

go 1.24.0

require (
	connectrpc.com/connect v1.17.0
	golang.org/x/net v0.43.0
	google.golang.org/protobuf v1.36.11
	zettel/proto v0.0.0
)

require (
	golang.org/x/text v0.28.0 // indirect
	zettel/protohelpers v0.0.0 // indirect
)

replace zettel/proto => ../../../../../proto/gen/go

replace zettel/protohelpers => ../../../../../proto/helpers/go
