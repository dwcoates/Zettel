module zettel/services/login

go 1.24.0

require (
	connectrpc.com/connect v1.17.0
	github.com/creack/pty v1.1.24
	github.com/prometheus/client_golang v1.23.2
	zettel/logging v0.0.0-00010101000000-000000000000
	zettel/proto v0.0.0
	zettel/shared v0.0.0
)

require (
	github.com/beorn7/perks v1.0.1 // indirect
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	github.com/munnerz/goautoneg v0.0.0-20191010083416-a7dc8b61c822 // indirect
	github.com/prometheus/client_model v0.6.2 // indirect
	github.com/prometheus/common v0.66.1 // indirect
	github.com/prometheus/procfs v0.16.1 // indirect
	go.yaml.in/yaml/v2 v2.4.2 // indirect
	golang.org/x/net v0.43.0 // indirect
	golang.org/x/sys v0.37.0 // indirect
	golang.org/x/text v0.28.0 // indirect
	google.golang.org/protobuf v1.36.11 // indirect
	zettel/protohelpers v0.0.0 // indirect
)

replace zettel/proto => ../../../proto/gen/go

replace zettel/protohelpers => ../../../proto/helpers/go

replace zettel/logging => ../../../agent-shim/logging/go

replace zettel/testrun => ../../../testrun

replace zettel/tldr => ../../../tree-sitter-tldr/tldr/src

replace zettel/tldrprompt => ../../../tree-sitter-tldr/tldr_prompt/src

replace zettel/shared => ../../shared

replace zettel/daemon => ../../../daemon

replace zettel/services/chessboard => ../chessboard

replace zettel/services/news-digest => ../news-digest

replace zettel/services/resources => ../resources

replace zettel/services/watcher => ../watcher

replace zettel/services/wifi => ../wifi
