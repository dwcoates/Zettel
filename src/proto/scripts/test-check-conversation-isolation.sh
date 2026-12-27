#!/usr/bin/env bash
#
# THE GATE SELF-TEST for check-conversation-isolation.sh (invariant I7).
#
# A build gate nobody has watched fail is not a gate: the failure mode of a
# grep-shaped check is that it silently matches nothing, and a check that
# matches nothing passes every run and reports the tree as clean forever. So
# this drives the real script against FIXTURE trees whose answers are known, in
# both directions — the clean tree must pass, and each spelling of the violation
# must fail.
#
# The shape is a scratch fixture, the real script under test, and no dependence
# on the repository's own sources, so a real import landing or being removed can
# never quietly change what this asserts.
#
# EVERY ROW RUNS. Failures are collected and reported together rather than
# aborting on the first, because the rows are independent spellings of one rule.

# Tests run only at background priority: re-exec once through tools/test/background.sh.
[[ -n ${ZETTEL_BACKGROUND_PRIORITY:-} ]] || exec "$(dirname "${BASH_SOURCE[0]}")/../../../tools/test/background.sh" bash "${BASH_SOURCE[0]}" "$@"

set -uo pipefail

THIS_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
CHECK="$THIS_DIR/check-conversation-isolation.sh"
TMP="$(mktemp -d "${TMPDIR:-/tmp}/zettel-conversation-isolation-test.XXXXXX")"
trap 'rm -rf "$TMP"' EXIT

failures=0

# newFixture materializes a fresh root holding a clean daemon, a clean webapp,
# and a producer (the sidecar) that legitimately DOES import the internal
# package, and echoes its path.
newFixture() {
    local root="$TMP/$1"
    mkdir -p "$root/src/daemon/internal/frontend" "$root/src/webapp/src" "$root/src/sidecar/claude"
    cat >"$root/src/daemon/internal/frontend/translate.go" <<'EOF'
package frontend

import shimv1 "zettel/proto/shim/v1"

func Render(e *shimv1.ExternalEntry) string { return e.GetSessionId() }
EOF
    cat >"$root/src/webapp/src/store.ts" <<'EOF'
import type { ExternalEntry } from "../proto/shim/v1/external_pb.js";
export const sid = (e: ExternalEntry): string => e.sessionId;
EOF
    # The producer's import is legitimate and must NEVER be reported.
    cat >"$root/src/sidecar/claude/write.go" <<'EOF'
package sidecar

import internalv1 "zettel/proto/store/v1"

func New() *internalv1.Entry { return &internalv1.Entry{} }
EOF
    # The daemon's read-only view of the store, importing only the
    # conversation vocabulary, as invariant I8 requires.
    mkdir -p "$root/src/proto/src/storeread/v1"
    cat >"$root/src/proto/src/storeread/v1/service.proto" <<'EOF'
syntax = "proto3";
package storeread.v1;
// The storage half lives in store/v1/store.proto and is never imported here.
import "conversation/v1/history.proto";
import "storeread/v1/endpoint_read_history_page.proto";
EOF
    printf '%s' "$root"
}

# expect runs the gate against a fixture, with any options given after it, and
# asserts the exit status.
expect() {
    local want="$1" desc="$2" root="$3"
    shift 3
    local out status
    out="$("$CHECK" "$@" "$root" 2>&1)"
    status=$?
    if [ "$status" -eq "$want" ]; then
        printf 'ok %s\n' "$desc"
    else
        printf 'FAIL %s (want exit %d, got %d)\n%s\n' "$desc" "$want" "$status" "$out" >&2
        failures=$((failures + 1))
    fi
}

root="$(newFixture clean)"
expect 0 "a tree where only the producer imports the shim-side package is accepted" "$root"

root="$(newFixture go-import)"
cat >>"$root/src/daemon/internal/frontend/plane.go" <<'EOF'
package frontend

import internalv1 "zettel/proto/store/v1"

func Plane(e *internalv1.Entry) any { return e.GetInternal().GetPlane() }
EOF
expect 1 "a daemon Go file importing the shim-side package is refused" "$root"

root="$(newFixture write-validation-import)"
cat >>"$root/src/daemon/internal/frontend/batch.go" <<'EOF'
package frontend

import "zettel/protohelpers/storewrite"

var _ = storewrite.ValidateWriteBatchRequest
EOF
expect 1 "a daemon Go file importing the store's write validation is refused" "$root"

root="$(newFixture ts-import)"
cat >>"$root/src/webapp/src/plane.ts" <<'EOF'
import type { Entry } from "../proto/store/v1/entry_pb.js";
export const plane = (e: Entry): unknown => e.internal?.plane;
EOF
expect 1 "a webapp TypeScript file importing the shim-side package is refused" "$root"

root="$(newFixture proto-import)"
cat >>"$root/src/daemon/leak.proto" <<'EOF'
syntax = "proto3";
package frontend.v1;
import "store/v1/entry.proto";
EOF
expect 1 "a daemon-side proto importing the shim-side package is refused" "$root"

# THE ROW THAT MATTERS MOST. The invariant is taught by naming the forbidden
# package in the comments of the code that must not use it, so a gate that
# punished the documentation would be deleted within a week.
root="$(newFixture prose-only)"
cat >>"$root/src/daemon/internal/frontend/note.go" <<'EOF'
package frontend

// The observation plane lives in zettel/proto/store/v1
// and is deliberately unreachable from here: read the fact off the record it
// belongs to instead. See store/v1/entry.proto.
func Note() {}
EOF
expect 0 "a daemon file that only mentions the shim-side package in prose is accepted" "$root"

root="$(newFixture block-comment)"
cat >>"$root/src/daemon/internal/frontend/block.go" <<'EOF'
package frontend

/*
Historical note: this used to import
zettel/proto/store/v1
before the split.
*/
func Block() {}
EOF
expect 0 "a mention inside a block comment is accepted" "$root"

# THE FIXED-STRING PREFILTER. Only the files a grep finds naming a package
# reach the awk pass, so these rows hold it to the pass's own answers: the
# file and line a violation is reported at, a name grep must hand over intact,
# a tree with no candidate at all, and a source grep cannot read.
root="$(newFixture prefilter-location)"
cat >>"$root/src/daemon/internal/frontend/plane.go" <<'EOF'
package frontend

// The second line names store/v1 in prose only.
import internalv1 "zettel/proto/store/v1"
EOF
out="$("$CHECK" "$root" 2>&1)"
if grep -qx 'src/daemon/internal/frontend/plane.go:4: IMPORTS the conversation-shimside package' <<<"$out" &&
       [ "$(grep -c 'IMPORTS' <<<"$out")" -eq 1 ]; then
    printf 'ok a prefiltered violation is reported at its own file and line, and its prose is not\n'
else
    printf 'FAIL a prefiltered violation is reported at its own file and line, and its prose is not\n%s\n' "$out" >&2
    failures=$((failures + 1))
fi

root="$(newFixture prefilter-spaced-name)"
cat >>"$root/src/daemon/internal/frontend/odd name.go" <<'EOF'
package frontend

import internalv1 "zettel/proto/store/v1"
EOF
expect 1 "an import in a file whose name holds a space is refused" "$root"

root="$(newFixture prefilter-no-candidates)"
out="$(printf 'import internalv1 "zettel/proto/store/v1"\n' | "$CHECK" "$root" 2>&1)"
status=$?
if [ "$status" -eq 0 ]; then
    printf 'ok a tree with no candidate file passes without reading standard input\n'
else
    printf 'FAIL a tree with no candidate file passes without reading standard input (exit %d)\n%s\n' "$status" "$out" >&2
    failures=$((failures + 1))
fi

root="$(newFixture prefilter-unreadable)"
printf 'package frontend\n' >"$root/src/daemon/internal/frontend/locked.go"
chmod 000 "$root/src/daemon/internal/frontend/locked.go"
expect 2 "a source the grep cannot read fails the gate rather than passing it" "$root"
chmod 644 "$root/src/daemon/internal/frontend/locked.go"

root="$(newFixture storeread-store-import)"
cat >>"$root/src/proto/src/storeread/v1/service.proto" <<'EOF'
import "store/v1/endpoint_write_batch.proto";
EOF
expect 1 "a storeread proto importing the store's storage package is refused" "$root"

root="$(newFixture storeread-other-import)"
cat >>"$root/src/proto/src/storeread/v1/service.proto" <<'EOF'
import "zettel/v1/service.proto";
EOF
expect 1 "a storeread proto importing any package but the conversation vocabulary is refused" "$root"

root="$(newFixture storeread-missing)"
rm -rf "$root/src/proto/src/storeread"
expect 2 "a tree without the storeread package is a setup failure rather than a pass" "$root"

# THE SUITE'S HALF AND THE REPOSITORY SCAN'S. The proto suite checks the
# contract alone, and the scan hands the gate the sources it found naming a
# package.
root="$(newFixture contract-only)"
printf 'package frontend\nimport internalv1 "zettel/proto/store/v1"\n' >"$root/src/daemon/internal/frontend/plane.go"
expect 0 "--contract-only reads no daemon source" "$root" --contract-only
cat >>"$root/src/proto/src/storeread/v1/service.proto" <<'EOF'
import "store/v1/endpoint_write_batch.proto";
EOF
expect 1 "--contract-only still refuses a storeread proto importing the storage package" "$root" --contract-only

root="$(newFixture candidates-from)"
printf 'package frontend\nimport internalv1 "zettel/proto/store/v1"\n' >"$root/src/daemon/internal/frontend/odd name.go"
mkdir -p "$root/src/webapp/node_modules/x"
printf 'import "store/v1/entry_pb.js";\n' >"$root/src/webapp/node_modules/x/i.ts"
printf 'src/webapp/src/store.ts\nsrc/sidecar/claude/write.go\nsrc/webapp/node_modules/x/i.ts\nsrc/webapp/README.md\n' >"$TMP/clean.list"
expect 0 "--candidates-from judges the listed daemon and webapp sources alone" "$root" --candidates-from "$TMP/clean.list"
printf 'src/webapp/src/store.ts\nsrc/daemon/internal/frontend/odd name.go\n' >"$TMP/leak.list"
expect 1 "--candidates-from refuses a listed candidate importing the shim-side package" "$root" --candidates-from "$TMP/leak.list"
: >"$TMP/empty.list"
expect 0 "--candidates-from a list naming no source holds no violation" "$root" --candidates-from "$TMP/empty.list"
expect 2 "--candidates-from a file that is not there is a usage error" "$root" --candidates-from "$TMP/none.list"

if [ "$("$CHECK" --print-packages)" = $'zettel/proto/store/v1\nstore/v1\nzettel/protohelpers/storewrite' ]; then
    printf 'ok --print-packages prints each string a violating source holds\n'
else
    printf 'FAIL --print-packages prints each string a violating source holds\n' >&2
    failures=$((failures + 1))
fi
expect 2 "an unknown option is a usage error" "$root" --contract

# A gate that scans nothing passes forever, so an empty tree is a SETUP failure
# rather than a pass.
empty="$TMP/empty"
mkdir -p "$empty/src/daemon"
expect 2 "a tree with the roots present but no sources is a setup failure rather than a pass" "$empty"

if [ "$failures" -ne 0 ]; then
    printf '\ntest-check-conversation-isolation: %d row(s) failed\n' "$failures" >&2
    exit 1
fi
printf '\ntest-check-conversation-isolation: all rows passed\n'
