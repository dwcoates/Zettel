#!/usr/bin/env bash
#
# THE SELF-TEST for generator-id.sh: the identity tools/build/build-frontend.sh stamps
# beside the bindings, so that a changed generator regenerates them.
#
# A stamp that leaves a generator out lets that generator change unseen, and
# the bindings go stale with nothing to say so. So this drives the real script
# against stub generators on PATH and asserts, for EVERY generator, that a
# change to it changes the identity, and that a missing one fails the script
# naming it.
#
# It also drives how the Makefile comes by the one generator that is no tool of
# the host's or of npm's, the swift plugin.
#
# EVERY ROW RUNS. Failures are collected and reported together.

# Tests run only at background priority: re-exec once through tools/test/background.sh.
[[ -n ${ZETTEL_BACKGROUND_PRIORITY:-} ]] || exec "$(dirname "${BASH_SOURCE[0]}")/../../../tools/test/background.sh" bash "${BASH_SOURCE[0]}" "$@"

set -uo pipefail

THIS_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SCRIPT="$THIS_DIR/generator-id.sh"
TMP="$(mktemp -d "${TMPDIR:-/tmp}/zettel-generator-id-test.XXXXXX")"
trap 'rm -rf "$TMP"' EXIT

failures=0

ok() { printf 'ok %s\n' "$1"; }
not_ok() {
    printf 'FAIL %s\n%s\n' "$1" "$2" >&2
    failures=$((failures + 1))
}

# newFixture NAME — a directory holding a stub of every generator: protoc and
# node answer their --version from PROTOC_VERSION and NODE_VERSION, the
# plugins are files whose bytes are their identity. Echoes its path.
newFixture() {
    local root="$TMP/$1"
    mkdir -p "$root/bin"
    cat >"$root/bin/protoc" <<'EOF'
#!/usr/bin/env bash
[ "${1:-}" = --version ] && { echo "libprotoc ${PROTOC_VERSION:-29.3}"; exit 0; }
exit 1
EOF
    cat >"$root/bin/node" <<'EOF'
#!/usr/bin/env bash
[ "${1:-}" = --version ] && { echo "${NODE_VERSION:-v24.2.0}"; exit 0; }
exit 1
EOF
    printf 'go plugin\n' >"$root/bin/protoc-gen-go"
    printf 'connect plugin\n' >"$root/bin/protoc-gen-connect-go"
    chmod +x "$root/bin/protoc" "$root/bin/node" "$root/bin/protoc-gen-go" "$root/bin/protoc-gen-connect-go"
    printf '{"lockfileVersion": 3}\n' >"$root/package-lock.json"
    printf 'swift plugin\n' >"$root/protoc-gen-swift"
    printf '%s' "$root"
}

# identity ROOT — run the script against ROOT's stubs, with nothing else of
# PATH but what a shell needs, so no host generator can answer for a stub.
identity() {
    PATH="$1/bin:/usr/bin:/bin" "$SCRIPT" "$1/package-lock.json" "$1/protoc-gen-swift"
}

root="$(newFixture lines)"
out="$(identity "$root" 2>&1)"
status=$?
names="$(printf '%s\n' "$out" | awk '{print $1}' | tr '\n' ' ')"
want="protoc-version protoc protoc-gen-go protoc-gen-connect-go node protoc-gen-es protoc-gen-swift "
if [ "$status" -eq 0 ] && [ "$names" = "$want" ] &&
       grep -qx 'protoc-version libprotoc 29.3' <<<"$out" && grep -qx 'node v24.2.0' <<<"$out"; then
    ok "every generator is named by its own line, the versions as they report them"
else
    not_ok "every generator is named by its own line, the versions as they report them" "exit $status; names [$names]; output:
$out"
fi

if [ "$(identity "$root")" = "$(identity "$root")" ]; then
    ok "unchanged generators answer the same identity"
else
    not_ok "unchanged generators answer the same identity" "$(identity "$root")"
fi

# changed DESC MUTATION — a change the identity must see: MUTATION is run with
# the fixture root as $root, between the two askings.
changed() {
    local desc="$1" mutation="$2" root before after
    root="$(newFixture "changed-$RANDOM$RANDOM")"
    before="$(identity "$root")"
    eval "$mutation"
    after="$(identity "$root")"
    if [ -n "$before" ] && [ -n "$after" ] && [ "$before" != "$after" ]; then
        ok "$desc"
    else
        not_ok "$desc" "before:
$before
after:
$after"
    fi
}

changed "a new protoc version changes the identity" 'export PROTOC_VERSION=30.0'
unset PROTOC_VERSION
changed "a rebuilt protoc of the same version changes the identity" 'printf "# rebuilt\n" >>"$root/bin/protoc"'
changed "a changed protoc-gen-go changes the identity" 'printf "v2\n" >>"$root/bin/protoc-gen-go"'
changed "a changed protoc-gen-connect-go changes the identity" 'printf "v2\n" >>"$root/bin/protoc-gen-connect-go"'
changed "a new node version changes the identity" 'export NODE_VERSION=v25.0.0'
unset NODE_VERSION
changed "a changed protoc-gen-es install changes the identity" 'printf "{\"lockfileVersion\": 4}\n" >"$root/package-lock.json"'
changed "a rebuilt protoc-gen-swift changes the identity" 'printf "v2\n" >>"$root/protoc-gen-swift"'

# missing DESC NAME MUTATION — a generator taken away fails the script, and
# its stderr names NAME.
missing() {
    local desc="$1" name="$2" mutation="$3" root out status
    root="$(newFixture "missing-$RANDOM$RANDOM")"
    eval "$mutation"
    out="$(identity "$root" 2>&1 >/dev/null)"
    status=$?
    if [ "$status" -ne 0 ] && grep -q "generator-id: .*$name" <<<"$out"; then
        ok "$desc"
    else
        not_ok "$desc" "exit $status; stderr: $out"
    fi
}

missing "a protoc missing from PATH fails, naming it" protoc 'rm "$root/bin/protoc"'
missing "a protoc whose --version fails fails, naming it" protoc 'printf "#!/usr/bin/env bash\nexit 3\n" >"$root/bin/protoc"'
missing "a protoc-gen-go missing from PATH fails, naming it" protoc-gen-go 'rm "$root/bin/protoc-gen-go"'
missing "a protoc-gen-connect-go missing from PATH fails, naming it" protoc-gen-connect-go 'rm "$root/bin/protoc-gen-connect-go"'
missing "a node whose --version fails fails, naming it" node 'printf "#!/usr/bin/env bash\nexit 3\n" >"$root/bin/node"'
missing "a missing protoc-gen-es install fails, naming it" protoc-gen-es 'rm "$root/package-lock.json"'
missing "a missing protoc-gen-swift fails, naming it" protoc-gen-swift 'rm "$root/protoc-gen-swift"'

out="$("$SCRIPT" only-one 2>&1)"
status=$?
if [ "$status" -eq 2 ] && grep -q 'usage' <<<"$out"; then
    ok "a call without both paths is refused with its usage"
else
    not_ok "a call without both paths is refused with its usage" "exit $status; output: $out"
fi

# THE MAKEFILE'S generator-id TARGET, the one caller: driven against a
# fixture holding the real Makefile and script, an installed protoc-gen-es
# lockfile newer than the manifests (so no npm ci runs) and a stub swift
# plugin named through PROTOC_GEN_SWIFT (so no swift build runs).
MAKEFILE="$THIS_DIR/../Makefile"
root="$(newFixture make-target)"
mkdir -p "$root/src/proto/scripts" "$root/src/proto/node_modules"
cp "$MAKEFILE" "$root/src/proto/Makefile"
cp "$SCRIPT" "$root/src/proto/scripts/generator-id.sh"
printf '{"devDependencies": {"@bufbuild/protoc-gen-es": "0.0.0"}}\n' >"$root/src/proto/package.json"
cp "$root/package-lock.json" "$root/src/proto/package-lock.json"
cp "$root/package-lock.json" "$root/src/proto/node_modules/.package-lock.json"
touch -t 200001010000 "$root/src/proto/package.json" "$root/src/proto/package-lock.json"
want="$(PATH="$root/bin:/usr/bin:/bin" "$SCRIPT" "$root/src/proto/node_modules/.package-lock.json" "$root/protoc-gen-swift")"
out_file="$root/identity"
make_out="$(PATH="$root/bin:$PATH" make -s -C "$root/src/proto" generator-id PROTOC_GEN_SWIFT="$root/protoc-gen-swift" GENERATOR_ID_OUT="$out_file" 2>&1)"
status=$?
if [ "$status" -eq 0 ] && [ -n "$want" ] && [ "$(cat "$out_file" 2>/dev/null)" = "$want" ]; then
    ok "make generator-id writes the script's identity of the Makefile's own generators to GENERATOR_ID_OUT"
else
    not_ok "make generator-id writes the script's identity of the Makefile's own generators to GENERATOR_ID_OUT" "exit $status; make: $make_out; wrote: $(cat "$out_file" 2>&1); want: $want"
fi

make_out="$(PATH="$root/bin:$PATH" make -s -C "$root/src/proto" generator-id PROTOC_GEN_SWIFT="$root/protoc-gen-swift" 2>&1)"
status=$?
if [ "$status" -ne 0 ] && grep -q 'GENERATOR_ID_OUT names no file' <<<"$make_out"; then
    ok "make generator-id without GENERATOR_ID_OUT is refused"
else
    not_ok "make generator-id without GENERATOR_ID_OUT is refused" "exit $status; make: $make_out"
fi

# THE SWIFT PLUGIN IS THE HOST'S ONE COPY. The real Makefile asks
# ../tools/build/swift-store.sh for it, a stub here (tools/build/test-swift-store.sh covers the
# real one), and hands generator-id.sh the very file it answers.
mkdir -p "$root/module/tools/build" "$root/module/src"
cp -R "$root/src/proto" "$root/module/src/proto"
cat >"$root/module/tools/build/swift-store.sh" <<'EOS'
#!/usr/bin/env bash
echo "$* flags=${SWIFT_BUILD_FLAGS:-}" >>"$STORE_LOG"
[ -z "${STORE_FAILS:-}" ] || { echo "the store is broken" >&2; exit 1; }
echo "$STORE_PLUGIN"
EOS
chmod +x "$root/module/tools/build/swift-store.sh"
# module_make ARG...: make in the fixture module, its output in $out, its
# status in $status, and what the store was asked in $asked.
module_make() {
    : >"$root/store.log"
    out="$(PATH="$root/bin:$PATH" STORE_LOG="$root/store.log" STORE_PLUGIN="$root/protoc-gen-swift" make -s -C "$root/module/src/proto" "$@" 2>&1)"
    status=$?
    asked="$(cat "$root/store.log")"
}
# holds DESC CONDITION...: ok when the test CONDITION holds.
holds() {
    local desc="$1"
    shift
    if test "$@"; then ok "$desc"; else not_ok "$desc" "wanted: $*
exit $status; the store was asked: $asked; make: $out"; fi
}

module_make swift-plugin SWIFT_BUILD_FLAGS=--disable-sandbox
holds "make swift-plugin answers the store's copy, passing on the build's flags" \
    "$status $out $asked" = "0 $root/protoc-gen-swift plugin flags=--disable-sandbox"
module_make generator-id GENERATOR_ID_OUT="$out_file"
holds "make generator-id names the store's copy" "$status $(cat "$out_file")" = "0 $want"
module_make swift-plugin PROTOC_GEN_SWIFT=/another/plugin
holds "PROTOC_GEN_SWIFT stands in for the store's copy, which is never asked" "$status $out $asked" = "0 /another/plugin "
STORE_FAILS=1 module_make swift-plugin
holds "a store that fails fails the target" "$status" -ne 0
rm -f "$out_file"
STORE_FAILS=1 module_make generator-id GENERATOR_ID_OUT="$out_file"
holds "a store that fails fails generator-id" "$status" -ne 0
holds "a generator-id that failed for its plugin writes no identity" ! -s "$out_file"

if [ "$failures" -ne 0 ]; then
    printf '\ntest-generator-id: %d row(s) failed\n' "$failures" >&2
    exit 1
fi
printf '\ntest-generator-id: all rows passed\n'
