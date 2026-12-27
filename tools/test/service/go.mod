module zettel/testservice

go 1.24.0

require (
	connectrpc.com/connect v1.17.0
	golang.org/x/net v0.43.0
	zettel/logging v0.0.0
	zettel/proto v0.0.0
)

require (
	golang.org/x/sys v0.37.0 // indirect
	golang.org/x/text v0.28.0 // indirect
	google.golang.org/protobuf v1.36.11 // indirect
	zettel/protohelpers v0.0.0 // indirect
)

replace zettel/logging => ../../../src/logging/go

replace zettel/proto => ../../../src/proto/gen/go

replace zettel/protohelpers => ../../../src/proto/helpers/go
