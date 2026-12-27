module zettel/testrun

go 1.24.0

require (
	golang.org/x/sys v0.37.0
	google.golang.org/protobuf v1.36.11
	zettel/logging v0.0.0-00010101000000-000000000000
	zettel/proto v0.0.0
)

replace zettel/logging => ../../../src/logging/go

replace zettel/proto => ../../../src/proto/gen/go

replace zettel/protohelpers => ../../../src/proto/helpers/go
