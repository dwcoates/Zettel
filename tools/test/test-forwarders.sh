#!/usr/bin/env bash
# Hermetic tests of the forwarders left in bin/ by the reorganization that moved
# the scripts into tools/ (docs/developer/checkout-layout.md, "Forwarders").
# Each is copied into a made-up checkout whose script is a stub, so what reaches
# the new place is read off the stub. Removed with the forwarders.

# Tests run only at background priority: re-exec once through tools/test/background.sh.
[[ -n ${ZETTEL_BACKGROUND_PRIORITY:-} ]] || exec "$(dirname "${BASH_SOURCE[0]}")/background.sh" bash "${BASH_SOURCE[0]}" "$@"

set -euo pipefail

THIS_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
MODULE_DIR="$(cd "$THIS_DIR/../.." && pwd -P)"

# shellcheck source=../lib/lib-harness-report.sh
. "$THIS_DIR/../lib/lib-harness-report.sh"

WORK="$(mktemp -d "${TMPDIR:-/tmp}/forwarders.XXXXXX")"
trap 'rm -rf "$WORK"' EXIT

# Each forwarder of bin/, and the script of tools/ it runs.
FORWARDERS="
test-all.sh:test/test-all.sh
with-cpu-load.sh:test/with-cpu-load.sh
deploy-landing.sh:deploy/deploy-landing.sh
build-frontend.sh:build/build-frontend.sh
requirements.sh:install/requirements.sh
hooks/slack-merged-reaction.sh:deploy/hooks/slack-merged-reaction.sh
"

for pair in $FORWARDERS; do
    old="bin/${pair%%:*}"
    new="tools/${pair#*:}"
    # A checkout whose path holds a space, as a user's may.
    root="$WORK/a checkout/${pair%%:*}.d"
    mkdir -p "$root/$(dirname "$old")" "$root/$(dirname "$new")"
    cp "$MODULE_DIR/$old" "$root/$old"
    printf '%s\n' '#!/usr/bin/env bash' \
        'printf "pid=%s\n" "$$"' \
        'printf "self=%s\n" "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)/${BASH_SOURCE[0]##*/}"' \
        'printf "arg=%s\n" "$@"' \
        'printf "env=%s\n" "${FORWARD_PROBE:-unset}"' \
        'printf "stdin=%s\n" "$(cat)"' \
        'exit 7' >"$root/$new"

    # A background child's pid is the forwarder's, and the script's only if the
    # forwarder execs it, so a signal sent to the one reaches the other.
    rc=0
    FORWARD_PROBE=kept bash "$root/$old" "two words" "" -x >"$root/out" 2>"$root/err" <<<"piped" &
    pid=$!
    wait "$pid" || rc=$?
    want="$(printf '%s\n' "pid=$pid" "self=$(cd "$root" && pwd -P)/$new" "arg=two words" "arg=" "arg=-x" "env=kept" "stdin=piped")"
    if [ "$rc" -eq 7 ] && [ "$(cat "$root/out")" = "$want" ]; then
        pass "$old becomes $new with its arguments, environment, stdin and exit code"
    else
        fail "$old becomes $new with its arguments, environment, stdin and exit code" "exit $rc" "$(cat "$root/out" "$root/err")"
    fi

    rm "$root/$new"
    rc=0
    bash "$root/$old" >"$root/out" 2>"$root/err" </dev/null || rc=$?
    if [ "$rc" -ne 0 ] && grep -qF "${new##*/}" "$root/err"; then
        pass "$old fails, naming the script, when $new is missing"
    else
        fail "$old fails, naming the script, when $new is missing" "exit $rc" "$(cat "$root/err")"
    fi
done

# The merge queue reads the flags beside the script it runs, before using one.
if cmp -s "$MODULE_DIR/bin/test-all.sh.accepts" "$MODULE_DIR/tools/test/test-all.sh.accepts"; then
    pass "bin/test-all.sh.accepts answers what the runner's own file does"
else
    fail "bin/test-all.sh.accepts answers what the runner's own file does"
fi

harness_finish
