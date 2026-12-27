module zettel/daemon/reposcans

go 1.24.0

require (
	go.yaml.in/yaml/v3 v3.0.4
	google.golang.org/protobuf v1.36.11
	zettel/daemon v0.0.0
	zettel/logging v0.0.0-00010101000000-000000000000
	zettel/proto v0.0.0
	zettel/shared v0.0.0
	zettel/testrun v0.0.0
)

require (
	connectrpc.com/connect v1.17.0 // indirect
	github.com/dustin/go-humanize v1.0.1 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/mattn/go-isatty v0.0.20 // indirect
	github.com/mattn/go-pointer v0.0.1 // indirect
	github.com/ncruces/go-strftime v1.0.0 // indirect
	github.com/remyoudompheng/bigfft v0.0.0-20230129092748-24d4a6f8daec // indirect
	github.com/stretchr/testify v1.11.1 // indirect
	github.com/tree-sitter/go-tree-sitter v0.25.0 // indirect
	golang.org/x/exp v0.0.0-20251023183803-a4bb9ffd2546 // indirect
	golang.org/x/sync v0.17.0 // indirect
	golang.org/x/sys v0.37.0 // indirect
	modernc.org/libc v1.67.6 // indirect
	modernc.org/mathutil v1.7.1 // indirect
	modernc.org/memory v1.12.1 // indirect
	modernc.org/sqlite v1.46.1 // indirect
	zettel/protohelpers v0.0.0 // indirect
	zettel/tldr v0.0.0 // indirect
	zettel/tldrprompt v0.0.0 // indirect
)

replace zettel/daemon => ../

replace zettel/proto => ../../proto/gen/go

replace zettel/protohelpers => ../../proto/helpers/go

replace zettel/logging => ../../src/logging/go

replace zettel/testrun => ../../tools/test/runner

replace zettel/tldr => ../../src/tree-sitter-tldr/tldr/src

replace zettel/tldrprompt => ../../src/tree-sitter-tldr/tldr_prompt/src

replace zettel/shared => ../../src/shared

replace zettel/services/chessboard => ../../src/services/chessboard

replace zettel/services/login => ../../src/services/login

replace zettel/services/news-digest => ../../src/services/news-digest

replace zettel/services/resources => ../../src/services/resources

replace zettel/services/watcher => ../../src/services/watcher

replace zettel/services/wifi => ../../src/services/wifi
