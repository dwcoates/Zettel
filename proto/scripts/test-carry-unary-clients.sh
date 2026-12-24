#!/usr/bin/env bash
#
# THE SELF-TEST for carry-unary-clients.sh, the step after protoc that sends
# every generated unary client's calls through one shared client.
#
# A client the step leaves out still works and only costs its compile, so
# nothing else would ever say so. This drives the real script against generated
# files whose rewriting is known, and against ones it must refuse.
#
# EVERY ROW RUNS. Failures are collected and reported together.

# Tests run only at background priority: re-exec once through bin/background.sh.
[[ -n ${ZETTEL_BACKGROUND_PRIORITY:-} ]] || exec "$(dirname "${BASH_SOURCE[0]}")/../../bin/background.sh" bash "${BASH_SOURCE[0]}" "$@"

set -uo pipefail

THIS_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SCRIPT="$THIS_DIR/carry-unary-clients.sh"
TMP="$(mktemp -d "${TMPDIR:-/tmp}/zettel-carry-unary-test.XXXXXX")"
trap 'rm -rf "$TMP"' EXIT

failures=0

ok() { printf 'ok %s\n' "$1"; }
not_ok() {
    printf 'FAIL %s\n%s\n' "$1" "$2" >&2
    failures=$((failures + 1))
}

# generated UNARY IMPORT — a generated file of two services, spelled as
# protoc-gen-connect-go spells one. Ask is unary in the first and a stream in
# the second, so a field's name alone does not say which it is. The unary
# clients come from the package UNARY, and IMPORT follows the messages' import.
generated() {
    cat <<EOF
package askv1connect

import (
	connect "connectrpc.com/connect"
	http "net/http"
	v1 "zettel/proto/ask/v1"
	v11 "zettel/proto/other/v1"
$2)

func NewAskerClient(httpClient connect.HTTPClient, baseURL string, opts ...connect.ClientOption) AskerClient {
	return &askerClient{
		ask: $1.NewClient[v1.AskRequest, v1.AskResponse](
			httpClient,
			connect.WithClientOptions(opts...),
		),
		watchAsk: connect.NewClient[v1.WatchRequest, v11.WatchResponse](
			httpClient,
			connect.WithClientOptions(opts...),
		),
	}
}

// askerClient implements AskerClient.
type askerClient struct {
	ask      *$1.Client[v1.AskRequest, v1.AskResponse]
	watchAsk *connect.Client[v1.WatchRequest, v11.WatchResponse]
}

func (c *askerClient) Ask(ctx context.Context, req *connect.Request[v1.AskRequest]) (*connect.Response[v1.AskResponse], error) {
	return c.ask.CallUnary(ctx, req)
}

func (c *askerClient) WatchAsk(ctx context.Context, req *connect.Request[v1.WatchRequest]) (*connect.ServerStreamForClient[v11.WatchResponse], error) {
	return c.watchAsk.CallServerStream(ctx, req)
}

func NewAskerHandler(svc AskerHandler, opts ...connect.HandlerOption) (string, http.Handler) {
	askerAskHandler := connect.NewUnaryHandler(
		AskerAskProcedure,
		svc.Ask,
	)
}

func NewTellerClient(httpClient connect.HTTPClient, baseURL string, opts ...connect.ClientOption) TellerClient {
	return &tellerClient{
		ask: connect.NewClient[v1.AskRequest, v1.AskResponse](
			httpClient,
		),
	}
}

type tellerClient struct {
	ask *connect.Client[v1.AskRequest, v1.AskResponse]
}

func (c *tellerClient) Ask(ctx context.Context, req *connect.Request[v1.AskRequest]) (*connect.ServerStreamForClient[v1.AskResponse], error) {
	return c.ask.CallServerStream(ctx, req)
}
EOF
}

# rewritten FILE — run the script over the directory holding FILE.
rewritten() { "$SCRIPT" "$(dirname "$1")" 2>"$TMP/stderr"; }

mkdir -p "$TMP/two/deep/askv1connect"
file="$TMP/two/deep/askv1connect/service.connect.go"
generated connect '' >"$file"
printf 'untouched\n' >"$TMP/two/deep/askv1connect/service.pb.go"
want="$TMP/want.go"
generated carry $'\tcarry "zettel/protohelpers/carry"\n' >"$want"

name='a unary client is carried and a stream of the same name is not, wherever the file sits'
if "$SCRIPT" "$TMP/two" 2>"$TMP/stderr" && diff "$want" "$file" >"$TMP/diff"; then
    ok "$name"
else
    not_ok "$name" "$(cat "$TMP/stderr" "$TMP/diff" 2>/dev/null)"
fi

name='only the Connect bindings are rewritten'
if [ "$(cat "$TMP/two/deep/askv1connect/service.pb.go")" = untouched ]; then ok "$name"; else not_ok "$name" "service.pb.go changed"; fi

name='a file already carried is left as it is'
if rewritten "$file" && diff "$want" "$file" >"$TMP/diff"; then ok "$name"; else not_ok "$name" "$(cat "$TMP/stderr" "$TMP/diff")"; fi

name='a file with no unary rpc is left as it is, with no import nothing uses'
mkdir "$TMP/streams"
generated connect '' | sed -e 's/CallUnary/CallServerStream/' >"$TMP/streams/service.connect.go"
cp "$TMP/streams/service.connect.go" "$TMP/streams.want"
if rewritten "$TMP/streams/service.connect.go" && diff "$TMP/streams.want" "$TMP/streams/service.connect.go" >"$TMP/diff"; then
    ok "$name"
else
    not_ok "$name" "$(cat "$TMP/stderr" "$TMP/diff")"
fi

# refuses NAME SED — a generated file SED changed must fail the script, naming
# the file, and stay as it was.
refuses() {
    local name="$1" change="$2" dir="$TMP/refused"
    rm -rf "$dir"
    mkdir "$dir"
    generated connect '' | sed -e "$change" >"$dir/service.connect.go"
    cp "$dir/service.connect.go" "$TMP/refused.want"
    if rewritten "$dir/service.connect.go"; then
        not_ok "$name" 'the script passed'
    elif ! grep -q "$dir/service.connect.go" "$TMP/stderr"; then
        not_ok "$name" "the refusal names no file: $(cat "$TMP/stderr")"
    elif ! diff "$TMP/refused.want" "$dir/service.connect.go" >"$TMP/diff"; then
        not_ok "$name" "the refused file was changed: $(cat "$TMP/diff")"
    else
        ok "$name"
    fi
}
refuses 'a unary client whose field is spelled another way' 's/^\task      \*connect.Client\[/\task      connect.Caller[/'
refuses 'a unary client whose constructor is spelled another way' '/^	return &askerClient/,/^	}/s/ask: connect.NewClient\[/ask: connect.MakeClient[/'
refuses 'a file that imports no message package' '/zettel\/proto\//d'

name='a missing directory is a usage error'
"$SCRIPT" "$TMP/none" 2>"$TMP/stderr"
rc=$?
if [ "$rc" -eq 2 ] && grep -q usage "$TMP/stderr"; then ok "$name"; else not_ok "$name" "exit $rc: $(cat "$TMP/stderr")"; fi

if [ "$failures" -ne 0 ]; then
    printf '%d check(s) failed\n' "$failures" >&2
    exit 1
fi
