#!/usr/bin/env bash

# Tests run only at background priority: re-exec once through tools/test/background.sh.
[[ -n ${ZETTEL_BACKGROUND_PRIORITY:-} ]] || exec "$(dirname "${BASH_SOURCE[0]}")/../test/background.sh" bash "${BASH_SOURCE[0]}" "$@"

# shellcheck disable=SC2250,SC2292,SC2312,SC2310
# Opt-in (`-o all`) style checks, declined for the same reasons spelled out at
# the top of build-frontend.sh. This harness is clean at the real default bar
# (plus `-S style`) with no suppressions at all.
# test-build-frontend.sh — hermetic tests for build-frontend.sh staleness logic.
#
# Builds a throwaway project tree around a copy of build-frontend.sh and stubs
# `npm` and `go` on PATH so no real toolchain runs: each stub just `touch`es the
# artifact it would have produced and records that it fired. Tests then assert
# WHICH artifacts the script decided to (re)build under each staleness scenario.
# The `carried-config` group alone builds with the real `go`, over a module of
# two small packages: what a binary embeds is the go command's to answer.
#
# The fixture is a scratch repository, because staleness IS a git question
# now: the script compares the source revision an artifact was built from
# against the revision standing in the checkout. A "fresh" fixture is therefore
# built artifacts PLUS the `.source-tree` stamps that say what they came from,
# which is what make_fresh_artifacts writes.
#
# NO REAL GIT RUNS HERE (owner rule). The repository is tools/test/fake-git.sh's model
# (history, index and working tree as files under <root>/.fakegit), installed as
# the only `git` on PATH for the harness AND every script it runs; the harness
# refuses to start if any other `git` would answer.
#
# Run with:   bash tools/build/test-build-frontend.sh

set -euo pipefail
# shellcheck source=/dev/null
. "$(dirname "${BASH_SOURCE[0]}")/../lib/lib-grep-in.sh"

# shellcheck source=../lib/lib-test-split.sh
. "$(dirname "${BASH_SOURCE[0]}")/../lib/lib-test-split.sh"
test_split_init "${BASH_SOURCE[0]}" "$@"

# A pre-commit hook exports its live index to children. The fake git ignores
# them, but nothing here should carry a binding to the caller's repository.
# shellcheck source=/dev/null
. "$(dirname "${BASH_SOURCE[0]}")/../lib/lib-fake-git-fixture.sh"
clear_live_git_bindings

THIS_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SCRIPT_UNDER_TEST="$THIS_DIR/build-frontend.sh"

# EVERY FIXTURE THIS HARNESS MAKES lives under one root it removes on exit:
# the cases make a fresh `mktemp -d` per fixture and remove none, so a direct
# run left one directory per case behind. TMPDIR moves to the root, so every
# template below and every child lands inside it.
# It is named by its physical path, as build-frontend.sh names its checkout.
HARNESS_TMP="$(mktemp -d "${TMPDIR:-/tmp}/test-build-frontend.XXXXXX")"
HARNESS_TMP="$(cd "$HARNESS_TMP" && pwd -P)"
# in_node_store COMMAND ARG...: run COMMAND, one of the node store library's
# functions or one here that uses them, in a subshell that sources the library.
# It is sourced here alone: shellcheck analyzes it again at each source.
in_node_store() ( . "$THIS_DIR/../lib/lib-node-store.sh"; "$@" )

# scrap PATH... — remove fixtures, whose store trees are read-only
# (lib-node-store.sh's node_store_remove).
scrap() {
    local path
    for path in "$@"; do in_node_store node_store_remove "$path"; done
}
trap 'scrap "$HARNESS_TMP"' EXIT
export TMPDIR="$HARNESS_TMP"

# The fake git, first on PATH for the whole run. Every invocation's argv is
# recorded in FAKE_GIT_LOG.
FAKE_GIT_BIN="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
# The compiled model itself, not the launcher: no shell per call.
"$THIS_DIR/../test/fake-git.sh" --install "$FAKE_GIT_BIN/git"
export PATH="$FAKE_GIT_BIN:$PATH"
export FAKE_GIT_LOG="$FAKE_GIT_BIN/argv.log"
if [ "$(command -v git)" != "$FAKE_GIT_BIN/git" ]; then
    echo "test-build-frontend.sh: the fake git is not the git on PATH; refusing to run real git" >&2
    exit 2
fi

# The fixtures stamp themselves with the SAME functions the script under test
# stamps with. Reimplementing the id here would let the harness agree with a
# broken script, which is the one thing a staleness harness must not do.
# shellcheck source=../lib/lib-deploy-stamp.sh
. "$THIS_DIR/../lib/lib-deploy-stamp.sh"

# shellcheck source=../lib/lib-harness-report.sh
. "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)/../lib/lib-harness-report.sh"
# shellcheck source=../lib/lib-source-set-stubs.sh
. "$THIS_DIR/../lib/lib-source-set-stubs.sh"

# write_npm_record TREE [LOCK] — write node_modules tree TREE's
# .package-lock.json as npm does: the entries of LOCK (default: the lockfile
# beside TREE) without the root's, or an empty record when there is no lockfile.
# The npm stubs run this same definition (install_npm_record).
write_npm_record() {
    local lock="${2:-$(dirname "$1")/package-lock.json}"
    if [ -f "$lock" ]; then
        sed 's/"":{[^}]*},*//' "$lock" > "$1/.package-lock.json"
    else
        : > "$1/.package-lock.json"
    fi
}

# install_npm_record BINDIR — put write_npm_record beside the stubs in BINDIR as
# the command `write-npm-record`.
install_npm_record() {
    mkdir -p "$1"
    { echo '#!/bin/bash'; declare -f write_npm_record; echo 'write_npm_record "$@"'; } > "$1/write-npm-record"
    chmod +x "$1/write-npm-record"
}

# --- the fixtures, each built once and copied per case ---------------------
#
# A fixture is some sixty commands, a commit and seven source ids, and nearly
# every case starts from the same one. So each kind is built once per run, under
# PRISTINE, before the first group, and a case takes a copy:
#
#   make_stubbed_tree ROOT  the committed tree and the stubs
#   make_fresh_tree ROOT    those, and built artifacts with fresh stamps
#
# A copy is as good as a fixture built in place because nothing in one names
# where it stands: the fake git's files, the stubs and the stamps are all relative
# to their tree. The daemon's binary is the one exception (its bytes hold the
# checkout it was built from), so make_fresh_tree links it anew.
PRISTINE="$HARNESS_TMP/pristine"

# build_pristine_fixtures — called at the top level, where `set -e` holds, and
# never from the first case to ask: bash drops it inside $(...), so a step that
# failed there would leave half a fixture for every later case.
build_pristine_fixtures() {
    mkdir -p "$PRISTINE"
    build_stubbed_tree "$PRISTINE/stubbed"
    build_fresh_tree "$PRISTINE/fresh"
}

# copy_pristine KIND ROOT — copy the KIND fixture into ROOT. macOS clones the
# files (cp -c) instead of writing them again.
copy_pristine() {
    local kind="$1" root="$2" copy=(cp -R)
    [ "$(uname)" != Darwin ] || copy=(cp -cR)
    mkdir -p "$root"
    "${copy[@]}" "$PRISTINE/$kind/." "$root"
}

build_stubbed_tree() {
    make_tree "$1"
    make_stubs "$1/stubs"
}

build_fresh_tree() {
    copy_pristine stubbed "$1"
    make_fresh_artifacts "$1"
    # stamp_fresh_source_trees lets a system go unstamped, for the fixture that is
    # no checkout. Here that would leave every fresh case a stale fixture.
    local name
    for name in "${FRESH_SYSTEMS[@]}"; do
        [ -s "$(tree_stamp_path "$1" "$name")" ] || {
            echo "test-build-frontend.sh: the fresh fixture's $name has no source-tree stamp" >&2
            return 1
        }
    done
    fake_go_inputs "$1" > "$PRISTINE/fresh.inputs"
}

make_stubbed_tree() { copy_pristine stubbed "$1"; }

make_fresh_tree() {
    copy_pristine fresh "$1"
    fake_go_link "$(cat "$PRISTINE/fresh.inputs")" go1.0 "$(daemon_ldflags "$1")" > "$1/src/daemon/bin/zettel"
}

# --- the staged build's vocabulary ------------------------------------------
# src/proto/vocab/staged-build.json states every target, staged path, stamp and
# line the daemon's deploy reads from the script. The daemon's own tests hold
# the daemon to it (src/daemon/internal/deploy). The staging cases below hold the
# script to it: they read each target's path, stamps and outcome line from it.
VOCAB="$THIS_DIR/../../src/proto/vocab/staged-build.json"
VOCAB_ARTIFACTS="$(jq -r '.artifacts[] | [.target, .name, .path, .stamp] | @tsv' "$VOCAB")"
VOCAB_STAMP_KINDS="$(jq -r '.stamp_kinds[]' "$VOCAB")"
VOCAB_OUTCOME_LINE="$(jq -er '.outcome_line' "$VOCAB")"
# Exported for the npm stubs, which write a built webapp's index.html.
VOCAB_WEBAPP_ENTRY="$(jq -er '.webapp_entry' "$VOCAB")"
export VOCAB_WEBAPP_ENTRY

# staged_fact TARGET FIELD — TARGET's name, path or stamp.
staged_fact() {
    awk -F '\t' -v target="$1" -v field="$2" '
        BEGIN { column["name"] = 2; column["path"] = 3; column["stamp"] = 4 }
        $1 == target { print $(column[field]); found = 1 }
        END { exit !found }' <<<"$VOCAB_ARTIFACTS"
}

# cache_bin_services — the targets that are one binary in the cache bin, which
# one case stages alike: every target but the launcher's bundle.
cache_bin_services() { awk -F '\t' '$3 ~ /^cache-bin\// && $1 != "launcher" { print $1 }' <<<"$VOCAB_ARTIFACTS"; }

# outcome_line NAME SOURCE_TREE OUTCOME — the line the daemon reads a target's
# outcome from.
outcome_line() {
    local line="$VOCAB_OUTCOME_LINE"
    line="${line//\{name\}/$1}"
    line="${line//\{source_tree\}/$2}"
    printf '%s\n' "${line//\{outcome\}/$3}"
}

# --- build a fake project tree in a temp dir -------------------------------
# Layout mirrors what build-frontend.sh expects relative to its parent dir.
#
# `make_tree ROOT nogit` skips the commit, for the one case whose subject is a
# checkout that is not a checkout at all.
make_tree() {
    local root="$1" nogit="${2:-}"
    mkdir -p "$root/bin" "$root/tools/build" "$root/tools/lib" "$root/tools/test" \
             "$root/src/shim/claude/src" \
             "$root/src/shim/claude/dist" \
             "$root/src/sidecar/claude" \
             "$root/src/store" \
             "$root/src/shim/lock" \
             "$root/src/shim/vendor-holder" \
             "$root/src/sockethold" \
             "$root/src/services/learn" "$root/src/services/wifi" "$root/src/services/watcher" "$root/src/services/login" \
             "$root/src/services/chessboard" "$root/src/services/news-digest" "$root/src/services/resources" "$root/src/shared" \
             "$root/tools/test/service" \
             "$root/tools/test/runner" \
             "$root/src/logging/go" \
             "$root/src/proto/gen/go" \
             "$root/src/proto/helpers/go" \
             "$root/src/webapp/src" "$root/src/webapp/dist" \
             "$root/src/tree-sitter-tldr" \
             "$root/src/daemon/cmd/zettel" "$root/src/daemon/bin" "$root/.zettel"
    cp "$THIS_DIR/../../.zettel/layout.json" "$root/.zettel/layout.json"
    cp "$THIS_DIR/../lib/lib-layout.sh" "$root/tools/lib/lib-layout.sh"
    cp "$SCRIPT_UNDER_TEST" "$root/tools/build/build-frontend.sh"
    cp "$THIS_DIR/../lib/lib-deploy-stamp.sh" "$root/tools/lib/lib-deploy-stamp.sh"
    cp "$THIS_DIR/../lib/lib-node-store.sh" "$THIS_DIR/../lib/lib-home.sh" "$THIS_DIR/../lib/lib-bounded.sh" "$root/tools/lib/"
    cp "$THIS_DIR/source-files.mjs" "$root/tools/build/source-files.mjs"
    cp "$THIS_DIR/../lib/lib-worktrees.sh" "$root/tools/lib/lib-worktrees.sh"

    # Sources.
    echo "export const x = 1" > "$root/src/shim/claude/src/main.ts"
    echo "export const y = 1" > "$root/src/webapp/src/main.ts"
    echo "package main" > "$root/src/daemon/cmd/zettel/main.go"
    local svc
    for svc in wifi watcher login chessboard news-digest resources; do
        echo "package main" > "$root/src/services/$svc/main.go"
        printf 'module %s\nreplace zettel/logging => ../../../src/logging/go\nreplace zettel/proto => ../../../proto/gen/go\n' "$svc" > "$root/src/services/$svc/go.mod"
    done
    echo "package main" > "$root/src/store/main.go"
    echo "package main" > "$root/src/sidecar/claude/main.go"
    echo "package main" > "$root/src/shim/lock/main.go"
    echo "package main" > "$root/src/shim/vendor-holder/main.go"
    echo "package main" > "$root/src/sockethold/main.go"
    echo "package main" > "$root/src/services/learn/main.go"
    echo "package main" > "$root/tools/test/service/main.go"
    echo "package main" > "$root/tools/test/runner/main.go"
    echo "package logging" > "$root/src/logging/go/timestamp.go"
    echo "package proto" > "$root/src/proto/gen/go/proto.go"
    mkdir -p "$root/src/proto/src/conversation/v1"
    echo 'syntax = "proto3";' > "$root/src/proto/src/conversation/v1/entry.proto"
    echo '{"scripts":{"build":"true"}}' > "$root/src/shim/claude/package.json"
    echo '{"scripts":{"build":"true"}}' > "$root/src/webapp/package.json"
    echo '{"name":"tree-sitter-tldr"}' > "$root/src/tree-sitter-tldr/package.json"
    # Each Go module names the modules it compiles from, as the real go.mod
    # files do: a target's source set follows these `replace` lines (the go
    # stub's `list`), so a target is rebuilt for the code it imports and for
    # no other.
    printf 'module x\nreplace zettel/proto => ../proto/gen/go\nreplace zettel/protohelpers => ../proto/helpers/go\nreplace zettel/logging => ../src/logging/go\n' > "$root/src/daemon/go.mod"
    printf 'module store\nreplace zettel/proto => ../../src/proto/gen/go\nreplace zettel/logging => ../logging/go\n' > "$root/src/store/go.mod"
    printf 'module sidecar\nreplace zettel/proto => ../../../proto/gen/go\nreplace zettel/logging => ../../logging/go\n' > "$root/src/sidecar/claude/go.mod"
    printf 'module lock\nreplace zettel/logging => ../../logging/go\n' > "$root/src/shim/lock/go.mod"
    printf 'module vendorholder\nreplace zettel/logging => ../../logging/go\n' > "$root/src/shim/vendor-holder/go.mod"
    printf 'module sockethold\nreplace zettel/logging => ../logging/go\n' > "$root/src/sockethold/go.mod"
    printf 'module learn\nreplace zettel/logging => ../../../src/logging/go\n' > "$root/src/services/learn/go.mod"
    printf 'module testservice\nreplace zettel/logging => ../../../src/logging/go\nreplace zettel/proto => ../../../proto/gen/go\n' > "$root/tools/test/service/go.mod"
    echo "module logging" > "$root/src/logging/go/go.mod"
    echo "module proto" > "$root/src/proto/gen/go/go.mod"
    echo "module protohelpers" > "$root/src/proto/helpers/go/go.mod"

    # The launcher's package, as SwiftPM lists it (the swift stub).
    mkdir -p "$root/src/launcher/Sources/Zettel" "$root/src/launcher/Bundle"
    echo 'print("z")' > "$root/src/launcher/Sources/Zettel/main.swift"
    echo '// package' > "$root/src/launcher/Package.swift"
    echo '{}' > "$root/src/launcher/Package.resolved"
    echo '<plist/>' > "$root/src/launcher/Bundle/Info.plist"

    # Sources the old mtime-scanned set never looked at, and which the twelve
    # merges of 2026-09-09 landed in: the shim's tests, and the shared logging
    # module. They are real members of each system's pathspec.
    mkdir -p "$root/src/shim/claude/test"
    echo "test('x', () => {})" > "$root/src/shim/claude/test/main.test.ts"

    # node_modules present, as complete installs (the .package-lock.json a
    # finished `npm ci` writes), so the stubs are never asked to `npm install`.
    mkdir -p "$root/src/shim/claude/node_modules" \
             "$root/src/webapp/node_modules" \
             "$root/src/tree-sitter-tldr/node_modules"
    write_npm_record "$root/src/shim/claude/node_modules"
    write_npm_record "$root/src/webapp/node_modules"
    write_npm_record "$root/src/tree-sitter-tldr/node_modules"

    [ "$nogit" = "nogit" ] || commit_tree "$root"
}

# commit_tree ROOT — turn the fixture into a (fake-git) checkout. Staleness is
# read out of git, so there is nothing to assert without one.
commit_tree() {
    local root="$1"
    # Mirror the real repo, where every build output is ignored
    # (daemon/.gitignore, webapp/.gitignore, shim/.gitignore). Without this the
    # artifact a build just produced would itself make the tree "dirty" and
    # every build would read as stale forever.
    printf 'bin/\nbuild/\nlib/\ndist/\nstore/\nstubs/\nhome/\nnode_modules/\nstaging/\n*.log\nout\nerr\n.source-tree\n.generators\ninstalled.json\n' > "$root/.gitignore"
    git -C "$root" init -q
    git -C "$root" add -A
    git -C "$root" commit -qm seed
}

# commit_change ROOT PATH CONTENT MESSAGE — land a committed source change, so
# the checkout moves to a new source revision with a CLEAN working tree. This is
# the shape a merge has, and the shape the old mtime rule kept missing.
commit_change() {
    local root="$1" rel="$2" content="$3" msg="$4"
    mkdir -p "$(dirname "$root/$rel")"
    printf '%s\n' "$content" >> "$root/$rel"
    git -C "$root" add -A
    git -C "$root" commit -qm "$msg"
}

# tree_stamp_path ROOT NAME — where NAME's `.source-tree` stamp lives in a
# fixture (HOME is redirected to $root/home, so the cache bin is in-fixture).
tree_stamp_path() {
    case "$2" in
        shim)                printf '%s' "$1/src/shim/claude/dist/.source-tree" ;;
        webapp)              printf '%s' "$1/src/webapp/dist/.source-tree" ;;
        daemon)              printf '%s' "$1/src/daemon/bin/.source-tree" ;;
        *)                   printf '%s' "$1/home/Zettel Home/bin/.$2.source-tree" ;;
    esac
}

FRESH_SYSTEMS=(shim webapp daemon shim-store shim-claude-sidecar shim-lock vendor-holder)

# stamp_fresh_source_trees ROOT — record, for every system, that its artifact
# was built from exactly the revision standing in the fixture.
stamp_fresh_source_trees() {
    local root="$1" name
    for name in "${FRESH_SYSTEMS[@]}"; do
        write_source_tree "$(tree_stamp_path "$root" "$name")" \
                          "$(PATH="$root/stubs:$PATH" deploy_stamp_source_id "$name" "$root" "" || true)"
    done
}

# write_webapp_index PATH [HASH] — write an index.html shaped like the one Vite
# actually emits.
#
# THE SHAPE IS LOAD-BEARING, not decoration. build-frontend.sh takes the webapp
# BUILD ID from the content hash Vite fingerprints the entry bundle with, by
# reading the vocabulary's `webapp_entry` reference straight out of this
# file, and it FAILS THE BUILD when the reference is absent. A fixture that
# wrote a bare marker here therefore did not model a built webapp at all: it
# modelled a corrupt one, and every fixture that reached the webapp path died on
# it. Every place this harness fakes a built webapp goes through here so the
# shape can never drift in one of them again.
write_webapp_index() {
    local path="$1" hash="${2:-BuiltHash0}"
    printf '<!doctype html><html><head><script type="module" crossorigin %s></script></head><body><div id="root"></div></body></html>\n' \
           "${VOCAB_WEBAPP_ENTRY//\{hash\}/$hash}" > "$path"
}

# Fresh artifacts: built outputs PLUS the source-tree stamps saying they came
# from the revision the fixture is standing at, which is what "fresh" means now.
make_fresh_artifacts() {
    make_fresh_artifacts_files "$1"
    stamp_fresh_source_trees "$1"
}

# make_fresh_artifacts_files ROOT — the built outputs alone, in their live
# locations, without the stamps that say what they were built from.
make_fresh_artifacts_files() {
    local root="$1"
    echo built > "$root/src/shim/claude/dist/main.js"
    write_webapp_index "$root/src/webapp/dist/index.html"
    # The Go binaries are shaped as the go stub builds them (make_stubs): what
    # a build here links, so the stub's build leaves them untouched.
    fake_go_binary "$root" go1.0 "$(daemon_ldflags "$root")" > "$root/src/daemon/bin/zettel"
    mkdir -p "$root/home/Zettel Home/bin"
    local name
    for name in shim-store shim-claude-sidecar shim-lock vendor-holder; do
        fake_go_binary "$root" go1.0 "-w" > "$root/home/Zettel Home/bin/$name"
    done
}

# daemon_ldflags ROOT — the link flags build-frontend.sh links the daemon with in
# the checkout ROOT.
daemon_ldflags() { printf '%s' "-w -X 'zettel/daemon/internal/checkout.builtFrom=$1'"; }

# fake_go_binary ROOT TOOLCHAIN LDFLAGS — the bytes the go stub links in the
# fixture ROOT: the toolchain, the link flags, and a build ID over both and
# over every source file of ROOT (fake_go_inputs), as a real build ID names the
# link action that made a binary, every compiled package among its inputs. The
# stub runs this same definition.
fake_go_binary() { fake_go_link "$(fake_go_inputs "$1")" "$2" "$3"; }

# fake_go_link INPUTS TOOLCHAIN LDFLAGS — those bytes for sources already hashed.
fake_go_link() {
    local id
    id="$(printf 'toolchain=%s ldflags=%s inputs=%s\n' "$2" "$3" "$1" | fake_go_sum | cut -c1-16)"
    printf 'built\ntoolchain=%s\nldflags=%s\nbuildid=%s\n' "$2" "$3" "$id"
}

# fake_go_sum — the sha256 line of standard input, by macOS's own compiled
# program where there is one: shasum is a perl script.
fake_go_sum() {
    if [ -x /sbin/sha256sum ]; then /sbin/sha256sum
    elif command -v shasum >/dev/null 2>&1; then shasum -a 256
    else sha256sum; fi
}

# fake_go_inputs ROOT — one hash over the path and bytes of every source file
# of the fixture ROOT: everything but its git directory, its build outputs and
# stamps, and the harness's own scratch (stubs, home, staging, store, logs).
fake_go_inputs() {
    local sum=(sha256sum)
    if [ -x /sbin/sha256sum ]; then sum=(/sbin/sha256sum)
    elif command -v shasum >/dev/null 2>&1; then sum=(shasum -a 256); fi
    ( cd "$1" && find . -type f \
          -not -path './.git/*' -not -path './stubs/*' -not -path './home/*' \
          -not -path './staging/*' -not -path './store/*' -not -path '*/node_modules/*' \
          -not -path '*/bin/*' -not -path '*/dist/*' -not -name '*.log' \
          -not -name '.source-tree' -not -name '.generators' -not -name '.built-sha' \
          -not -name '.*.source-tree' -not -name '.*.built-sha' -not -name '.build-id' \
          -not -path './out' -not -path './err' -not -path './.zettel/installed.json' -print0 | LC_ALL=C sort -z |
          xargs -0 "${sum[@]}" | "${sum[@]}" | cut -c1-16 )
}

# PATH stubs for npm/go that log to $STUB_LOG and touch their artifact.
make_stubs() {
    local bindir="$1"
    mkdir -p "$bindir"
    cat > "$bindir/npm" <<'EOF'
#!/bin/bash
echo "npm $*" >> "$STUB_LOG"
# `npm ci` / `npm install` populate node_modules in the cwd (the store entry).
case "${1:-}" in
    ci|install) mkdir -p node_modules; echo installed > node_modules/.stamp; "$(dirname "$0")/write-npm-record" node_modules ;;
esac
# Emulate `npm run build` producing dist output for whichever project we're in.
if [ -d src ] && [ -f package.json ]; then
    if [ -d dist ] || mkdir -p dist; then :; fi
    if grep -q webapp <<<"$PWD" 2>/dev/null || [ -f webapp.marker ]; then :; fi
fi
# Touch the conventional artifact for the cwd project. The webapp's index.html
# carries a Vite-shaped entry-bundle reference because build-frontend.sh reads
# the build id out of it and fails the build when it is missing.
#
# The outputs follow the same redirections the real builds honor, so a staging
# run lands where build-frontend.sh pointed it: the shim's SHIM_BUILD_OUTFILE
# (build.mjs's own override) and Vite's `--outDir`.
outdir=dist prev=""
for arg in "$@"; do
    [ "$prev" = "--outDir" ] && outdir="$arg"
    prev="$arg"
done
case "$PWD" in
    *shim*)
        out="${SHIM_BUILD_OUTFILE:-dist/main.js}"
        mkdir -p "$(dirname "$out")"; echo built > "$out"
        ;;
    *webapp*)
        mkdir -p "$outdir"
        printf '<!doctype html><script type="module" crossorigin %s></script>\n' \
               "${VOCAB_WEBAPP_ENTRY//\{hash\}/${WEBAPP_ENTRY_HASH:-BuiltHash0}}" > "$outdir/index.html"
        ;;
esac
exit 0
EOF
    cat > "$bindir/go" <<'EOF'
#!/bin/bash
# `go list` is the source-set question, answered over the fixture and not
# logged: it says which files a build reads, and is no build step.
[ "${1:-}" = list ] && exec "$(dirname "$0")/go-list-stub" "$@"
# `go tool buildid <binary>` answers the build ID the stub's own build wrote
# into the binary (fake_go_binary), and fails on a file without one, as the
# real one does on a file the Go toolchain did not link. Not logged: it is a
# question, not a build step.
if [ "${1:-}" = tool ] && [ "${2:-}" = buildid ]; then
    id="$(sed -n 's/^buildid=//p' "$3" 2>/dev/null)"
    [ -n "$id" ] || exit 1
    echo "$id"
    exit 0
fi
args="$*"
[ "${1:-}" != build ] || echo "${GODEBUG:-}" >> "$(dirname "$STUB_LOG")/godebug.log"
# `go version` answers the toolchain.
if [ "${1:-}" = version ]; then
    echo "go $args" >> "$STUB_LOG"
    echo "go version ${FAKE_GO_TOOLCHAIN:-go1.0} stub/stub"
    exit 0
fi
# `go build -o <out> ./cmd/...` — grab the -o target and touch it.
out="" ldflags=""
while [ $# -gt 0 ]; do
    [ "$1" = "-o" ] && { out="$2"; shift 2; continue; }
    [ "$1" = "-ldflags" ] && { ldflags="$2"; shift 2; continue; }
    shift
done
# The testrun binary build-frontend.sh builds for the seeded typecheck is
# itself a stub: it logs its argv and runs the command after `--`, so the
# build under it runs. FAKE_GO_FAIL=testrun fails that build.
case "$out" in
    */testrun)
        echo "go $args" >> "$STUB_LOG"
        [ "${FAKE_GO_FAIL:-}" = testrun ] && exit 1
        mkdir -p "$(dirname "$out")"
        cat > "$out" <<'EOT'
#!/bin/bash
echo "testrun $* (in $PWD)" >> "$STUB_LOG"
while [ $# -gt 0 ] && [ "$1" != "--" ]; do shift; done
shift
[ -n "${FAKE_TYPECHECK_FAIL:-}" ] && exit 1
exec "$@"
EOT
        chmod +x "$out"
        exit 0
        ;;
esac
# THE REAL GO'S UP-TO-DATE RULE: a target whose build ID is the one this build
# would link (the toolchain, the link flags and the fixture's sources) is left
# untouched, logged as `go (unchanged)
# build`; any other is linked, logged as `go build`.
if [ -n "$out" ]; then
    if [ "${FAKE_GO_FAIL:-}" = build ]; then
        echo "go $args" >> "$STUB_LOG"
        echo "stub: FAKE_GO_FAIL=build" >&2
        exit 1
    fi
    binary="$("$(dirname "$0")/fake-go-binary" "$(dirname "$STUB_LOG")" "${FAKE_GO_TOOLCHAIN:-go1.0}" "$ldflags")"
    if [ -f "$out" ] && [ "$(cat "$out")" = "$binary" ]; then
        echo "go (unchanged) $args" >> "$STUB_LOG"
        exit 0
    fi
    echo "go $args" >> "$STUB_LOG"
    mkdir -p "$(dirname "$out")"
    printf '%s\n' "$binary" > "$out"
    exit 0
fi
echo "go $args" >> "$STUB_LOG"
exit 0
EOF
    {
        echo '#!/bin/bash'
        declare -f fake_go_binary fake_go_inputs fake_go_link fake_go_sum
        echo 'fake_go_binary "$@"'
    } > "$bindir/fake-go-binary"
    chmod +x "$bindir/fake-go-binary"
    # make: logs, and exits 1 when its target is FAKE_MAKE_FAIL. proto's
    # generator-id target writes FAKE_GENERATOR_ID (default generators-1) to
    # the file its GENERATOR_ID_OUT names, as the real one writes the
    # generators' identity there.
    cat > "$bindir/make" <<'EOF2'
#!/bin/bash
echo "make $*" >> "$STUB_LOG"
for arg in "$@"; do
    [ -n "${FAKE_MAKE_FAIL:-}" ] && [ "$arg" = "$FAKE_MAKE_FAIL" ] && exit 1
done
for arg in "$@"; do
    case "$arg" in
        GENERATOR_ID_OUT=*) printf '%s\n' "${FAKE_GENERATOR_ID:-generators-1}" > "${arg#GENERATOR_ID_OUT=}" ;;
    esac
done
exit 0
EOF2
    chmod +x "$bindir/npm" "$bindir/go" "$bindir/make"
    install_source_set_stubs "$bindir"
    install_npm_record "$bindir"
}

run_script() {
    # run_script ROOT [args...] — invoke the copied script with stubs on PATH and
    # the shared dep store pointed at STORE (default: ROOT's own throwaway store).
    local root="$1"; shift
    STUB_LOG="$root/stub.log" \
        ZETTEL_NODE_STORE="${STORE:-$root/store}" \
        ZETTEL_WORKTREE_ROOTS="${WORKTREE_ROOTS:-}" \
        ZETTEL_NODE_STORE_GRACE_MINS="${GRACE_MINS:-60}" \
        HOME="$root/home" ZETTEL_HOME="$root/home/Zettel Home" \
        PATH="$root/stubs:$PATH" \
        "${SCRIPT_BASH:-bash}" "$root/tools/build/build-frontend.sh" "$@"
}

# --- gc helpers -------------------------------------------------------------

# store_key_of MANIFEST — mirror build-frontend.sh's store_key so a test can
# name the entry a given lockfile keys.
store_key_of() {
    { shasum -a 256 "$1" 2>/dev/null || sha256sum "$1"; } | cut -c1-16
}

# seed_entry STORE NAME [KB] — create a populated store entry, optionally with
# bulk so the size reporting has something to report.
seed_entry() {
    local store="$1" name="$2" kb="${3:-0}"
    mkdir -p "$store/$name/node_modules"
    : > "$store/$name/node_modules/.package-lock.json"
    if [ "$kb" -gt 0 ]; then
        dd if=/dev/zero of="$store/$name/node_modules/blob" bs=1024 count="$kb" 2>/dev/null
    fi
    return 0
}

# age_entries STORE — backdate every entry past any plausible grace window, so
# a test exercises the REFERENCE rules rather than the age rule.
age_entries() {
    local e
    for e in "$1"/*; do
        [ -d "$e" ] && touch -t 202001010000 "$e"
    done
    return 0
}

# --- Test 1: all fresh -> nothing rebuilt ----------------------------------
t_all_fresh() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_fresh_tree "$root"
    : > "$root/stub.log"
    run_script "$root" >/dev/null
    if [ ! -s "$root/stub.log" ]; then
        pass "all-fresh: no build tool invoked"
    else
        fail "all-fresh: no build tool invoked" "stub.log: $(cat "$root/stub.log")"
    fi
    rm -rf "$root"
}

# --- Test 2: one stale source -> only that artifact rebuilt -----------------
t_one_stale() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_fresh_tree "$root"
    : > "$root/stub.log"
    commit_change "$root" src/shim/claude/src/main.ts "export const b = 2" "edit shim"
    # Shim is now stale; the other artifacts remain fresh.
    run_script "$root" >/dev/null
    local log; log="$(cat "$root/stub.log")"
    if grep -q "npm" <<<"$log" && ! grep -q "^go " <<<"$log"; then
        pass "one-stale: only shim (npm) rebuilt, daemon (go) skipped"
    else
        fail "one-stale: only shim rebuilt" "stub.log: $log"
    fi
    rm -rf "$root"
}

# --- Test 3: missing artifact -> rebuilt ------------------------------------
t_missing_artifact() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_fresh_tree "$root"
    : > "$root/stub.log"
    rm -f "$root/src/daemon/bin/zettel"   # daemon artifact gone
    run_script "$root" daemon >/dev/null
    if grep -q "^go build" "$root/stub.log"; then
        pass "missing-artifact: absent daemon binary triggers go build"
    else
        fail "missing-artifact: daemon rebuilt" "stub.log: $(cat "$root/stub.log")"
    fi
    rm -rf "$root"
}

# --- Test 4: --force -> rebuild despite fresh -------------------------------
t_force() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_fresh_tree "$root"
    : > "$root/stub.log"
    run_script "$root" --force daemon >/dev/null
    # --force runs the go command whatever the stamps say; the go command then
    # leaves a binary that is already what it would link untouched (the stub
    # logs that `go (unchanged) build`), exactly as the real one does.
    if grep -Eq "^go (\(unchanged\) )?build " "$root/stub.log"; then
        pass "force: fresh daemon still rebuilt under --force"
    else
        fail "force: fresh daemon still rebuilt under --force" "stub.log: $(cat "$root/stub.log")"
    fi
    rm -rf "$root"
}

# --- Test 5: absent node_modules -> store populated once, symlinked in --------
t_deps_linked_from_store() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_fresh_tree "$root"
    : > "$root/stub.log"
    rm -rf "$root/src/webapp/node_modules"
    run_script "$root" deps >/dev/null
    if [ -L "$root/src/webapp/node_modules" ] && [ -d "$root/src/webapp/node_modules" ] &&
           grep -q "npm install" "$root/stub.log"; then
        pass "deps: absent node_modules is installed once in the store and symlinked"
    else
        fail "deps: node_modules symlinked at store" "stub.log: $(cat "$root/stub.log")"
    fi
    scrap "$root"
}

t_deps_links_every_npm_package() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_fresh_tree "$root"
    rm -rf "$root/src/shim/claude/node_modules" "$root/src/webapp/node_modules" "$root/src/tree-sitter-tldr/node_modules"
    run_script "$root" deps >/dev/null 2>&1
    local bad="" dir
    local pair name
    for pair in src/shim/claude:shim src/webapp:webapp src/tree-sitter-tldr:tree-sitter-tldr; do
        dir="${pair%:*}" name="${pair#*:}"
        case "$(readlink "$root/$dir/node_modules")" in
            "$root/store/$name-"*/node_modules) ;;
            *) bad="$bad $dir" ;;
        esac
    done
    if [ -z "$bad" ]; then
        pass "deps: every npm package's node_modules is linked into the store"
    else
        fail "deps: every npm package's node_modules is linked into the store" "unlinked:$bad"
    fi
    scrap "$root"
}

# --- Test 6: a second worktree reuses the store without reinstalling ----------
t_deps_store_shared_across_worktrees() {
    local store; store="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")/store"
    local first; first="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    local second; second="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_fresh_tree "$first"
    make_fresh_tree "$second"
    rm -rf "$first/src/webapp/node_modules" "$second/src/webapp/node_modules"
    : > "$first/stub.log"; : > "$second/stub.log"
    STORE="$store" run_script "$first" deps >/dev/null
    STORE="$store" run_script "$second" deps >/dev/null
    # The second worktree CHECKS the entry (`npm ls` inside it: the self-healing
    # store judges an entry by its lockfile, not by a directory existing) and
    # installs nothing.
    if [ -d "$second/src/webapp/node_modules" ] && ! grep -qE "npm (ci|install)" "$second/stub.log"; then
        pass "deps: second worktree links the populated store, no reinstall"
    else
        fail "deps: second worktree reuses store" "stub.log: $(cat "$second/stub.log")"
    fi
    scrap "$first" "$second" "$store"
}

# --- Test 7: a lockfile change keys a fresh store entry -----------------------
t_deps_lockfile_change_rekeys_store() {
    local store; store="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")/store"
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_fresh_tree "$root"
    rm -rf "$root/src/webapp/node_modules"
    echo '{"lockfileVersion":3,"packages":{}}' > "$root/src/webapp/package-lock.json"
    STORE="$store" run_script "$root" deps >/dev/null
    rm -f "$root/src/webapp/node_modules"
    echo '{"lockfileVersion":3,"packages":{"x":{}}}' > "$root/src/webapp/package-lock.json"
    : > "$root/stub.log"
    STORE="$store" run_script "$root" deps >/dev/null
    if [ "$(find "$store" -maxdepth 1 -name 'webapp-*' | wc -l)" -eq 2 ] &&
           grep -q "npm ci" "$root/stub.log"; then
        pass "deps: changed lockfile keys a second store entry"
    else
        fail "deps: lockfile change rekeys store" "entries: $(find "$store" -maxdepth 1 -name 'webapp-*')"
    fi
    scrap "$root" "$store"
}

# --- Test 8: gc collects a stranded entry, keeps the referenced one ----------
t_gc_collects_stranded_keeps_referenced() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    local store="$root/store"
    make_fresh_tree "$root"
    echo '{"lockfileVersion":3,"packages":{"live":{}}}' > "$root/src/webapp/package-lock.json"
    local live
    live="webapp-$(store_key_of "$root/src/webapp/package-lock.json")"
    seed_entry "$store" "$live" 64
    seed_entry "$store" "webapp-deadbeefdeadbeef" 512
    age_entries "$store"

    WORKTREE_ROOTS="$root" run_script "$root" gc >"$root/gc.log" 2>&1

    if [ -d "$store/$live" ] && [ ! -d "$store/webapp-deadbeefdeadbeef" ]; then
        pass "gc: stranded entry collected, referenced entry kept"
    else
        fail "gc: stranded collected / referenced kept" "$(cat "$root/gc.log")"
    fi
    scrap "$root"
}

# --- Test 9: an entry referenced only by a SYMLINK survives -------------------
# The safety-critical case: a worktree whose lockfile changed but which has not
# rebuilt is still POINTING at the old entry. Hashing the current lockfile alone
# would delete the deps out from under it.
t_gc_protects_symlink_target() {
    local root spelling bad=""; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    local store="$root/store"
    make_fresh_tree "$root"
    # The entry the worktree is actually USING.
    seed_entry "$store" "webapp-0000000000000000" 64
    rm -rf "$root/src/webapp/node_modules"
    # Its lockfile has since moved on to a different (not-yet-built) key.
    echo '{"lockfileVersion":3,"packages":{"moved-on":{}}}' > "$root/src/webapp/package-lock.json"
    age_entries "$store"

    # However the link spells the entry's path. A sweep changes nothing it keeps,
    # so the spellings share the store.
    for spelling in /node_modules /node_modules/ //node_modules; do
        ln -sfn "$store/webapp-0000000000000000$spelling" "$root/src/webapp/node_modules"
        WORKTREE_ROOTS="$root" run_script "$root" gc >"$root/gc.log" 2>&1
        [ -d "$store/webapp-0000000000000000" ] && [ -d "$root/src/webapp/node_modules" ] || { bad="$spelling"; break; }
    done
    if [ -z "$bad" ]; then
        pass "gc: entry referenced only by a node_modules symlink is protected"
    else
        fail "gc: symlink target protected" "link ending in $bad" "$(cat "$root/gc.log")"
    fi
    scrap "$root"
}

# --- gc protects what a moved package's old place still names ----------------
# The old place keeps only its untracked node_modules link (a running shim reads
# through it), or, in a branch from before the move, its manifests too.
t_gc_protects_retired_package_places() {
    local root place entry bad=""; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    local store="$root/store"
    make_fresh_tree "$root"
    for place in agent-shim/claude/shim webapp; do
        mkdir -p "$root/$place"
        seed_entry "$store" "linked-${place##*/}" 64
        ln -sfn "$store/linked-${place##*/}/node_modules" "$root/$place/node_modules"
    done
    age_entries "$store"

    WORKTREE_ROOTS="$root" run_script "$root" gc >"$root/gc.log" 2>&1
    for place in agent-shim/claude/shim webapp; do
        [ -d "$store/linked-${place##*/}" ] || bad="$bad link:$place"
        rm "$root/$place/node_modules"
        echo '{"lockfileVersion":3,"packages":{"old":{}}}' > "$root/$place/package-lock.json"
        seed_entry "$store" "${place##*/}-$(store_key_of "$root/$place/package-lock.json")" 64
    done
    age_entries "$store"

    WORKTREE_ROOTS="$root" run_script "$root" gc >"$root/gc.log" 2>&1
    for place in agent-shim/claude/shim webapp; do
        entry="${place##*/}-$(store_key_of "$root/$place/package-lock.json")"
        [ -d "$store/$entry" ] || bad="$bad manifest:$place"
    done

    if [ -z "$bad" ]; then
        pass "gc: entries a moved package's old place names are protected"
    else
        fail "gc: retired package places protected" "lost:$bad" "$(cat "$root/gc.log")"
    fi
    scrap "$root"
}

# --- Test 10: another worktree's lockfile protects an entry -------------------
t_gc_protects_other_worktrees() {
    local store; store="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")/store"
    local first; first="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    local second; second="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_fresh_tree "$first"
    make_fresh_tree "$second"
    echo '{"lockfileVersion":3,"packages":{"a":{}}}' > "$first/src/webapp/package-lock.json"
    echo '{"lockfileVersion":3,"packages":{"b":{}}}' > "$second/src/webapp/package-lock.json"
    local key_a key_b
    key_a="webapp-$(store_key_of "$first/src/webapp/package-lock.json")"
    key_b="webapp-$(store_key_of "$second/src/webapp/package-lock.json")"
    seed_entry "$store" "$key_a" 64
    seed_entry "$store" "$key_b" 64
    age_entries "$store"

    # Sweep from the FIRST worktree only; the second's entry must survive.
    STORE="$store" WORKTREE_ROOTS="$(printf '%s\n%s' "$first" "$second")" \
        run_script "$first" gc >"$first/gc.log" 2>&1

    if [ -d "$store/$key_a" ] && [ -d "$store/$key_b" ]; then
        pass "gc: an entry referenced by ANOTHER worktree is protected"
    else
        fail "gc: other worktree protected" "$(cat "$first/gc.log")"
    fi
    scrap "$first" "$second" "$store"
}

# --- Test 11: a held lock makes the sweep skip (concurrency guard) ------------
t_gc_skips_when_lock_held() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    local store="$root/store"
    make_fresh_tree "$root"
    seed_entry "$store" "webapp-deadbeefdeadbeef" 64
    age_entries "$store"
    # Stand in for a sweep already running in another worktree. Fresh, so the
    # stale-lock breaker must not fire.
    mkdir -p "$store/.gc.lock"

    WORKTREE_ROOTS="$root" run_script "$root" gc >"$root/gc.log" 2>&1

    if [ -d "$store/webapp-deadbeefdeadbeef" ] && grep -q "lock, skipping" "$root/gc.log"; then
        pass "gc: a held lock skips the sweep and collects nothing"
    else
        fail "gc: held lock skips sweep" "$(cat "$root/gc.log")"
    fi
    scrap "$root"
}

# --- Test 12: the lock is released so a later sweep can run ------------------
t_gc_releases_lock() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    local store="$root/store"
    make_fresh_tree "$root"
    seed_entry "$store" "webapp-deadbeefdeadbeef" 64
    seed_entry "$store" "webapp-cafecafecafecafe" 64
    age_entries "$store"

    WORKTREE_ROOTS="$root" run_script "$root" gc >/dev/null 2>&1
    # A second sweep must not find the lock still held.
    WORKTREE_ROOTS="$root" run_script "$root" gc >"$root/gc2.log" 2>&1

    if [ ! -d "$store/.gc.lock" ] && ! grep -q "lock, skipping" "$root/gc2.log"; then
        pass "gc: the sweep releases its lock"
    else
        fail "gc: lock released" "$(cat "$root/gc2.log")"
    fi
    scrap "$root"
}

# --- Test 13: --dry-run reports but deletes nothing ---------------------------
t_gc_dry_run_deletes_nothing() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    local store="$root/store"
    make_fresh_tree "$root"
    seed_entry "$store" "webapp-deadbeefdeadbeef" 512
    age_entries "$store"

    WORKTREE_ROOTS="$root" run_script "$root" gc --dry-run >"$root/gc.log" 2>&1

    if [ -d "$store/webapp-deadbeefdeadbeef" ] &&
           grep -q "WOULD collect webapp-deadbeefdeadbeef" "$root/gc.log"; then
        pass "gc: --dry-run reports the collection without performing it"
    else
        fail "gc: dry-run deletes nothing" "$(cat "$root/gc.log")"
    fi
    scrap "$root"
}

# --- Test 14: an entry inside the grace window survives -----------------------
# Guards a build in another worktree that is populating this entry right now.
t_gc_respects_grace_window() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    local store="$root/store"
    make_fresh_tree "$root"
    seed_entry "$store" "webapp-deadbeefdeadbeef" 64   # freshly created

    WORKTREE_ROOTS="$root" run_script "$root" gc -v >"$root/gc.log" 2>&1

    if [ -d "$store/webapp-deadbeefdeadbeef" ] && grep -q "grace" "$root/gc.log"; then
        pass "gc: an entry younger than the grace window is protected"
    else
        fail "gc: grace window respected" "$(cat "$root/gc.log")"
    fi
    scrap "$root"
}

# A removal that fails is said, and the sweep it is part of still ends well.
t_gc_goes_on_past_a_tree_it_cannot_remove() {
    local root rc=0; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    local store="$root/store" key stuck
    make_fresh_tree "$root"
    key="webapp-$(store_key_of "$root/src/webapp/package.json")"
    seed_repaired_entry "$store" "$key"
    seed_entry "$store" "webapp-zzzzzzzzzzzzzzzz"; age_entries "$store"
    stuck="$store/$key/.trees/old/node_modules"
    # A removal gives a read-only tree its permission back first, so only a
    # chmod that refuses makes it fail.
    touch "$stuck/file"; chmod a-w "$stuck"; seal_failing_chmod "$root/stubs"

    WORKTREE_ROOTS="$root" run_script "$root" gc >"$root/gc.log" 2>&1 || rc=$?

    if [ "$rc" -eq 0 ] && grep -q "gc: could not remove $store/$key/.trees/old" "$root/gc.log" &&
           [ ! -d "$store/webapp-zzzzzzzzzzzzzzzz" ] && [ ! -e "$store/.gc.lock" ] && grep -q "in 1 removal$" "$root/gc.log"; then
        pass "gc: a tree that cannot be removed is said, the sweep goes on, and its lock is released"
    else
        fail "gc: a tree that cannot be removed is said and the sweep goes on" "rc=$rc $(cat "$root/gc.log")"
    fi
    scrap "$root"
}

# seed_repaired_entry STORE NAME — an entry a repair has swapped: its link names
# the tree `live`, and it keeps a tree retired long ago and one retired now.
seed_repaired_entry() {
    local entry="$1/$2" tree
    for tree in live old young; do mkdir -p "$entry/.trees/$tree/node_modules"; done
    ln -s .trees/live/node_modules "$entry/node_modules"
    touch -t 202001010000 "$entry/.trees/live" "$entry/.trees/old"
}

t_gc_removes_only_old_retired_trees() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    local store="$root/store" key trees
    make_fresh_tree "$root"
    key="webapp-$(store_key_of "$root/src/webapp/package.json")"
    seed_repaired_entry "$store" "$key"

    WORKTREE_ROOTS="$root" run_script "$root" gc >"$root/gc.log" 2>&1

    trees="$(cd "$store/$key/.trees" && echo *)"
    if [ "$trees" = "live young" ] && [ -d "$store/$key/node_modules" ] &&
           grep -q "collecting $key's retired tree old" "$root/gc.log"; then
        pass "gc: a kept entry loses its trees retired over a day ago, never a younger or its live one"
    else
        fail "gc: a kept entry loses its trees retired over a day ago" "trees: $trees $(cat "$root/gc.log")"
    fi
    scrap "$root"
}

t_gc_dry_run_keeps_retired_trees() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    local store="$root/store" key
    make_fresh_tree "$root"
    key="webapp-$(store_key_of "$root/src/webapp/package.json")"
    seed_repaired_entry "$store" "$key"

    WORKTREE_ROOTS="$root" run_script "$root" gc --dry-run >"$root/gc.log" 2>&1

    if [ -d "$store/$key/.trees/old" ] && grep -q "WOULD collect $key's retired tree old" "$root/gc.log"; then
        pass "gc: --dry-run names an old retired tree and keeps it"
    else
        fail "gc: --dry-run names an old retired tree and keeps it" "$(cat "$root/gc.log")"
    fi
    scrap "$root"
}

# --- Test 15: minting a new entry triggers a sweep ---------------------------
t_gc_runs_after_minting_an_entry() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    local store="$root/store"
    make_fresh_tree "$root"
    rm -rf "$root/src/webapp/node_modules"
    echo '{"lockfileVersion":3,"packages":{"fresh":{}}}' > "$root/src/webapp/package-lock.json"
    seed_entry "$store" "webapp-deadbeefdeadbeef" 64
    age_entries "$store"

    # `deps` mints the webapp entry, which should pull the sweep in behind it.
    WORKTREE_ROOTS="$root" run_script "$root" deps >"$root/gc.log" 2>&1

    if [ ! -d "$store/webapp-deadbeefdeadbeef" ] && grep -q "gc: collecting" "$root/gc.log"; then
        pass "gc: a run that mints an entry sweeps afterwards"
    else
        fail "gc: sweep on mint" "$(cat "$root/gc.log")"
    fi
    scrap "$root"
}

# --- Test 16: a run that mints nothing does not sweep ------------------------
t_gc_not_run_when_nothing_minted() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    local store="$root/store"
    make_fresh_tree "$root"
    seed_entry "$store" "webapp-deadbeefdeadbeef" 64
    age_entries "$store"

    # Everything fresh and node_modules already present: nothing is minted, so
    # the (multi-second) enumeration must not run at all.
    WORKTREE_ROOTS="$root" run_script "$root" >"$root/gc.log" 2>&1

    if [ -d "$store/webapp-deadbeefdeadbeef" ] && ! grep -q "\[build-frontend\] gc:" "$root/gc.log"; then
        pass "gc: a run that mints nothing does not sweep"
    else
        fail "gc: no sweep without a mint" "$(cat "$root/gc.log")"
    fi
    scrap "$root"
}

# --- built-sha stamps -------------------------------------------------------

t_stamp_written_on_build() {
    local root sha; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_stubbed_tree "$root"
    sha="$(git -C "$root" rev-parse HEAD)"
    run_script "$root" daemon >/dev/null
    if [ "$(cat "$root/src/daemon/bin/.built-sha" 2>/dev/null)" = "$sha" ]; then
        pass "stamp: a build records the source revision beside its artifact"
    else
        fail "stamp: a build records the source revision beside its artifact" \
             "want=$sha got=$(cat "$root/src/daemon/bin/.built-sha" 2>/dev/null)"
    fi
    rm -rf "$root"
}

t_stamp_marks_a_dirty_tree() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_stubbed_tree "$root"
    echo "package main // edited" > "$root/src/daemon/cmd/zettel/main.go"
    run_script "$root" daemon >/dev/null
    if grep -q -- '-dirty$' "$root/src/daemon/bin/.built-sha"; then
        pass "stamp: a build off a dirty tree carries the -dirty marker"
    else
        fail "stamp: a build off a dirty tree carries the -dirty marker" \
             "stamp=$(cat "$root/src/daemon/bin/.built-sha" 2>/dev/null)"
    fi
    rm -rf "$root"
}

t_stamp_untouched_by_a_skipped_build() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_fresh_tree "$root"
    printf 'a-previous-revision\n' > "$root/src/daemon/bin/.built-sha"
    run_script "$root" daemon >/dev/null
    if [ "$(cat "$root/src/daemon/bin/.built-sha")" = "a-previous-revision" ]; then
        pass "stamp: a skipped (fresh) build leaves the existing stamp untouched"
    else
        fail "stamp: a skipped (fresh) build leaves the existing stamp untouched" \
             "stamp=$(cat "$root/src/daemon/bin/.built-sha")"
    fi
    rm -rf "$root"
}

t_no_git_leaves_no_stamp() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_tree "$root" nogit; make_stubs "$root/stubs"
    printf 'a-stale-guess\n' > "$root/src/daemon/bin/.built-sha"
    run_script "$root" daemon >/dev/null
    if [ ! -e "$root/src/daemon/bin/.built-sha" ]; then
        pass "stamp: a build outside a checkout drops the stamp rather than leaving a guess"
    else
        fail "stamp: a build outside a checkout drops the stamp rather than leaving a guess" \
             "stamp=$(cat "$root/src/daemon/bin/.built-sha")"
    fi
    rm -rf "$root"
}

# --- awkward source filenames still reach the staleness check ---------------
# A source set reaches git as one literal path per file, so these pin that a
# FILENAME's own spaces and glob metacharacters are never taken as list
# separators or expanded against the cwd on the way there.

t_stale_source_with_space_in_name() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_fresh_tree "$root"
    : > "$root/stub.log"
    # A source whose name contains a space.
    printf 'export const z = 1' > "$root/src/webapp/src/my component.ts"
    run_script "$root" webapp >/dev/null
    if grep -q npm "$root/stub.log"; then
        pass "staleness: a source filename containing a space triggers a rebuild"
    else
        fail "staleness: space in source filename" "stub.log: $(cat "$root/stub.log")"
    fi
    rm -rf "$root"
}

t_stale_source_with_glob_chars() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_fresh_tree "$root"
    : > "$root/stub.log"
    # Glob metacharacters in a source name must be taken literally, never
    # expanded against the cwd on their way to the staleness check.
    printf 'export const z = 1' > "$root/src/webapp/src/a[1]*.ts"
    run_script "$root" webapp >/dev/null
    if grep -q npm "$root/stub.log"; then
        pass "staleness: a source filename with glob metacharacters triggers a rebuild"
    else
        fail "staleness: glob chars in source filename" "stub.log: $(cat "$root/stub.log")"
    fi
    rm -rf "$root"
}

# An UNDETERMINABLE source set is stale, never fresh. Outside a checkout there
# is no revision to compare against, and answering "fresh" there is how a build
# talks itself out of work it owes — the artifact and its stamp could have come
# from anywhere.
t_undeterminable_source_set_rebuilds() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_tree "$root" nogit; make_stubs "$root/stubs"; make_fresh_artifacts "$root"
    : > "$root/stub.log"
    if run_script "$root" webapp >/dev/null 2>&1; then
        if grep -q "npm run build" "$root/stub.log"; then
            pass "staleness: a source set that cannot be determined rebuilds rather than skipping"
        else
            fail "staleness: undeterminable source set rebuilds" \
                 "stub.log: $(cat "$root/stub.log")"
        fi
    else
        fail "staleness: undeterminable source set rebuilds" "script exited non-zero"
    fi
    rm -rf "$root"
}

t_services_fresh_then_shared_dependency_stales_both() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_fresh_tree "$root"
    : > "$root/stub.log"
    run_script "$root" store sidecar >/dev/null
    if [ -s "$root/stub.log" ]; then
        fail "services: fresh installed binaries skip go build" \
             "stub.log: $(cat "$root/stub.log")"
        rm -rf "$root"
        return
    fi
    commit_change "$root" src/proto/gen/go/proto.go "// regenerated" "regen proto"
    run_script "$root" store sidecar >/dev/null
    if [ "$(grep -c '^go build' "$root/stub.log")" -eq 2 ]; then
        pass "services: shared proto edit rebuilds store and sidecar"
    else
        fail "services: shared proto edit rebuilds both" \
             "stub.log: $(cat "$root/stub.log")"
    fi
    rm -rf "$root"
}

t_services_shared_logging_edit_rebuilds_both() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_fresh_tree "$root"
    : > "$root/stub.log"
    run_script "$root" store sidecar >/dev/null
    if [ -s "$root/stub.log" ]; then
        fail "services: fresh installed binaries skip go build (logging case)" \
             "stub.log: $(cat "$root/stub.log")"
        rm -rf "$root"
        return
    fi
    commit_change "$root" src/logging/go/timestamp.go "// rotated" "edit logging"
    run_script "$root" store sidecar >/dev/null
    if [ "$(grep -c '^go build' "$root/stub.log")" -eq 2 ]; then
        pass "services: shared logging edit rebuilds store and sidecar"
    else
        fail "services: shared logging edit rebuilds both" \
             "stub.log: $(cat "$root/stub.log")"
    fi
    rm -rf "$root"
}

t_services_missing_shared_source_fails_loudly() {
    local root rc; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_fresh_tree "$root"
    rm -rf "$root/src/proto/gen/go"
    set +e
    run_script "$root" store >"$root/out" 2>"$root/err"
    rc=$?
    set -e
    if [ "$rc" -ne 0 ] \
       && grep -q "required Go source directory missing" "$root/err"; then
        pass "services: missing shared source directory fails loudly"
    else
        fail "services: missing shared source directory fails loudly" \
             "rc=$rc stderr: $(cat "$root/err")"
    fi
    rm -rf "$root"
}

# The daemon compiles against the generated proto module, so a regenerated
# binding must stale src/daemon/bin/zettel even though it lives outside
# src/daemon/.
t_daemon_shared_proto_edit_rebuilds() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_fresh_tree "$root"
    : > "$root/stub.log"
    run_script "$root" daemon >/dev/null
    if [ -s "$root/stub.log" ]; then
        fail "daemon: a fresh binary skips go build" \
             "stub.log: $(cat "$root/stub.log")"
        rm -rf "$root"
        return
    fi
    commit_change "$root" src/proto/gen/go/proto.go "// regenerated" "regen proto"
    run_script "$root" daemon >/dev/null
    if [ "$(grep -c '^go build' "$root/stub.log")" -eq 1 ]; then
        pass "daemon: a regenerated proto binding rebuilds the daemon"
    else
        fail "daemon: a regenerated proto binding rebuilds the daemon" \
             "stub.log: $(cat "$root/stub.log")"
    fi
    rm -rf "$root"
}

# --- the shim bundle carries the SAME revision its stamp records ------------
# The daemon's stale-shim refresh compares the two, so a build that baked one
# value and stamped another would bounce healthy shims forever.
t_shim_bundle_and_stamp_share_one_revision() {
    local root sha baked stamped; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_stubbed_tree "$root"
    # An npm stub that records the revision the build handed the bundler.
    cat > "$root/stubs/npm" <<'EOF'
#!/bin/bash
echo "npm $*" >> "$STUB_LOG"
case "${1:-}" in
    ci|install) mkdir -p node_modules; echo installed > node_modules/.stamp; "$(dirname "$0")/write-npm-record" node_modules ;;
esac
case "$PWD" in
    *shim*)   mkdir -p dist; printf '%s' "${SHIM_BUILD_SHA:-unset}" > dist/main.js ;;
    *webapp*)
        mkdir -p dist
        printf '<!doctype html><script type="module" crossorigin %s></script>\n' \
               "${VOCAB_WEBAPP_ENTRY//\{hash\}/${WEBAPP_ENTRY_HASH:-BuiltHash0}}" > dist/index.html
        ;;
esac
exit 0
EOF
    chmod +x "$root/stubs/npm"
    sha="$(git -C "$root" rev-parse HEAD)"
    run_script "$root" shim >/dev/null
    baked="$(cat "$root/src/shim/claude/dist/main.js" 2>/dev/null || echo MISSING)"
    stamped="$(cat "$root/src/shim/claude/dist/.built-sha" 2>/dev/null || echo MISSING)"
    if [ "$baked" = "$sha" ] && [ "$stamped" = "$sha" ]; then
        pass "shim: the bundle is baked with the same revision the stamp records"
    else
        fail "shim: the bundle is baked with the same revision the stamp records" \
             "want=$sha baked=$baked stamped=$stamped"
    fi
    rm -rf "$root"
}

# --- editing build.mjs stales the shim --------------------------------------
# build.mjs is the build DEFINITION — it is what injects the build identity —
# so a change to it must rebuild the bundle even though it lives outside src/.
t_build_mjs_stales_the_shim() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_fresh_tree "$root"
    : > "$root/stub.log"
    commit_change "$root" src/shim/claude/build.mjs "// bundler tweak" "edit build.mjs"
    run_script "$root" shim >/dev/null
    if grep -q "npm run build" "$root/stub.log"; then
        pass "shim: a build.mjs edit stales the bundle"
    else
        fail "shim: a build.mjs edit stales the bundle" "no rebuild was triggered"
    fi
    rm -rf "$root"
}

# --- the webapp build id is the entry bundle's own content hash --------------
# The webview's URL carries this value, so a build that did not record it leaves
# the artifact standing beside it unaddressable.
t_webapp_build_id_is_the_entry_hash() {
    local root got; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_stubbed_tree "$root"
    WEBAPP_ENTRY_HASH=CafeBabe01 run_script "$root" webapp >/dev/null
    got="$(cat "$root/src/webapp/dist/.build-id" 2>/dev/null || echo MISSING)"
    if [ "$got" = "CafeBabe01" ]; then
        pass "webapp: the build id is the entry bundle's content hash"
    else
        fail "webapp: the build id is the entry bundle's content hash" \
             "want=CafeBabe01 got=$got"
    fi
    rm -rf "$root"
}

# A SKIPPED build still owes the id: the artifact standing there is the one the
# webview must address, and a stamp missing beside it leaves that address
# unbuildable.
t_webapp_build_id_written_by_a_skipped_build() {
    local root got; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_fresh_tree "$root"
    write_webapp_index "$root/src/webapp/dist/index.html" FreshHash7
    : > "$root/stub.log"
    run_script "$root" webapp >/dev/null
    got="$(cat "$root/src/webapp/dist/.build-id" 2>/dev/null || echo MISSING)"
    if [ "$got" = "FreshHash7" ] && ! grep -q "npm run build" "$root/stub.log"; then
        pass "webapp: a skipped build still stamps the build id"
    else
        fail "webapp: a skipped build still stamps the build id" \
             "want=FreshHash7 got=$got stubs=$(cat "$root/stub.log")"
    fi
    rm -rf "$root"
}

# An index.html with no entry reference is a CORRUPT artifact, not a buildable
# one. Continuing past it would deploy a webapp whose url addresses nothing.
t_webapp_build_id_missing_entry_fails_loudly() {
    local root out rc; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_fresh_tree "$root"
    echo "no entry bundle here" > "$root/src/webapp/dist/index.html"
    set +e
    out="$(run_script "$root" webapp 2>&1)"
    rc=$?
    set -e
    if [ "$rc" -ne 0 ] && grep -q "FAILED to read the entry bundle hash" <<<"$out"; then
        pass "webapp: an index.html with no entry bundle fails the build loudly"
    else
        fail "webapp: an index.html with no entry bundle fails the build loudly" \
             "rc=$rc out=$out"
    fi
    rm -rf "$root"
}

# --- the shim's helpers ----------------------------------------------------
# The shim spawns shim-lock for every kernel claim and vendor-holder for every
# vendor child, and starts no session without either, which is why both are in
# the DEFAULT target set while the two launchd services are not. Both halves are
# asserted for each: that a default run builds it, and that it installs beside
# shim-store.
t_shim_helper_is_in_the_default_target_set() {
    local target="$1" name="$2" root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_fresh_tree "$root"
    : > "$root/stub.log"
    commit_change "$root" "src/shim/$target/main.go" "// tweak" "edit $name"
    run_script "$root" >/dev/null
    if grep -q "$name" "$root/stub.log"; then
        pass "$target: a default run rebuilds a stale $name"
    else
        fail "$target: a default run rebuilds a stale $name" \
             "stub.log: $(cat "$root/stub.log")"
    fi
    rm -rf "$root"
}

t_shim_helper_installs_beside_shim_store() {
    local target="$1" name="$2" root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_stubbed_tree "$root"
    run_script "$root" "$target" >/dev/null
    if [ -f "$root/home/Zettel Home/bin/$name" ]; then
        pass "$target: installs into Zettel's home, beside shim-store"
    else
        fail "$target: installs into Zettel's home" \
             "stub.log: $(cat "$root/stub.log")"
    fi
    rm -rf "$root"
}

# --- staleness is a SOURCE REVISION question, not an mtime question ---------
#
# These four are the 2026-09-09 deploy defect, pinned from both ends. Twelve
# merges landed into master; build-frontend judged the shim bundle and the
# webapp dist fresh and skipped both, and the readiness gate then reported the
# shim three commits behind and the webapp four — a state only `--force` could
# clear. Two independent causes, one per pair below.

# CAUSE 1: the source set was narrower than the one the gate measures. The shim
# scanned `shim/src` plus a few manifests; the merges touched code the shim
# does compile from. A target's source set is now the files its build reads
# (lib-deploy-stamp.sh), the same set the gate measures, so what the build
# reads is never outside it, and what it does not read is never inside.
t_committed_change_in_the_shim_sources_stales_the_shim() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_fresh_tree "$root"
    : > "$root/stub.log"
    commit_change "$root" src/shim/claude/src/main.ts \
                  "export const x = 2" "feat(shim): another case"
    run_script "$root" shim >/dev/null
    if grep -q "npm run build" "$root/stub.log"; then
        pass "staleness: a committed change under shim/src stales the shim bundle"
    else
        fail "staleness: a committed change under shim/src stales the shim bundle" \
             "stub.log: $(cat "$root/stub.log")"
    fi
    rm -rf "$root"
}

# The shim's tests are no input of its bundle: a landing that only adds a test
# case must not rebuild it.
t_committed_change_under_shim_test_keeps_the_shim_fresh() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_fresh_tree "$root"
    : > "$root/stub.log"
    commit_change "$root" src/shim/claude/test/main.test.ts \
                  "test('y', () => {})" "test(shim): another case"
    run_script "$root" shim >/dev/null
    if [ ! -s "$root/stub.log" ]; then
        pass "staleness: a committed change under shim/test leaves the shim bundle fresh"
    else
        fail "staleness: a committed change under shim/test leaves the shim bundle fresh" \
             "stub.log: $(cat "$root/stub.log")"
    fi
    rm -rf "$root"
}

# The shared Go logging module is compiled into the daemon, and no part of the
# webapp's build reads it: a change there stales the daemon and leaves the
# webapp fresh.
t_committed_change_in_shared_logging_stales_the_daemon_not_the_webapp() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_fresh_tree "$root"
    : > "$root/stub.log"
    commit_change "$root" src/logging/go/timestamp.go \
                  "// size-capped with N generations" "feat(logging): rotate"
    run_script "$root" webapp daemon >/dev/null
    if grep -q "^go build" "$root/stub.log" && ! grep -q "npm run build" "$root/stub.log"; then
        pass "staleness: a committed change to shared Go logging stales the daemon and leaves the webapp fresh"
    else
        fail "staleness: a committed change to shared Go logging stales the daemon and leaves the webapp fresh" \
             "stub.log: $(cat "$root/stub.log")"
    fi
    rm -rf "$root"
}

# CAUSE 2: an mtime is wall-clock metadata, not content. A checkout, a rebase,
# or a copy can hand a genuinely changed file an mtime OLDER than the artifact,
# and the prerequisite-newer-than-target rule then calls it fresh forever.
t_older_mtime_source_change_still_rebuilds() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_fresh_tree "$root"
    : > "$root/stub.log"
    commit_change "$root" src/daemon/cmd/zettel/main.go \
                  "// changed" "fix(daemon): a real change"
    # Backdate the changed source far behind the artifact. Under the old rule
    # this made the daemon read as fresh; under a revision comparison the
    # timestamp is not consulted at all.
    touch -t 200001010000 "$root/src/daemon/cmd/zettel/main.go"
    run_script "$root" daemon >/dev/null
    if grep -q "^go build" "$root/stub.log"; then
        pass "staleness: a source change with an OLDER mtime than the artifact still rebuilds"
    else
        fail "staleness: a source change with an OLDER mtime than the artifact still rebuilds" \
             "stub.log: $(cat "$root/stub.log")"
    fi
    rm -rf "$root"
}

# The converse, and the reason the rule can be trusted to skip: a tree that has
# not moved is not rebuilt, however the artifact's timestamps look.
t_unchanged_tree_skips_even_with_an_older_artifact() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_fresh_tree "$root"
    : > "$root/stub.log"
    # An artifact older than every source: stale under the mtime rule, fresh
    # under a revision comparison, and fresh is the honest answer — nothing
    # about the source has changed.
    touch -t 200001010000 "$root/src/daemon/bin/zettel"
    run_script "$root" daemon >/dev/null
    if [ ! -s "$root/stub.log" ]; then
        pass "staleness: an unchanged source revision skips the build"
    else
        fail "staleness: an unchanged source revision skips the build" \
             "stub.log: $(cat "$root/stub.log")"
    fi
    rm -rf "$root"
}

# A dirty working tree always rebuilds. A source-tree id is anchored to
# committed content and cannot describe an uncommitted edit, so the only honest
# answer while one is outstanding is to build.
t_dirty_tree_always_rebuilds() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_fresh_tree "$root"
    : > "$root/stub.log"
    printf '// uncommitted\n' >> "$root/src/daemon/cmd/zettel/main.go"
    run_script "$root" daemon >/dev/null
    if grep -q "^go build" "$root/stub.log"; then
        pass "staleness: an uncommitted edit under the system's sources rebuilds"
    else
        fail "staleness: an uncommitted edit under the system's sources rebuilds" \
             "stub.log: $(cat "$root/stub.log")"
    fi
    rm -rf "$root"
}

# A committed change OUTSIDE the system's pathspec leaves it alone. Without
# this, a shared staleness rule would just rebuild everything on every commit
# and the skip would be worthless.
t_change_outside_the_pathspec_leaves_the_system_fresh() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_fresh_tree "$root"
    : > "$root/stub.log"
    commit_change "$root" src/webapp/src/main.ts "export const w = 2" "feat(webapp): edit"
    run_script "$root" daemon >/dev/null
    if [ ! -s "$root/stub.log" ]; then
        pass "staleness: a commit outside the system's pathspec leaves it fresh"
    else
        fail "staleness: a commit outside the system's pathspec leaves it fresh" \
             "stub.log: $(cat "$root/stub.log")"
    fi
    rm -rf "$root"
}

# A daemon acts on the deploy config its own binary carries, so a config change
# stales the daemon.
t_committed_lifecycle_config_change_stales_the_daemon() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_fresh_tree "$root"
    : > "$root/stub.log"
    mkdir -p "$root/.zettel"
    commit_change "$root" .zettel/lifecycle.yaml "deploy_checks: {}" "lifecycle: deploy checks"
    run_script "$root" daemon >/dev/null
    if grep -q "go build" "$root/stub.log"; then
        pass "staleness: a committed deploy config change stales the daemon"
    else
        fail "staleness: a committed deploy config change stales the daemon" \
             "stub.log: $(cat "$root/stub.log")"
    fi
    rm -rf "$root"
}

# --- the deploy config the daemon carries -------------------------------------
#
# These cases run the REAL go command: whether an overlay embeds a file, and
# whether the build ID follows its bytes, is go's to answer, not a stub's.

# config_tree ROOT [CONFIG] — a committed fixture whose daemon module holds the
# repository's real builtconfig package and a ./cmd/zettel that prints what the
# binary carries (`none` when it carries nothing), with the real go command on
# the script's PATH. CONFIG, when given, is its .zettel/lifecycle.yaml.
config_tree() {
    local root="$1"
    make_tree "$root" nogit; make_stubs "$root/stubs"
    : > "$root/stub.log"
    # The script runs under a fixture HOME, where go would start an empty
    # build cache and compile the standard library again.
    printf '#!/usr/bin/env bash\nexport GOCACHE=%q GOWORK=off GOFLAGS=\nexec %q "$@"\n' \
        "$(go env GOCACHE)" "$(command -v go)" > "$root/stubs/go"
    mkdir -p "$root/src/daemon/internal/builtconfig"
    cp "$THIS_DIR/../../src/daemon/internal/builtconfig/"*.go "$root/src/daemon/internal/builtconfig/"
    printf 'module zettel/daemon\n\ngo 1.23.0\n' > "$root/src/daemon/go.mod"
    cat > "$root/src/daemon/cmd/zettel/main.go" <<'EOF'
package main

import (
	"os"

	"zettel/daemon/internal/builtconfig"
)

func main() {
	config, carried := builtconfig.Lifecycle()
	if !carried {
		config = []byte("none")
	}
	os.Stdout.Write(config)
}
EOF
    if [ $# -gt 1 ]; then
        mkdir -p "$root/.zettel"
        printf '%s\n' "$2" > "$root/.zettel/lifecycle.yaml"
    fi
    commit_tree "$root"
}

# The path holds a space and a quote, which the overlay's JSON must escape.
t_the_built_daemon_carries_the_lifecycle_config() {
    local base root log carried dirt; base="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"; root="$base/a \"b"
    mkdir "$root"; config_tree "$root" 'deploy_checks: {}'
    log="$(run_script "$root" daemon 2>&1)" || true
    carried="$("$root/src/daemon/bin/zettel" 2>&1)" || true
    dirt="$(git -C "$root" status --porcelain)"
    if [ "$carried" = 'deploy_checks: {}' ] && [ -z "$dirt" ]; then
        pass "config: the built daemon carries the deploy config, and the source tree gains no file"
    else
        fail "config: the built daemon carries the deploy config, and the source tree gains no file" \
             "carried: $carried" "dirt: $dirt" "log: $log"
    fi
    rm -rf "$base"
}

t_a_daemon_of_a_repository_with_no_config_carries_none() {
    local root log carried; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    config_tree "$root"
    # Under the bash every Mac ships (3.2), which refuses an empty array's
    # expansion: there is no flag to add.
    log="$(SCRIPT_BASH=/bin/bash run_script "$root" daemon 2>&1)" || true
    carried="$("$root/src/daemon/bin/zettel" 2>&1)" || true
    if [ "$carried" = none ] && grep -q 'daemon: carries no deploy config' <<<"$log"; then
        pass "config: a repository with no deploy config builds a daemon that says it carries none"
    else
        fail "config: a repository with no deploy config builds a daemon that says it carries none" "carried: $carried" "log: $log"
    fi
    rm -rf "$root"
}

# The build ID alone must decline the installed daemon, so its source-tree stamp
# is made to say it is current.
t_out_reuse_declines_a_daemon_carrying_another_config() {
    local root out same changed; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"; STAGING_ROOT="$root"
    out="$root/staging"
    config_tree "$root" 'deploy_checks: {}'
    run_script "$root" daemon >/dev/null
    same="$(SCRIPT_BASH=/bin/bash run_script "$root" --out "$out/same" daemon 2>&1)" || true
    commit_change "$root" .zettel/lifecycle.yaml 'queue_drained: []' "lifecycle: drained"
    write_source_tree "$root/src/daemon/bin/.source-tree" "$(fake_source_tree daemon)"
    changed="$(SCRIPT_BASH=/bin/bash run_script "$root" --out "$out/changed" daemon 2>&1)" || true
    if [ "$(outcome_of "$same" daemon)" = reused ] && [ "$(outcome_of "$changed" daemon)" = built ] &&
           grep -q 'the installed artifact is not what a build here would make' <<<"$changed" &&
           [ "$("$out/same/daemon/bin/zettel")" = 'deploy_checks: {}' ] &&
           [ "$("$out/changed/daemon/bin/zettel")" = "$(cat "$root/.zettel/lifecycle.yaml")" ] &&
           [ "$("$root/src/daemon/bin/zettel")" = 'deploy_checks: {}' ]; then
        pass "config: an installed daemon is reused while the config stands, and its build ID declines it once the config changed"
    else
        fail "config: an installed daemon is reused while the config stands, and its build ID declines it once the config changed" \
             "unchanged: $same" "changed: $changed"
    fi
    rm -rf "$root"
}

t_a_build_that_claims_a_config_it_lacks_does_not_compile() {
    local root log rc=0; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    config_tree "$root" 'deploy_checks: {}'
    log="$(cd "$root/src/daemon" && "$root/stubs/go" build -tags zettel_built_config -o "$root/out" ./cmd/zettel 2>&1)" || rc=$?
    if [ "$rc" -ne 0 ] && grep -q 'lifecycle.yaml: no matching files found' <<<"$log"; then
        pass "config: a tagged build with no overlay is refused by the compiler"
    else
        fail "config: a tagged build with no overlay is refused by the compiler" "exit $rc" "$log"
    fi
    rm -rf "$root"
}

# A daemon built before the config moved into the binary reads
# src/daemon/bin/lifecycle.yaml at every use, for as long as it hands over, and so
# does one a rollback brings back: no build may touch that file.
t_no_build_touches_the_snapshot_an_older_daemon_reads() {
    local root snapshot; root="$(new_staging_root)"; snapshot="$root/src/daemon/bin/lifecycle.yaml"
    printf 'older\n' > "$snapshot"
    run_script "$root" daemon >/dev/null
    run_script "$root" --out "$root/staging" daemon >/dev/null
    mkdir -p "$root/.zettel"; printf 'deploy_checks: {}\n' > "$root/.zettel/lifecycle.yaml"
    run_script "$root" --force daemon >/dev/null
    if [ "$(cat "$snapshot" 2>&1)" = older ] && [ ! -e "$root/staging/daemon/bin/lifecycle.yaml" ]; then
        pass "config: no build writes, replaces or removes the snapshot an older daemon still reads"
    else
        fail "config: no build writes, replaces or removes the snapshot an older daemon still reads" "snapshot: $(cat "$snapshot" 2>&1)"
    fi
    rm -rf "$root"
}

# The stamp is what makes the skip possible, so a build must leave one behind.
t_build_records_the_source_tree_stamp() {
    local root recorded expected; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_stubbed_tree "$root"
    run_script "$root" daemon >/dev/null
    recorded="$(cat "$root/src/daemon/bin/.source-tree" 2>/dev/null || echo MISSING)"
    expected="$(PATH="$root/stubs:$PATH" deploy_stamp_source_id daemon "$root" "")"
    if [ "$recorded" = "$expected" ]; then
        pass "stamp: a build records the source-tree id its artifact came from"
    else
        fail "stamp: a build records the source-tree id its artifact came from" \
             "want=$expected got=$recorded"
    fi
    rm -rf "$root"
}


# --- -buildvcs=false on every go build ---------------------------------------
# The deploy decides staleness by each binary's CONTENT HASH, and Go's default
# VCS stamping embeds the commit and dirty flag, so without the flag every
# commit would change every binary and bounce every service for nothing.

# go_builds_all_pass FLAG LOG — true when LOG records at least one go build and
# every one of them carried FLAG.
go_builds_all_pass() {
    local flag="$1" log="$2"
    grep -q '^go build' "$log" || return 1
    ! grep '^go build' "$log" | grep -v -- " $flag " >/dev/null
}

t_in_place_go_builds_pass_buildvcs_false() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_stubbed_tree "$root"
    : > "$root/stub.log"
    run_script "$root" daemon store sidecar lock >/dev/null
    if [ "$(grep -c '^go build' "$root/stub.log")" -eq 4 ] &&
           go_builds_all_pass -buildvcs=false "$root/stub.log"; then
        pass "buildvcs: every in-place go build passes -buildvcs=false"
    else
        fail "buildvcs: every in-place go build passes -buildvcs=false" \
             "stub.log: $(cat "$root/stub.log")"
    fi
    rm -rf "$root"
}

# --- -trimpath on every go build, and the daemon's checkout stamp -------------
# Without -trimpath Go keys each compiled package on its absolute directory, so
# every worktree caches its own copy of every package. -trimpath removes the
# source paths the daemon once found its checkout by, so its build stamps the
# checkout instead, under the symbol zettel/daemon/internal/checkout declares.

t_in_place_go_builds_pass_trimpath() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_stubbed_tree "$root"
    : > "$root/stub.log"
    run_script "$root" daemon store sidecar lock >/dev/null
    if [ "$(grep -c '^go build' "$root/stub.log")" -eq 4 ] &&
           go_builds_all_pass -trimpath "$root/stub.log"; then
        pass "trimpath: every in-place go build passes -trimpath"
    else
        fail "trimpath: every in-place go build passes -trimpath" \
             "stub.log: $(cat "$root/stub.log")"
    fi
    rm -rf "$root"
}

# The go command's module index keeps a failed read of a package's directory in
# the build cache, where it fails every later build on the host.
t_in_place_go_builds_run_without_the_module_index() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_tree "$root"; make_stubs "$root/stubs"
    : > "$root/stub.log"
    GODEBUG=gctrace=1 run_script "$root" daemon store sidecar lock >/dev/null
    if [ "$(sort -u "$root/godebug.log")" = "gctrace=1,goindex=0" ]; then
        pass "goindex: every in-place go build turns the module index off and keeps the caller's debug settings"
    else
        fail "goindex: every in-place go build turns the module index off and keeps the caller's debug settings" \
             "$(cat "$root/godebug.log" 2>/dev/null)"
    fi
    rm -rf "$root"
}

# Every go build goes through build-frontend.sh go_build: a `go build` written
# anywhere else in the script would skip the flags every binary must carry.
t_every_go_build_goes_through_go_build() {
    local sites
    sites="$(grep -n 'go build' "$SCRIPT_UNDER_TEST" | grep -v '^[0-9]*: *#' | grep -c 'go build "${args\[@\]}"')"
    local all
    all="$(grep -n 'go build' "$SCRIPT_UNDER_TEST" | grep -vc '^[0-9]*: *#')"
    if [ "$sites" -eq 1 ] && [ "$all" -eq 1 ]; then
        pass "go_build: the script's one go build command is go_build's"
    else
        fail "go_build: the script's one go build command is go_build's" \
             "$(grep -n 'go build' "$SCRIPT_UNDER_TEST" | grep -v '^[0-9]*: *#')"
    fi
}

# Each go build passes at most one -ldflags: a second one replaces the first,
# so the daemon's checkout stamp would silently vanish beside another.
t_every_go_build_passes_one_ldflags() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_stubbed_tree "$root"
    : > "$root/stub.log"
    run_script "$root" daemon store sidecar lock >/dev/null
    if [ "$(grep -c '^go build' "$root/stub.log")" -eq 4 ] &&
           ! awk '/^go build/ { n = gsub(/ -ldflags /, "&"); if (n > 1) bad = 1 } END { exit !bad }' "$root/stub.log"; then
        pass "go_build: every go build passes at most one -ldflags"
    else
        fail "go_build: every go build passes at most one -ldflags" "stub.log: $(cat "$root/stub.log")"
    fi
    rm -rf "$root"
}

# A checkout under a path that holds a space builds: go splits -ldflags on
# spaces outside quotes, so an unquoted stamp handed the linker half a path.
t_the_checkout_stamp_survives_a_space_in_the_path() {
    local base root; base="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"; root="$base/a b"
    mkdir -p "$root"; root="$(cd "$root" && pwd -P)"
    make_stubbed_tree "$root"
    : > "$root/stub.log"
    run_script "$root" daemon >/dev/null
    if grep -qF -- "-X 'zettel/daemon/internal/checkout.builtFrom=$root'" "$root/stub.log"; then
        pass "go_build: the checkout stamp is quoted, so its path may hold a space"
    else
        fail "go_build: the checkout stamp is quoted, so its path may hold a space" "stub.log: $(cat "$root/stub.log")"
    fi
    rm -rf "$base"
}

# A checkout reached through a symlink stamps its real path: git answers that
# one, and a stamp of the other left every source tree unknown.
t_a_symlinked_checkout_builds_under_its_real_path() {
    local base; base="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    mkdir "$base/real"; ln -s "$base/real" "$base/link"
    make_stubbed_tree "$base/real"
    : > "$base/real/stub.log"
    run_script "$base/link" daemon >/dev/null
    if grep -qF -- "builtFrom=$base/real'" "$base/real/stub.log"; then
        pass "root: a checkout reached through a symlink builds under its real path"
    else
        fail "root: a checkout reached through a symlink builds under its real path" "stub.log: $(cat "$base/real/stub.log")"
    fi
    rm -rf "$base"
}

# checkout_stamp_symbol — the linker symbol the daemon's checkout package
# declares for its stamp, read from the real source.
checkout_stamp_symbol() {
    sed -n 's/^const builtFromSymbol = "\(.*\)"$/\1/p' \
        "$THIS_DIR/../../src/daemon/internal/checkout/checkout.go"
}

t_daemon_build_stamps_its_checkout() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_stubbed_tree "$root"
    : > "$root/stub.log"
    run_script "$root" daemon >/dev/null
    local symbol; symbol="$(checkout_stamp_symbol)"
    if [ -n "$symbol" ] &&
           grep '^go build' "$root/stub.log" | grep -F -- "-X '$symbol=$root' " >/dev/null; then
        pass "trimpath: the daemon build stamps the checkout it was built from"
    else
        fail "trimpath: the daemon build stamps the checkout it was built from" \
             "symbol=$symbol stub.log: $(cat "$root/stub.log")"
    fi
    rm -rf "$root"
}

# --- staging mode (--out DIR) ------------------------------------------------
#
# THE STAGED LAYOUT IS A CONTRACT the daemon's deploy (src/daemon/internal/deploy)
# reads, so every slot is pinned by path here.
#
# Staging mode never consults staleness, so the fixture's (fake) history feeds
# only the stamps, and their expected content is read back off the same fake.

# new_staging_root [fresh] — a committed fixture with no live artifacts, or with
# fresh ones. Echoes the root.
new_staging_root() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    "make_${1:-stubbed}_tree" "$root"
    : > "$root/stub.log"
    printf '%s' "$root"
}

# staging_head ROOT — the revision the fixture stands at.
staging_head() { git -C "$1" rev-parse HEAD; }

# fake_source_tree NAME — the source-tree id of NAME in STAGING_ROOT, computed
# by the SAME library function the script stamps with.
fake_source_tree() {
    PATH="$STAGING_ROOT/stubs:$PATH" deploy_stamp_source_id "$1" "$STAGING_ROOT" ""
}

# live_files ROOT — every file standing in the fixture's LIVE artifact
# locations, one per line.
live_files() {
    local root="$1" dir
    for dir in "$root/src/shim/claude/dist" "$root/src/webapp/dist" \
               "$root/src/daemon/bin" "$root/home/Zettel Home/bin"; do
        [ -d "$dir" ] && find "$dir" -type f
    done
    return 0
}

# built_as_the_vocabulary_says TARGET LOG — in STAGING_ROOT's staging dir,
# TARGET stands at its listed path with every listed stamp, each holding what
# that kind records, and LOG, the run's output, holds its exact outcome line.
built_as_the_vocabulary_says() {
    local target="$1" log="$2" out="$STAGING_ROOT/staging" name stamp kind want
    name="$(staged_fact "$target" name)" && stamp="$(staged_fact "$target" stamp)" || return 1
    [ -e "$out/$(staged_fact "$target" path)" ] || return 1
    for kind in $VOCAB_STAMP_KINDS; do
        case "$kind" in
            built-sha)   want="$(staging_head "$STAGING_ROOT")" ;;
            source-tree) want="$(fake_source_tree "$name")" ;;
            *)           return 1 ;;
        esac
        [ -n "$want" ] && [ "$(cat "$out/$stamp$kind" 2>/dev/null)" = "$want" ] || return 1
    done
    grep -qxF -- "$(outcome_line "$name" "$(fake_source_tree "$name")" built)" <<<"$log"
}

# The script takes the vocabulary's targets and no others, but for the two no
# deploy asks for (deps and gc).
t_the_script_takes_the_vocabularys_targets() {
    local takes lists
    takes="$(sed -n 's/^ *\([a-z|-]*\)) TARGETS+=("$1") ;;$/\1/p' "$SCRIPT_UNDER_TEST" | tr '|' '\n' | sort)"
    lists="$({ cut -f 1 <<<"$VOCAB_ARTIFACTS"; jq -r '.unstaged_targets[]' "$VOCAB"; printf '%s\n' deps gc; } | sort)"
    if [ -n "$takes" ] && [ "$takes" = "$lists" ]; then
        pass "staging: the script's targets are the vocabulary's"
    else
        fail "staging: the script's targets are the vocabulary's" \
             "$(diff <(printf '%s\n' "$takes") <(printf '%s\n' "$lists"))"
    fi
}

t_out_stages_the_shim() {
    local root out log; root="$(new_staging_root)"; STAGING_ROOT="$root"
    out="$root/staging"
    log="$(run_script "$root" --out "$out" shim)"
    if [ "$(cat "$out/$(staged_fact shim path)" 2>/dev/null)" = built ] &&
           built_as_the_vocabulary_says shim "$log"; then
        pass "staging: shim is staged as the vocabulary says, with its stamps"
    else
        fail "staging: shim is staged as the vocabulary says, with its stamps" \
             "staged: $(find "$out" -type f 2>/dev/null) log: $log"
    fi
    rm -rf "$root"
}

t_out_stages_the_webapp() {
    local root out dist log; root="$(new_staging_root)"; STAGING_ROOT="$root"
    out="$root/staging"; dist="$out/$(staged_fact webapp path)"
    log="$(WEBAPP_ENTRY_HASH=StagedHash1 run_script "$root" --out "$out" webapp)"
    if [ -f "$dist/index.html" ] &&
           built_as_the_vocabulary_says webapp "$log" &&
           [ "$(cat "$dist/.build-id" 2>/dev/null)" = StagedHash1 ] &&
           grep -qxF "npm run build -- --outDir $dist --emptyOutDir" "$root/stub.log"; then
        pass "staging: webapp's whole dist is staged as the vocabulary says, with its stamps"
    else
        fail "staging: webapp's whole dist is staged as the vocabulary says, with its stamps" \
             "staged: $(find "$out" -type f 2>/dev/null) stub.log: $(cat "$root/stub.log") log: $log"
    fi
    rm -rf "$root"
}

# t_out_stages_a_go_binary TARGET — one staged Go binary: the daemon, or a
# service in the cache bin.
t_out_stages_a_go_binary() {
    local target="$1" root out log; root="$(new_staging_root)"; STAGING_ROOT="$root"
    out="$root/staging"
    log="$(run_script "$root" --out "$out" "$target")"
    if [ -f "$out/$(staged_fact "$target" path)" ] && built_as_the_vocabulary_says "$target" "$log"; then
        pass "staging: $target is staged as the vocabulary says, with its stamps"
    else
        fail "staging: $target is staged as the vocabulary says, with its stamps" \
             "staged: $(find "$out" -type f 2>/dev/null) log: $log"
    fi
    rm -rf "$root"
}

# launcher_case ROOT — a stand-in tools/build/build-launcher.sh in ROOT that logs its
# argv into the stub log and builds a bundle at its --out, and a swift on PATH.
launcher_case() {
    local root="$1"
    cat > "$root/tools/build/build-launcher.sh" <<'STUB'
#!/bin/bash
printf 'build-launcher %s\n' "$*" >> "$STUB_LOG"
mkdir -p "$2/Contents/MacOS" && printf 'learn\n' > "$2/Contents/MacOS/Zettel"
STUB
    chmod +x "$root/tools/build/build-launcher.sh"
}

# The launcher (macOS only): staged, it is built into cache-bin and NOT
# installed (the deploy installs it); in place, build-launcher.sh installs it.
t_launcher_stages_without_installing_and_installs_in_place() {
    if [ "$(uname)" != Darwin ]; then
        pass "launcher: skipped off macOS, where the target refuses"
        return
    fi
    local root out bundle log; root="$(new_staging_root)"; STAGING_ROOT="$root"
    launcher_case "$root"
    out="$root/staging"; bundle="$out/$(staged_fact launcher path)"
    # Under the bash every Mac ships (3.2), which refuses an empty array's
    # expansion: in place there is no argument to add, and a clean Mac built
    # no launcher (2026-12-23).
    log="$(SCRIPT_BASH=/bin/bash run_script "$root" --out "$out" launcher)"
    local staged; staged="$(cat "$root/stub.log")"
    : > "$root/stub.log"
    SCRIPT_BASH=/bin/bash run_script "$root" --force launcher >/dev/null
    local inplace; inplace="$(cat "$root/stub.log")"
    if built_as_the_vocabulary_says launcher "$log" && [ -f "$bundle/Contents/MacOS/Zettel" ] &&
           [ "$staged" = "build-launcher --out $bundle --no-install" ] &&
           [ "$inplace" = "build-launcher --out $root/home/Zettel Home/bin/Zettel.app.staged" ]; then
        pass "launcher: staged without installing, with its stamps; in place it installs"
    else
        fail "launcher: staged without installing, with its stamps; in place it installs" \
             "staged: $staged | in place: $inplace | files: $(find "$out" -type f 2>/dev/null)"
    fi
    rm -rf "$root"
}

t_out_writes_nothing_live() {
    local root live; root="$(new_staging_root)"
    # 8 build lines: shim's npm build, the webapp's testrun build and seeded
    # typecheck line and npm build, and the four Go builds.
    run_script "$root" --out "$root/staging" shim webapp daemon store sidecar lock >/dev/null
    live="$(live_files "$root")"
    if [ -z "$live" ] && [ "$(grep -c 'build' "$root/stub.log")" -eq 8 ]; then
        pass "staging: a staging run writes nothing into the live artifact locations"
    else
        fail "staging: a staging run writes nothing into the live artifact locations" \
             "live: $live stub.log: $(cat "$root/stub.log")"
    fi
    rm -rf "$root"
}

# In place, a fixture whose stamps match the source revision is fresh and
# nothing builds, services included. This is the control for the staging case
# below it: the same fixture under --out must build every target.
t_in_place_fresh_fixture_builds_nothing() {
    local root; root="$(new_staging_root fresh)"
    run_script "$root" shim webapp daemon store sidecar lock >/dev/null
    if [ ! -s "$root/stub.log" ]; then
        pass "staleness: in place, fresh stamps still skip every build"
    else
        fail "staleness: in place, fresh stamps still skip every build" \
             "stub.log: $(cat "$root/stub.log")"
    fi
    rm -rf "$root"
}

# REUSE. A staging run copies an installed artifact whose stamp is the source
# tree standing now, and builds anything else. The fixture's live artifacts are
# fresh by every stamp (make_fresh_tree), so every target is reused.

# outcome_of ROOT-OUTPUT TARGET — the `outcome=` the script reported for TARGET.
outcome_of() {
    printf '%s\n' "$1" | sed -n "s/^\[build-frontend\] outcome target=$2 source_tree=[^ ]* outcome=\(.*\)\$/\1/p"
}

t_out_reuses_every_installed_artifact_of_an_unchanged_tree() {
    local root out log; root="$(new_staging_root fresh)"; STAGING_ROOT="$root"
    out="$root/staging"
    # Under macOS's own bash 3.2: a service's reuse check passes no extra flag.
    log="$(SCRIPT_BASH=/bin/bash run_script "$root" --out "$out" shim webapp daemon store sidecar lock)"
    if ! grep -q '^npm run build' "$root/stub.log" && ! grep -q '^go build' "$root/stub.log" &&
           [ "$(cat "$out/agent-shim/claude/shim/dist/main.js")" = "$(cat "$root/src/shim/claude/dist/main.js")" ] &&
           cmp -s "$root/src/daemon/bin/zettel" "$out/daemon/bin/zettel" &&
           cmp -s "$root/home/Zettel Home/bin/shim-lock" "$out/cache-bin/shim-lock" &&
           [ "$(outcome_of "$log" shim)" = reused ] && [ "$(outcome_of "$log" daemon)" = reused ] &&
           [ "$(outcome_of "$log" shim-lock)" = reused ]; then
        pass "reuse: every installed artifact of an unchanged tree is copied, nothing builds"
    else
        fail "reuse: every installed artifact of an unchanged tree is copied, nothing builds" \
             "stub.log: $(cat "$root/stub.log") | log: $log"
    fi
    rm -rf "$root"
}

# The copy's stamps say what a fresh build's would: the source tree standing now,
# and the revision standing now (not the one the installed artifact recorded).
t_out_reuse_stamps_the_staged_artifact_like_a_fresh_build() {
    local root out; root="$(new_staging_root fresh)"; STAGING_ROOT="$root"
    printf 'oldrevision\n' > "$root/src/daemon/bin/.built-sha"
    out="$root/staging"
    run_script "$root" --out "$out" daemon store >/dev/null
    if [ "$(cat "$out/daemon/bin/.built-sha")" = "$(staging_head "$root")" ] &&
           [ "$(cat "$out/daemon/bin/.source-tree")" = "$(fake_source_tree daemon)" ] &&
           [ "$(cat "$out/cache-bin/.shim-store.built-sha")" = "$(staging_head "$root")" ] &&
           [ "$(cat "$out/cache-bin/.shim-store.source-tree")" = "$(fake_source_tree shim-store)" ]; then
        pass "reuse: the staged copy is stamped with the revision and source tree standing now"
    else
        fail "reuse: the staged copy is stamped with the revision and source tree standing now" \
             "files: $(find "$out" -type f | sort | tr '\n' ' ')"
    fi
    rm -rf "$root"
}

t_out_reuse_takes_the_webapp_build_id_from_the_copied_dist() {
    local root out; root="$(new_staging_root fresh)"; STAGING_ROOT="$root"
    write_webapp_index "$root/src/webapp/dist/index.html" InstalledHash9
    out="$root/staging"
    run_script "$root" --out "$out" webapp >/dev/null
    if ! grep -q '^npm run build' "$root/stub.log" &&
           [ "$(cat "$out/webapp/dist/.build-id")" = InstalledHash9 ] &&
           [ "$(cat "$out/webapp/dist/.source-tree")" = "$(fake_source_tree webapp)" ]; then
        pass "reuse: the webapp's build id is read from the copied dist"
    else
        fail "reuse: the webapp's build id is read from the copied dist" "stub.log: $(cat "$root/stub.log")"
    fi
    rm -rf "$root"
}

# Every reason to build instead. Each one runs the daemon and the store, whose
# builds the stub log shows.
reuse_declines_case() {
    # reuse_declines_case DESCRIPTION SETUP-FUNCTION
    local what="$1" setup="$2" root log; root="$(new_staging_root fresh)"; STAGING_ROOT="$root"
    "$setup" "$root"
    log="$(run_script "$root" --out "$root/staging" daemon store 2>&1)"
    if [ "$(grep -c '^go build' "$root/stub.log")" -eq 2 ] &&
           [ "$(outcome_of "$log" daemon)" = built ] && [ "$(outcome_of "$log" shim-store)" = built ]; then
        pass "reuse: $what builds"
    else
        fail "reuse: $what builds" "stub.log: $(cat "$root/stub.log") | log: $log"
    fi
    rm -rf "$root"
}
setup_dirty_tree() { echo "// edit" >> "$1/src/daemon/cmd/zettel/main.go"; echo "// edit" >> "$1/src/store/main.go"; }
setup_missing_stamp() { rm -f "$1/src/daemon/bin/.source-tree" "$1/home/Zettel Home/bin/.shim-store.source-tree"; }
setup_mismatched_stamp() {
    printf 'deadbeef\n' > "$1/src/daemon/bin/.source-tree"
    printf 'deadbeef\n' > "$1/home/Zettel Home/bin/.shim-store.source-tree"
}
setup_missing_artifact() { rm -f "$1/src/daemon/bin/zettel" "$1/home/Zettel Home/bin/shim-store"; }
setup_other_toolchain() { export FAKE_GO_TOOLCHAIN=go2.0; }
setup_daemon_built_for_another_checkout() {
    fake_go_binary "$1" go1.0 "-w -X zettel/daemon/internal/checkout.builtFrom=/elsewhere" > "$1/src/daemon/bin/zettel"
    rm -f "$1/home/Zettel Home/bin/.shim-store.source-tree"
}

t_out_reuse_declines_a_dirty_tree() { reuse_declines_case "a dirty tree" setup_dirty_tree; }
t_out_reuse_declines_a_missing_stamp() { reuse_declines_case "a missing stamp" setup_missing_stamp; }
t_out_reuse_declines_a_mismatched_stamp() { reuse_declines_case "a stamp of another source tree" setup_mismatched_stamp; }
t_out_reuse_declines_a_missing_artifact() { reuse_declines_case "a missing installed artifact" setup_missing_artifact; }
t_out_reuse_declines_a_binary_of_another_toolchain() {
    ( reuse_declines_case "a binary linked by another Go toolchain" setup_other_toolchain )
}
t_out_reuse_declines_a_daemon_built_for_another_checkout() {
    # The store is reused here, so only the daemon must build.
    local root log; root="$(new_staging_root fresh)"; STAGING_ROOT="$root"
    setup_daemon_built_for_another_checkout "$root"
    stamp_fresh_source_trees "$root"
    log="$(run_script "$root" --out "$root/staging" daemon store 2>&1)"
    if [ "$(grep -c '^go build' "$root/stub.log")" -eq 1 ] &&
           [ "$(outcome_of "$log" daemon)" = built ] && [ "$(outcome_of "$log" shim-store)" = reused ] &&
           grep -q "builtFrom=$root" "$root/staging/daemon/bin/zettel"; then
        pass "reuse: a daemon linked for another checkout builds, with this checkout's root"
    else
        fail "reuse: a daemon linked for another checkout builds, with this checkout's root" \
             "stub.log: $(cat "$root/stub.log") | log: $log"
    fi
    rm -rf "$root"
}

# --- reuse of a Go binary is the go command's answer, by build ID ----------

t_out_reuse_asks_the_go_command_of_every_go_binary() {
    local root out log; root="$(new_staging_root fresh)"; STAGING_ROOT="$root"
    out="$root/staging"
    log="$(run_script "$root" --out "$out" daemon store)"
    if grep -q "^go (unchanged) build .* -o $out/daemon/bin/zettel ./cmd/zettel$" "$root/stub.log" &&
           grep -q "^go (unchanged) build .* -o $out/cache-bin/shim-store \.$" "$root/stub.log" &&
           [ "$(outcome_of "$log" daemon)" = reused ] && [ "$(outcome_of "$log" shim-store)" = reused ]; then
        pass "reuse: each installed Go binary is reused only once the go command, building into its staged copy, leaves it untouched"
    else
        fail "reuse: each installed Go binary is reused only once the go command, building into its staged copy, leaves it untouched" \
             "stub.log: $(cat "$root/stub.log") | log: $log"
    fi
    rm -rf "$root"
}

t_out_reuse_declines_a_service_linked_with_debug_information() {
    local root out log; root="$(new_staging_root fresh)"; STAGING_ROOT="$root"
    fake_go_binary "$root" go1.0 "" > "$root/home/Zettel Home/bin/shim-store"
    out="$root/staging"
    log="$(run_script "$root" --out "$out" store)"
    if [ "$(outcome_of "$log" shim-store)" = built ] &&
           cmp -s <(fake_go_binary "$root" go1.0 "-w") "$out/cache-bin/shim-store"; then
        pass "reuse: an installed service linked with DWARF is rebuilt, linked with -w"
    else
        fail "reuse: an installed service linked with DWARF is rebuilt, linked with -w" \
             "stub.log: $(cat "$root/stub.log") | log: $log"
    fi
    rm -rf "$root"
}

t_out_reuse_declines_a_binary_with_no_build_id() {
    local root out log; root="$(new_staging_root fresh)"; STAGING_ROOT="$root"
    printf 'not linked by go\n' > "$root/home/Zettel Home/bin/shim-store"
    out="$root/staging"
    log="$(run_script "$root" --out "$out" store)"
    if [ "$(outcome_of "$log" shim-store)" = built ] &&
           cmp -s <(fake_go_binary "$root" go1.0 "-w") "$out/cache-bin/shim-store"; then
        pass "reuse: an installed file with no Go build ID is not reused, and is built"
    else
        fail "reuse: an installed file with no Go build ID is not reused, and is built" \
             "stub.log: $(cat "$root/stub.log") | log: $log"
    fi
    rm -rf "$root"
}

# The check builds into the staged copy, so the installed binary it declines
# is never written, and the build after it links once, not twice.
t_out_reuse_check_writes_nothing_live_and_links_once() {
    local root out log before; root="$(new_staging_root fresh)"; STAGING_ROOT="$root"
    setup_daemon_built_for_another_checkout "$root"
    stamp_fresh_source_trees "$root"
    before="$(cat "$root/src/daemon/bin/zettel")"
    out="$root/staging"
    log="$(run_script "$root" --out "$out" daemon)"
    if [ "$(cat "$root/src/daemon/bin/zettel")" = "$before" ] &&
           [ "$(grep -c "^go build .* -o $out/daemon/bin/zettel " "$root/stub.log")" -eq 1 ] &&
           [ "$(grep -c "^go (unchanged) build .* -o $out/daemon/bin/zettel " "$root/stub.log")" -eq 1 ] &&
           [ "$(outcome_of "$log" daemon)" = built ]; then
        pass "reuse: a declined check leaves the installed daemon untouched and the daemon is linked once"
    else
        fail "reuse: a declined check leaves the installed daemon untouched and the daemon is linked once" \
             "stub.log: $(cat "$root/stub.log") | log: $log"
    fi
    rm -rf "$root"
}

t_out_reuse_check_failing_build_fails_the_target() {
    local root out rc log; root="$(new_staging_root fresh)"; STAGING_ROOT="$root"
    out="$root/staging"
    set +e
    log="$(FAKE_GO_FAIL=build run_script "$root" --out "$out" store 2>&1)"
    rc=$?
    set -e
    if [ "$rc" -ne 0 ] && ! grep -q "outcome target=shim-store .* outcome=reused" <<<"$log" &&
           grep -q "stub: FAKE_GO_FAIL=build" <<<"$log"; then
        pass "reuse: a go build that fails while checking the installed binary fails the target loudly"
    else
        fail "reuse: a go build that fails while checking the installed binary fails the target loudly" \
             "rc $rc | stub.log: $(cat "$root/stub.log") | log: $log"
    fi
    rm -rf "$root"
}

t_out_go_builds_link_without_dwarf() {
    local root; root="$(new_staging_root)"
    run_script "$root" --out "$root/staging" daemon store sidecar lock >/dev/null
    if [ "$(grep -c '^go build' "$root/stub.log")" -eq 4 ] &&
           go_builds_all_pass "-ldflags -w" "$root/stub.log" &&
           go_builds_all_pass "-gcflags=all=-dwarf=false" "$root/stub.log"; then
        pass "link: every staged go build compiles and links without DWARF, -w first in its one -ldflags"
    else
        fail "link: every staged go build compiles and links without DWARF, -w first in its one -ldflags" \
             "stub.log: $(cat "$root/stub.log")"
    fi
    rm -rf "$root"
}

# committed_launcher_case ROOT — launcher_case, with launcher sources the
# fixture's checkout tracks, so the launcher has a source-tree id to stamp.
committed_launcher_case() {
    local root="$1"
    launcher_case "$root"
    mkdir -p "$root/src/launcher"; echo "// swift package" > "$root/src/launcher/Package.swift"
    mkdir -p "$root/src/proto/gen/swift"; echo "// bindings" > "$root/src/proto/gen/swift/bindings.swift"
    git -C "$root" add -A && git -C "$root" commit -qm launcher
}

# The launcher is installed in the Applications directory with its stamps
# beside it, so that is where a staging run looks.
t_out_reuse_copies_the_installed_launcher() {
    if [ "$(uname)" != Darwin ]; then
        pass "reuse: the launcher is skipped off macOS"
        return
    fi
    local root out apps log; root="$(new_staging_root)"; STAGING_ROOT="$root"
    committed_launcher_case "$root"
    apps="$root/home/Zettel Home/Applications"
    mkdir -p "$apps/Zettel.app/Contents/MacOS"; printf 'installed\n' > "$apps/Zettel.app/Contents/MacOS/Zettel"
    printf '%s\n' "$(fake_source_tree launcher)" > "$apps/.Zettel.app.source-tree"
    out="$root/staging"
    log="$(run_script "$root" --out "$out" launcher)"
    if [ ! -s "$root/stub.log" ] &&
           [ "$(cat "$out/cache-bin/Zettel.app/Contents/MacOS/Zettel")" = installed ] &&
           [ "$(cat "$out/cache-bin/.Zettel.app.source-tree")" = "$(fake_source_tree launcher)" ] &&
           [ "$(outcome_of "$log" launcher)" = reused ]; then
        pass "reuse: the installed launcher is copied, with no build-launcher run"
    else
        fail "reuse: the installed launcher is copied, with no build-launcher run" \
             "stub.log: $(cat "$root/stub.log") | log: $log"
    fi
    rm -rf "$root"
}

# In place, a launcher build stamps the app it installed.
t_in_place_launcher_stamps_the_installed_app() {
    if [ "$(uname)" != Darwin ]; then
        pass "reuse: the launcher is skipped off macOS"
        return
    fi
    local root; root="$(new_staging_root)"; STAGING_ROOT="$root"
    committed_launcher_case "$root"
    run_script "$root" --force launcher >/dev/null
    if [ "$(cat "$root/home/Zettel Home/Applications/.Zettel.app.source-tree" 2>/dev/null)" = "$(fake_source_tree launcher)" ]; then
        pass "reuse: an in-place launcher build stamps the installed app's directory"
    else
        fail "reuse: an in-place launcher build stamps the installed app's directory" \
             "files: $(find "$root/home" -type f 2>/dev/null)"
    fi
    rm -rf "$root"
}

# In place, the installed app and its stamps are what says whether the launcher
# is owed a build: a staged bundle left in the cache bin says nothing of them.
t_in_place_launcher_is_judged_by_the_installed_app() {
    if [ "$(uname)" != Darwin ]; then
        pass "reuse: the launcher is skipped off macOS"
        return
    fi
    local case tree want root apps log
    for case in current older; do
        root="$(new_staging_root)"; STAGING_ROOT="$root"
        committed_launcher_case "$root"
        apps="$root/home/Zettel Home/Applications"
        mkdir -p "$apps/Zettel.app/Contents/MacOS"; printf 'installed\n' > "$apps/Zettel.app/Contents/MacOS/Zettel"
        if [ "$case" = current ]; then
            tree="$(fake_source_tree launcher)" want=fresh
        else
            tree=an-older-tree want=built
        fi
        printf '%s\n' "$tree" > "$apps/.Zettel.app.source-tree"
        log="$(run_script "$root" launcher)"
        if [ "$(outcome_of "$log" launcher)" = "$want" ] &&
               [ ! -e "$root/home/Zettel Home/bin/.Zettel.app.source-tree" ]; then
            pass "reuse: in place, a $case installed launcher is $want, stamped beside the app alone"
        else
            fail "reuse: in place, a $case installed launcher is $want, stamped beside the app alone" \
                 "log: $log | files: $(find "$root/home" -type f 2>/dev/null)"
        fi
        rm -rf "$root"
    done
}

t_out_logs_a_built_target_with_its_source_tree() {
    local root log; root="$(new_staging_root)"; STAGING_ROOT="$root"
    log="$(run_script "$root" --out "$root/staging" store)"
    if grep -qxF "[build-frontend] outcome target=shim-store source_tree=$(fake_source_tree shim-store) outcome=built" <<<"$log"; then
        pass "reuse: a built target's outcome line names the target and its source tree"
    else
        fail "reuse: a built target's outcome line names the target and its source tree" "log: $log"
    fi
    rm -rf "$root"
}

t_out_go_builds_pass_trimpath() {
    local root; root="$(new_staging_root)"
    run_script "$root" --out "$root/staging" daemon store sidecar lock >/dev/null
    if [ "$(grep -c '^go build' "$root/stub.log")" -eq 4 ] &&
           go_builds_all_pass -trimpath "$root/stub.log"; then
        pass "trimpath: every staged go build passes -trimpath"
    else
        fail "trimpath: every staged go build passes -trimpath" \
             "stub.log: $(cat "$root/stub.log")"
    fi
    rm -rf "$root"
}

t_out_go_builds_pass_buildvcs_false() {
    local root; root="$(new_staging_root)"
    run_script "$root" --out "$root/staging" daemon store sidecar lock >/dev/null
    if [ "$(grep -c '^go build' "$root/stub.log")" -eq 4 ] &&
           go_builds_all_pass -buildvcs=false "$root/stub.log"; then
        pass "buildvcs: every staged go build passes -buildvcs=false"
    else
        fail "buildvcs: every staged go build passes -buildvcs=false" \
             "stub.log: $(cat "$root/stub.log")"
    fi
    rm -rf "$root"
}

t_out_refuses_a_relative_dir() {
    local root rc out; root="$(new_staging_root)"
    set +e
    out="$(run_script "$root" --out relative/staging daemon 2>&1)"
    rc=$?
    set -e
    if [ "$rc" -eq 1 ] && grep -q "must be an absolute directory" <<<"$out" &&
           [ ! -s "$root/stub.log" ]; then
        pass "staging: a relative --out dir is refused with exit 1 before any build"
    else
        fail "staging: a relative --out dir is refused with exit 1 before any build" \
             "rc=$rc out=$out stub.log: $(cat "$root/stub.log")"
    fi
    rm -rf "$root"
}

t_out_creates_an_absent_dir() {
    local root; root="$(new_staging_root)"
    run_script "$root" --out "$root/not/yet/there" deps >/dev/null
    if [ -d "$root/not/yet/there" ]; then
        pass "staging: an absent --out dir is created"
    else
        fail "staging: an absent --out dir is created" "no $root/not/yet/there"
    fi
    scrap "$root"
}

# ---------------------------------------------------------------------------
# ensure-deps.sh — never installs through a shared-store symlink.
#
# The npm stub models what real `npm ci` did to the store on 2026-09-23: it
# empties whatever node_modules NAMES before installing, so installing
# through a link wipes the store entry. `npm ls` passes only when the tree
# carries its `.ok` marker.
ENSURE_DEPS="$THIS_DIR/ensure-deps.sh"

# ed_complete_tree DIR [LOCK] — make DIR a node_modules tree the stubs' `npm ls`
# accepts (its `.ok` marker) that a finished `npm ci` wrote from LOCK (its
# .package-lock.json, write_npm_record): the complete install
# lib-node-store.sh's node_tree_complete requires.
ed_complete_tree() {
    mkdir -p "$1" && echo ok > "$1/.ok" && write_npm_record "$@"
}

ed_fixture() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    mkdir -p "$root/bin" "$root/pkg" "$root/store/node_modules"
    echo '{"name":"pkg"}' > "$root/pkg/package.json"
    echo '{"lockfileVersion":3,"packages":{}}' > "$root/pkg/package-lock.json"
    ed_complete_tree "$root/store/node_modules" "$root/pkg/package-lock.json"
    install_npm_record "$root/bin"
    cat > "$root/bin/npm" <<'EOF'
#!/bin/bash
echo "npm $*" >> "$ED_LOG"
case "${1:-}" in
    ls) [ -f node_modules/.ok ] ;;
    ci)
        if [ -L node_modules ]; then
            find "$(readlink node_modules)" -mindepth 1 -delete
        else
            rm -rf node_modules
        fi
        mkdir -p node_modules && echo ok > node_modules/.ok && "$(dirname "$0")/write-npm-record" node_modules ;;
esac
EOF
    chmod +x "$root/bin/npm"
    echo "$root"
}

# ed_run ROOT [PKG] — ensure-deps over ROOT/pkg (or PKG), its shared store
# ROOT/nstore.
ed_run() {
    local root="$1"
    ED_LOG="$root/npm.log" ZETTEL_NODE_STORE="$root/nstore" PATH="$root/bin:$PATH" \
        bash "$ENSURE_DEPS" "${2:-$root/pkg}" 2>"$root/stderr"
}

# ed_entry ROOT — the store entry ROOT/pkg's manifest keys.
ed_entry() {
    echo "$1/nstore/pkg-$(store_key_of "$1/pkg/package-lock.json")"
}

t_ensure_deps_leaves_a_satisfied_link_alone() {
    local root; root="$(ed_fixture)"
    ln -s "$root/store/node_modules" "$root/pkg/node_modules"
    ed_run "$root"
    if [ -L "$root/pkg/node_modules" ] && ! grep -q '^npm ci' "$root/npm.log"; then
        pass "ensure-deps: a link whose tree satisfies the package is left alone"
    else
        fail "ensure-deps: a link whose tree satisfies the package is left alone" "$(cat "$root/npm.log")"
    fi
    scrap "$root"
}

t_ensure_deps_never_empties_the_store_through_a_link() {
    local root; root="$(ed_fixture)"
    rm "$root/store/node_modules/.ok"
    echo other > "$root/store/node_modules/other-worktrees-dep"
    ln -s "$root/store/node_modules" "$root/pkg/node_modules"
    ed_run "$root"
    if [ -f "$root/store/node_modules/other-worktrees-dep" ]; then
        pass "ensure-deps: an unsatisfied link never has its store entry emptied"
    else
        fail "ensure-deps: an unsatisfied link never has its store entry emptied" "the store entry was wiped"
    fi
    scrap "$root"
}

t_ensure_deps_installs_privately_in_place_of_an_unsatisfied_link() {
    local root; root="$(ed_fixture)"
    rm "$root/store/node_modules/.ok"
    ln -s "$root/store/node_modules" "$root/pkg/node_modules"
    ed_run "$root"
    if [ -d "$root/pkg/node_modules" ] && [ ! -L "$root/pkg/node_modules" ] &&
        [ -f "$root/pkg/node_modules/.ok" ] && grep -q 'removing the LINK only' "$root/stderr"; then
        pass "ensure-deps: an unsatisfied link is replaced by a private install, loudly"
    else
        fail "ensure-deps: an unsatisfied link is replaced by a private install, loudly" "$(cat "$root/stderr")"
    fi
    scrap "$root"
}

t_ensure_deps_links_an_absent_tree_into_the_store() {
    local root entry; root="$(ed_fixture)"; entry="$(ed_entry "$root")"
    ed_run "$root"
    if [ -L "$root/pkg/node_modules" ] && [ "$(readlink "$root/pkg/node_modules")" = "$entry/node_modules" ] &&
           [ -f "$root/pkg/node_modules/.ok" ] && grep -q '^npm ci' "$root/npm.log"; then
        pass "ensure-deps: an absent node_modules is installed once in the store and linked"
    else
        fail "ensure-deps: an absent node_modules is installed once in the store and linked" "$(cat "$root/stderr")"
    fi
    scrap "$root"
}

# ed_vitest_cache ROOT — give ROOT/pkg a vitest module cache, a leftover of a
# removal cut short, and vitest's other cache beside them.
ed_vitest_cache() {
    mkdir -p "$1/pkg/.vite-cache/vitest-modules" "$1/pkg/.vite-cache/vitest-modules.tmp-1-a" "$1/pkg/.vite-cache/vitest"
    echo old > "$1/pkg/.vite-cache/vitest-modules/module"
    echo old > "$1/pkg/.vite-cache/vitest-modules.tmp-1-a/module"
}

t_ensure_deps_clears_the_vitest_cache_with_the_deps_it_was_made_on() {
    local root bad=""
    # Linked into the store.
    root="$(ed_fixture)"; ed_vitest_cache "$root"
    ed_run "$root"
    [ -L "$root/pkg/node_modules" ] && [ "$(ls -A "$root/pkg/.vite-cache")" = vitest ] || bad="$bad linked:$(ls -Am "$root/pkg/.vite-cache")"
    # Satisfied, so nothing changes.
    ed_vitest_cache "$root"
    ed_run "$root"
    [ -f "$root/pkg/.vite-cache/vitest-modules/module" ] || bad="$bad satisfied"
    scrap "$root"
    # Installed privately.
    root="$(ed_fixture)"; ed_vitest_cache "$root"
    rm "$root/store/node_modules/.ok"
    ln -s "$root/store/node_modules" "$root/pkg/node_modules"
    ed_run "$root"
    [ ! -L "$root/pkg/node_modules" ] && [ "$(ls -A "$root/pkg/.vite-cache")" = vitest ] || bad="$bad private:$(ls -Am "$root/pkg/.vite-cache")"
    if [ -z "$bad" ]; then
        pass "ensure-deps: a package's vitest cache goes with the deps it was made on, and stays with deps that stay"
    else
        fail "ensure-deps: a package's vitest cache goes with the deps it was made on" "$bad"
    fi
    scrap "$root"
}

t_ensure_deps_fails_when_the_vitest_cache_cannot_be_cleared() {
    local root bad="" rc=0
    # The cache cannot be moved aside.
    root="$(ed_fixture)"; ed_vitest_cache "$root"
    printf '#!/bin/bash\n[[ "$*" != *vitest-modules* ]] || exit 1\nexec /bin/mv "$@"\n' > "$root/bin/mv"; chmod +x "$root/bin/mv"
    ed_run "$root" || rc=$?
    [ "$rc" -ne 0 ] && [ ! -e "$root/pkg/node_modules" ] && grep -q 'could not move .*vitest-modules aside' "$root/stderr" || bad="$bad move:rc=$rc"
    scrap "$root"
    # What was moved aside cannot be removed.
    root="$(ed_fixture)"; ed_vitest_cache "$root"; rc=0
    printf '#!/bin/bash\n[[ "$*" != *vitest-modules* ]] || exit 1\nexec /bin/rm "$@"\n' > "$root/bin/rm"; chmod +x "$root/bin/rm"
    ed_run "$root" || rc=$?
    [ "$rc" -ne 0 ] && [ ! -e "$root/pkg/node_modules" ] && grep -q 'could not remove .*vitest-modules' "$root/stderr" || bad="$bad remove:rc=$rc"
    if [ -z "$bad" ]; then
        pass "ensure-deps: a vitest cache that cannot be cleared fails loudly and links nothing"
    else
        fail "ensure-deps: a vitest cache that cannot be cleared fails loudly and links nothing" "$bad $(cat "$root/stderr")"
    fi
    scrap "$root"
}

print_vitest_cache() { echo "$NODE_STORE_VITEST_CACHE"; }

t_the_cleared_vitest_cache_is_the_one_every_package_uses() {
    local cache pkg dir named bad=""
    cache="$(in_node_store print_vitest_cache)"
    # The value each module exports, never its source text: how a package
    # spells the path is its own.
    for pkg in src/webapp src/shim/claude; do
        dir="$(cd "$THIS_DIR/../../$pkg" && pwd -P)"
        named="$(node --disable-warning=ExperimentalWarning --input-type=module -e '
            const { vitestModuleCacheDir } = await import(process.argv[1]);
            console.log(vitestModuleCacheDir);' "$dir/vite-cache.ts" 2>&1)"
        [ -n "$cache" ] && [ "$named" = "$dir/$cache" ] || bad="$bad $pkg:$named"
    done
    if [ -z "$bad" ]; then
        pass "ensure-deps: the vitest cache it clears is the one each package's vite-cache.ts names"
    else
        fail "ensure-deps: the vitest cache it clears is the one each package's vite-cache.ts names" "not $cache in:$bad"
    fi
}

t_ensure_deps_links_a_second_checkout_without_installing() {
    local root; root="$(ed_fixture)"
    mkdir -p "$root/second/pkg" && cp "$root/pkg/package.json" "$root/pkg/package-lock.json" "$root/second/pkg/"
    ed_run "$root"
    : > "$root/npm.log"
    ed_run "$root" "$root/second/pkg"
    if [ -L "$root/second/pkg/node_modules" ] && ! grep -q '^npm ci' "$root/npm.log"; then
        pass "ensure-deps: a second checkout on the same lockfile links the store entry and installs nothing"
    else
        fail "ensure-deps: a second checkout links without installing" "$(cat "$root/npm.log")"
    fi
    scrap "$root"
}

t_ensure_deps_fails_loudly_when_the_store_install_fails() {
    local root rc=0; root="$(ed_fixture)"
    printf '#!/bin/bash\necho "npm $*" >> "$ED_LOG"\n[ "${1:-}" = ci ] && exit 7\nexit 1\n' > "$root/bin/npm"
    ed_run "$root" || rc=$?
    if [ "$rc" -ne 0 ] && [ ! -e "$root/pkg/node_modules" ] && [ ! -L "$root/pkg/node_modules" ] &&
           grep -q 'could not be installed' "$root/stderr" && grep -q 'could not be linked into the shared store' "$root/stderr"; then
        pass "ensure-deps: a store install that fails fails loudly and links nothing"
    else
        fail "ensure-deps: a failed store install fails loudly" "rc=$rc $(cat "$root/stderr")"
    fi
    scrap "$root"
}

# ed_hung_npm ROOT — an npm stub whose install never ends: it reads a fifo
# nobody writes.
ed_hung_npm() {
    mkfifo "$1/never"
    printf '#!/bin/bash\necho "npm $*" >> "$ED_LOG"\ncase "${1:-}" in ci) read -r _ < "%s/never" ;; ls) exit 1 ;; esac\n' "$1" > "$1/bin/npm"
}

t_ensure_deps_kills_an_install_past_its_bound() {
    local root rc=0; root="$(ed_fixture)"
    ed_hung_npm "$root"
    # A private tree an install was cut short in, so the install is private.
    mkdir -p "$root/pkg/node_modules"
    ZETTEL_NODE_INSTALL_SECS=1 ed_run "$root" || rc=$?
    if [ "$rc" -eq 124 ] && grep -q "npm ci of $root/pkg ran past its 1s bound" "$root/stderr" &&
           ! pgrep -f "$root/never" >/dev/null; then
        pass "ensure-deps: an install past its bound is killed with every process under it, loudly"
    else
        fail "ensure-deps: an install past its bound is killed" "rc=$rc $(cat "$root/stderr")"
    fi
    scrap "$root"
}

t_a_store_install_past_its_bound_fails_and_links_nothing() {
    local root rc=0; root="$(ed_fixture)"
    ed_hung_npm "$root"
    ZETTEL_NODE_INSTALL_SECS=1 ed_run "$root" || rc=$?
    if [ "$rc" -ne 0 ] && grep -q "ran past its 1s bound" "$root/stderr" && [ ! -L "$root/pkg/node_modules" ] &&
           [ -z "$(ls -A "$(ed_entry "$root")/.trees" 2>/dev/null)" ]; then
        pass "store: an install past its bound fails the link and leaves no tree behind"
    else
        fail "store: an install past its bound fails the link" "rc=$rc $(cat "$root/stderr")"
    fi
    scrap "$root"
}

t_ensure_deps_installs_nothing_a_lock_holder_already_installed() {
    local root; root="$(ed_fixture)"
    # Arrange: another installer holds the package's install lock, alive.
    mkdir "$root/pkg/.node_modules.lock" && echo "$$" > "$root/pkg/.node_modules.lock/pid"
    ED_LOG="$root/npm.log" ZETTEL_NODE_STORE="$root/nstore" PATH="$root/bin:$PATH" bash "$ENSURE_DEPS" "$root/pkg" 2>"$root/stderr" &
    local waiter=$!
    # Act: once the waiter has seen the deps unsatisfied, the holder finishes
    # its install and releases the lock.
    until grep -q '^npm ls' "$root/npm.log" 2>/dev/null; do :; done
    ed_complete_tree "$root/pkg/node_modules"
    rm -rf "$root/pkg/.node_modules.lock"
    local rc=0
    wait "$waiter" || rc=$?
    # Assert
    if [ "$rc" -eq 0 ] && ! grep -q '^npm ci' "$root/npm.log"; then
        pass "ensure-deps: a caller waiting on the install lock installs nothing the holder installed"
    else
        fail "ensure-deps: a caller waiting on the install lock installs nothing the holder installed" "rc=$rc $(cat "$root/npm.log")"
    fi
    scrap "$root"
}

t_ensure_deps_fails_at_once_when_the_install_lock_cannot_be_made() {
    local root rc=0; root="$(ed_fixture)"
    # Arrange: the package directory takes no new entry, as a confined run's.
    chmod a-w "$root/pkg"
    # Act
    ZETTEL_NODE_STORE_REPAIR_WAIT_SECS=1 ed_run "$root" || rc=$?
    chmod u+w "$root/pkg"
    # Assert
    if [ "$rc" -ne 0 ] && grep -q "could not take the repair lock .*Permission denied" "$root/stderr" &&
           ! grep -q "waiting for the repair" "$root/stderr"; then
        pass "ensure-deps: a lock that cannot be made fails at once"
    else
        fail "ensure-deps: a lock that cannot be made fails at once" "rc=$rc $(cat "$root/stderr")"
    fi
    scrap "$root"
}

t_ensure_deps_reinstalls_a_tree_an_install_was_cut_short_in() {
    local root; root="$(ed_fixture)"
    # Arrange: a private tree `npm ls` accepts, but with no .package-lock.json,
    # as a killed `npm ci` leaves it.
    mkdir -p "$root/pkg/node_modules" && echo ok > "$root/pkg/node_modules/.ok"
    # Act
    ed_run "$root"
    # Assert
    if grep -q '^npm ci' "$root/npm.log" && [ -f "$root/pkg/node_modules/.package-lock.json" ]; then
        pass "ensure-deps: a tree an install was cut short in is reinstalled"
    else
        fail "ensure-deps: a tree an install was cut short in is reinstalled" "$(cat "$root/npm.log")"
    fi
    scrap "$root"
}

t_ensure_deps_releases_the_install_lock() {
    local root; root="$(ed_fixture)"
    ed_run "$root"
    if [ -f "$root/pkg/node_modules/.ok" ] && [ ! -e "$root/pkg/.node_modules.lock" ]; then
        pass "ensure-deps: the install lock is released once the install ends"
    else
        fail "ensure-deps: the install lock is released once the install ends" "$(ls -a "$root/pkg")"
    fi
    scrap "$root"
}

t_ensure_deps_releases_the_install_lock_when_the_install_fails() {
    local root; root="$(ed_fixture)"
    printf '#!/bin/bash\necho "npm $*" >> "$ED_LOG"\n[ "${1:-}" = ci ] && exit 7\nexit 1\n' > "$root/bin/npm"
    ed_run "$root" || true
    if [ ! -e "$root/pkg/.node_modules.lock" ]; then
        pass "ensure-deps: a failed install releases the install lock"
    else
        fail "ensure-deps: a failed install releases the install lock" "$(ls -a "$root/pkg")"
    fi
    scrap "$root"
}

t_ensure_deps_fails_when_the_install_fails() {
    local root; root="$(ed_fixture)"
    # A private tree an install was cut short in, so the install is private.
    mkdir -p "$root/pkg/node_modules"
    printf '#!/bin/bash\necho "npm $*" >> "$ED_LOG"\n[ "${1:-}" = ci ] && exit 7\nexit 1\n' > "$root/bin/npm"
    local rc=0
    ed_run "$root" || rc=$?
    if [ "$rc" -eq 7 ]; then
        pass "ensure-deps: a failed install fails with npm's own status"
    else
        fail "ensure-deps: a failed install fails with npm's own status" "rc=$rc"
    fi
    scrap "$root"
}

# ---------------------------------------------------------------------------
# ensure-e2e-deps.sh — the e2e suite provisions its own npm deps.
#
# The fixture is a copy of the Zettel bin/ beside a stub ensure-deps.sh
# that logs the package it was handed and exits EED_FAIL_STATUS for the
# package named by EED_FAIL_PACKAGE.
eed_fixture() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    # THE ROOT IS NORMALIZED, because the scripts under test name packages by
    # a path they resolved with cd: a TMPDIR ending in "/" (macOS's own
    # /var/folders/.../T/) made this root carry a "//" the scripts' paths do
    # not, and EED_ROOT then stripped nothing.
    root="$(cd "$root" && pwd)"
    mkdir -p "$root/bin" "$root/tools/build" "$root/tools/test" "$root/src/shim/claude" "$root/src/webapp" "$root/tests/e2e"
    cp "$THIS_DIR/../test/ensure-e2e-deps.sh" "$THIS_DIR/../test/test-e2e.sh" "$root/tools/test/"
    cat > "$root/tools/build/ensure-deps.sh" <<'EOF'
#!/bin/bash
echo "ensure-deps ${1#"$EED_ROOT"/}" >> "$EED_LOG"
[ "${1#"$EED_ROOT"/}" = "${EED_FAIL_PACKAGE:-}" ] && exit "$EED_FAIL_STATUS"
exit 0
EOF
    mkdir -p "$root/stubs"
    cat > "$root/stubs/go" <<'EOF'
#!/bin/bash
echo "go $* in ${PWD##*/}" >> "$EED_LOG"
EOF
    chmod +x "$root/tools/build/ensure-deps.sh" "$root/stubs/go"
    echo "$root"
}

eed_run() {
    local root="$1"; shift
    EED_ROOT="$root" EED_LOG="$root/log" ZETTEL_BACKGROUND_PRIORITY=1 \
        PATH="$root/stubs:$PATH" "$@" 2>"$root/stderr"
}

t_ensure_e2e_deps_ensures_every_e2e_package() {
    local root; root="$(eed_fixture)"
    local rc=0
    eed_run "$root" bash "$root/tools/test/ensure-e2e-deps.sh" || rc=$?
    if [ "$rc" -eq 0 ] &&
        [ "$(cat "$root/log")" = "$(printf 'ensure-deps src/shim/claude\nensure-deps src/webapp')" ]; then
        pass "ensure-e2e-deps: the shim and the webapp are both ensured through ensure-deps.sh"
    else
        fail "ensure-e2e-deps: the shim and the webapp are both ensured through ensure-deps.sh" "rc=$rc log=$(cat "$root/log")"
    fi
    scrap "$root"
}

t_ensure_e2e_deps_fails_naming_the_package() {
    local root; root="$(eed_fixture)"
    local rc=0
    EED_FAIL_PACKAGE=src/shim/claude EED_FAIL_STATUS=5 \
        eed_run "$root" bash "$root/tools/test/ensure-e2e-deps.sh" || rc=$?
    if [ "$rc" -eq 5 ] &&
        grep -q 'ERROR: ensuring the npm deps of src/shim/claude .* failed with exit 5' "$root/stderr" &&
        ! grep -q 'ensure-deps src/webapp' "$root/log"; then
        pass "ensure-e2e-deps: a failed package fails with its status, named, and stops there"
    else
        fail "ensure-e2e-deps: a failed package fails with its status, named, and stops there" "rc=$rc stderr=$(cat "$root/stderr")"
    fi
    scrap "$root"
}

t_test_e2e_ensures_deps_before_the_suite() {
    local root; root="$(eed_fixture)"
    local rc=0
    eed_run "$root" bash "$root/tools/test/test-e2e.sh" >/dev/null || rc=$?
    if [ "$rc" -eq 0 ] &&
        [ "$(cat "$root/log")" = "$(printf 'ensure-deps src/shim/claude\nensure-deps src/webapp\ngo test ./... in e2e')" ]; then
        pass "test-e2e: the suite's npm deps are ensured before go test runs"
    else
        fail "test-e2e: the suite's npm deps are ensured before go test runs" "rc=$rc log=$(cat "$root/log")"
    fi
    scrap "$root"
}

t_test_e2e_never_runs_the_suite_without_its_deps() {
    local root; root="$(eed_fixture)"
    local rc=0
    EED_FAIL_PACKAGE=src/webapp EED_FAIL_STATUS=4 \
        eed_run "$root" bash "$root/tools/test/test-e2e.sh" >/dev/null || rc=$?
    if [ "$rc" -eq 4 ] && ! grep -q '^go ' "$root/log"; then
        pass "test-e2e: deps that cannot be ensured fail the suite before go test runs"
    else
        fail "test-e2e: deps that cannot be ensured fail the suite before go test runs" "rc=$rc log=$(cat "$root/log")"
    fi
    scrap "$root"
}

# Every unsandboxed e2e runner provisions deps through the one helper, never
# by hand-rolling its own package list.
t_e2e_runners_share_ensure_e2e_deps() {
    local runner bad=""
    for runner in test-e2e.sh e2e-perf.sh; do
        grep -q '"\$THIS_DIR/ensure-e2e-deps.sh"' "$THIS_DIR/../test/$runner" || bad="$bad $runner(no helper)"
        grep -Eq '/ensure-deps\.sh"|^[[:space:]]*npm[[:space:]]' "$THIS_DIR/../test/$runner" && bad="$bad $runner(hand-rolled)"
    done
    if [ -z "$bad" ]; then
        pass "e2e runners: every runner provisions npm deps through ensure-e2e-deps.sh"
    else
        fail "e2e runners: every runner provisions npm deps through ensure-e2e-deps.sh" "$bad"
    fi
}

# --- the self-healing store ---------------------------------------------------
#
# A store entry that EXISTS but does not satisfy its lockfile (emptied through a
# link on 2026-09-23, or left partial) is repaired in place, under a per-entry
# mkdir lock, into a fresh tree swapped in by rename. The npm stub here judges a
# tree by its `.ok` marker, records every call with its cwd, and REFUSES to
# install through a symlinked node_modules, recording the violation.

# make_heal_npm BINDIR — the store-aware npm stub. NPM_FAIL_IN_TREES=1 makes an
# install inside a store entry's fresh tree fail, so the repair itself fails.
make_heal_npm() {
    cat > "$1/npm" <<'NPM'
#!/bin/bash
echo "npm $* @ $PWD" >> "$STUB_LOG"
case "${1:-}" in
    ls) [ -f node_modules/.ok ]; exit $? ;;
    ci|install)
        if [ -L node_modules ]; then
            echo "INSTALL-THROUGH-LINK $PWD" >> "$STUB_LOG"
            exit 70
        fi
        case "$PWD" in
            */.trees/*) [ "${NPM_FAIL_IN_TREES:-0}" = 1 ] && exit 9 ;;
        esac
        rm -rf node_modules
        mkdir -p node_modules && echo ok > node_modules/.ok && "$(dirname "$0")/write-npm-record" node_modules ;;
esac
exit 0
NPM
    chmod +x "$1/npm"
}

# heal_fixture — a tree whose webapp links a store entry that EXISTS, keyed by
# the webapp's own manifest, with an EMPTY node_modules. Echoes the root.
heal_fixture() {
    local root key entry
    root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_stubbed_tree "$root"; make_heal_npm "$root/stubs"
    key="$(store_key_of "$root/src/webapp/package.json")"
    entry="$root/store/webapp-$key"
    mkdir -p "$entry/node_modules"
    cp "$root/src/webapp/package.json" "$entry/package.json"
    rm -rf "$root/src/webapp/node_modules"
    ln -s "$entry/node_modules" "$root/src/webapp/node_modules"
    : > "$root/stub.log"
    echo "$root"
}

# heal_entry ROOT — the store entry heal_fixture's webapp links.
heal_entry() {
    echo "$1/store/webapp-$(store_key_of "$1/src/webapp/package.json")"
}

# heal_lock ENTRY — the entry's repair lock, as lib-node-store.sh names it.
heal_lock() {
    echo "$(dirname "$1")/.$(basename "$1").lock"
}

t_heal_empty_entry_repaired() {
    local root entry; root="$(heal_fixture)"; entry="$(heal_entry "$root")"
    run_script "$root" deps >/dev/null 2>"$root/err"
    if [ -f "$root/src/webapp/node_modules/.ok" ] && [ -L "$root/src/webapp/node_modules" ] &&
           [ "$(readlink "$root/src/webapp/node_modules")" = "$entry/node_modules" ] &&
           grep -q 'REPAIRING' "$root/err"; then
        pass "heal: an EMPTY store entry is repaired in place, loudly, and the link is kept"
    else
        fail "heal: an EMPTY store entry is repaired in place" "err: $(cat "$root/err") log: $(cat "$root/stub.log")"
    fi
    scrap "$root"
}

t_heal_partial_entry_repaired() {
    local root entry; root="$(heal_fixture)"; entry="$(heal_entry "$root")"
    echo half > "$entry/node_modules/half-installed"
    run_script "$root" deps >/dev/null 2>"$root/err"
    if [ -f "$entry/node_modules/.ok" ] && [ ! -e "$entry/node_modules/half-installed" ] &&
           [ -f "$(echo "$entry"/.trees/retired-*)/half-installed" ]; then
        pass "heal: a PARTIAL store entry is replaced by a whole fresh tree, the broken one retired"
    else
        fail "heal: a PARTIAL store entry is repaired" "err: $(cat "$root/err") trees: $(ls -a "$entry/.trees" 2>&1)"
    fi
    scrap "$root"
}

t_heal_never_installs_through_a_link() {
    local root; root="$(heal_fixture)"
    run_script "$root" deps >/dev/null 2>"$root/err"
    if grep -qE 'npm (ci|install)' "$root/stub.log" && ! grep -q 'INSTALL-THROUGH-LINK' "$root/stub.log"; then
        pass "heal: the repair installs into a fresh tree, never through a symlink"
    else
        fail "heal: the repair never installs through a symlink" "log: $(cat "$root/stub.log")"
    fi
    scrap "$root"
}

t_heal_keeps_a_replaced_tree_for_a_day() {
    local root entry old; root="$(heal_fixture)"; entry="$(heal_entry "$root")"
    run_script "$root" deps >/dev/null 2>"$root/err"
    old="$(cd -P "$entry/node_modules/.." && pwd)"
    # The swapped-in tree breaks too; the second repair replaces the LINK. The
    # tree is long installed, so only its retirement can make it young.
    chmod u+w "$old/node_modules"; rm "$entry/node_modules/.ok"; echo lazy > "$old/node_modules/imported-lazily"
    touch -t 202001010000 "$old"
    run_script "$root" deps >/dev/null 2>"$root/err"
    if [ -L "$entry/node_modules" ] && [ -f "$entry/node_modules/.ok" ] &&
           [ "$(cd -P "$entry/node_modules/.." && pwd)" != "$old" ] &&
           [ -f "$old/node_modules/imported-lazily" ]; then
        pass "heal: a tree a repair replaces is kept for what still runs on it"
    else
        fail "heal: a tree a repair replaces is kept for what still runs on it" "err: $(cat "$root/err") trees: $(ls -a "$entry/.trees" 2>&1)"
    fi
    scrap "$root"
}

t_heal_removes_a_tree_retired_over_a_day_ago() {
    local root entry; root="$(heal_fixture)"; entry="$(heal_entry "$root")"
    mkdir -p "$entry/.trees/old/node_modules" "$entry/.trees/young/node_modules"
    touch -t 202001010000 "$entry/.trees/old"
    run_script "$root" deps >/dev/null 2>"$root/err"
    if [ -f "$entry/node_modules/.ok" ] && [ ! -e "$entry/.trees/old" ] && [ -d "$entry/.trees/young" ] &&
           grep -q "removed $entry/.trees/old" "$root/err"; then
        pass "heal: the next repair of an entry removes its trees retired over a day ago"
    else
        fail "heal: the next repair of an entry removes its trees retired over a day ago" "err: $(cat "$root/err") trees: $(ls -a "$entry/.trees" 2>&1)"
    fi
    scrap "$root"
}

# heal_lockfile_entry ROOT — give heal_fixture's webapp a lockfile of one
# package and link it to that lockfile's whole store entry. Echoes the entry.
heal_lockfile_entry() {
    local root="$1" entry
    echo '{"lockfileVersion":3,"packages":{"":{"name":"webapp"},"node_modules/a":{"version":"1.0.0","resolved":"r/a","integrity":"sha-a"}}}' > "$root/src/webapp/package-lock.json"
    entry="$root/store/webapp-$(store_key_of "$root/src/webapp/package-lock.json")"
    mkdir -p "$entry"
    cp "$root/src/webapp/package.json" "$root/src/webapp/package-lock.json" "$entry/"
    ed_complete_tree "$entry/node_modules"
    echo mine > "$entry/node_modules/sentinel"
    rm "$root/src/webapp/node_modules"; ln -s "$entry/node_modules" "$root/src/webapp/node_modules"
    echo "$entry"
}

# The defect of 2026-12-23: every package on disk is the lockfile's, `npm ls`
# passes, and the record is another lockfile's.
t_heal_repairs_a_record_of_another_lockfile() {
    local root entry; root="$(heal_fixture)"; entry="$(heal_lockfile_entry "$root")"
    sed -i.bak 's/1\.0\.0/2.0.0/' "$entry/node_modules/.package-lock.json"
    run_script "$root" deps >/dev/null 2>"$root/err"
    if [ ! -e "$entry/node_modules/sentinel" ] && grep -q '"version":"1.0.0"' "$entry/node_modules/.package-lock.json" &&
           [ "$(readlink "$root/src/webapp/node_modules")" = "$entry/node_modules" ] &&
           grep -q '^\[node-store\].*node_modules/a is installed at 2.0.0 but package-lock.json names 1.0.0' "$root/err"; then
        pass "heal: an entry whose record is another lockfile's is repaired, naming the first package that differs"
    else
        fail "heal: an entry whose record is another lockfile's is repaired" "err: $(cat "$root/err") log: $(cat "$root/stub.log")"
    fi
    scrap "$root"
}

t_heal_leaves_a_record_of_its_lockfile_alone() {
    local root entry; root="$(heal_fixture)"; entry="$(heal_lockfile_entry "$root")"
    # The first run only makes the tree read-only (the read-only group's).
    run_script "$root" deps >/dev/null 2>&1
    run_script "$root" deps >/dev/null 2>"$root/err"
    if [ -f "$entry/node_modules/sentinel" ] && ! grep -qE 'npm (ci|install)' "$root/stub.log" && [ ! -s "$root/err" ]; then
        pass "heal: an entry whose record is its lockfile's is left alone"
    else
        fail "heal: an entry whose record is its lockfile's is left alone" "err: $(cat "$root/err") log: $(cat "$root/stub.log")"
    fi
    scrap "$root"
}

# What npm has just installed is never judged damaged: each check that did
# would reinstall, in every worktree at once.
t_heal_a_fresh_install_is_complete_on_the_next_check() {
    local root entry; root="$(heal_fixture)"; entry="$(heal_lockfile_entry "$root")"
    rm "$entry/node_modules/.ok"
    heal_ensure_deps "$root"
    local installs; installs="$(grep -cE '^npm (ci|install)' "$root/stub.log")"
    : > "$root/stub.log"
    heal_ensure_deps "$root"
    if [ "$installs" -eq 1 ] && ! grep -qE 'npm (ci|install)' "$root/stub.log" && [ ! -s "$root/err" ] &&
           [ -L "$root/src/webapp/node_modules" ]; then
        pass "heal: a tree npm has just installed is complete, and a second ensure-deps installs nothing"
    else
        fail "heal: a tree npm has just installed is complete, and a second ensure-deps installs nothing" "installs: $installs err: $(cat "$root/err") log: $(cat "$root/stub.log")"
    fi
    scrap "$root"
}

# An install that comes out wrong never takes the place of the tree there.
t_heal_an_incomplete_fresh_install_is_not_swapped_in() {
    local root entry rc=0; root="$(heal_fixture)"; entry="$(heal_lockfile_entry "$root")"
    sed -i.bak 's/1\.0\.0/2.0.0/' "$entry/node_modules/.package-lock.json"
    printf '#!/bin/bash\necho "{}" > "$1/.package-lock.json"\n' > "$root/stubs/write-npm-record"
    run_script "$root" deps >/dev/null 2>"$root/err" || rc=$?
    if [ "$rc" -ne 0 ] && [ -f "$entry/node_modules/sentinel" ] && [ -z "$(ls -A "$entry/.trees")" ] &&
           grep -q 'the fresh install for .* does not satisfy its lockfile: .*node_modules/a is in package-lock.json but not installed' "$root/err"; then
        pass "heal: a fresh install that does not satisfy the lockfile fails loudly and replaces nothing"
    else
        fail "heal: a fresh install that does not satisfy the lockfile replaces nothing" "rc=$rc err: $(cat "$root/err") trees: $(ls -a "$entry/.trees")"
    fi
    scrap "$root"
}

# Another worktree's repair may land between any two of ensure-deps' checks. The
# npm stub lands it right after answering the check numbered LAND_AT.
t_ensure_deps_keeps_the_link_whenever_another_repair_lands() {
    local root entry at bad=""
    for at in 1 2 3; do
        root="$(heal_fixture)"; entry="$(heal_entry "$root")"
        cat > "$root/stubs/npm" <<'NPM'
#!/bin/bash
echo "npm $* @ $PWD" >> "$STUB_LOG"
case "${1:-}" in
    ls)
        rc=0; [ -f node_modules/.ok ] || rc=1
        if [ "$(grep -c '^npm ls' "$STUB_LOG")" -eq "$LAND_AT" ]; then touch "$ENTRY/node_modules/.ok" "$ENTRY/node_modules/.package-lock.json"; fi
        exit "$rc" ;;
    ci|install) mkdir -p node_modules && touch node_modules/.ok node_modules/.package-lock.json ;;
esac
NPM
        LAND_AT="$at" ENTRY="$entry" heal_ensure_deps "$root"
        if [ ! -L "$root/src/webapp/node_modules" ] || [ ! -f "$root/src/webapp/node_modules/.ok" ]; then
            bad="$bad [after check $at: $(cat "$root/err")]"
        fi
        scrap "$root"
    done
    if [ -z "$bad" ]; then
        pass "ensure-deps: another worktree's repair landing between two checks never sends the package private"
    else
        fail "ensure-deps: another worktree's repair landing between two checks never sends the package private" "$bad"
    fi
}

# The store's rule and the test runner's (tools/test/runner/internal/reuse/npm.go) are
# held to one file of cases.
t_heal_record_rule_agrees_with_the_test_runners() {
    local root dir bad="" want got rc count=0; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_heal_npm "$root"
    node -e '
        const fs = require("fs"), path = require("path");
        JSON.parse(fs.readFileSync(process.argv[1], "utf8")).forEach((c, i) => {
            const dir = path.join(process.argv[2], `case-${i}`), tree = path.join(dir, "node_modules");
            fs.mkdirSync(tree, { recursive: true });
            fs.writeFileSync(path.join(tree, ".ok"), "");
            fs.writeFileSync(path.join(dir, "package-lock.json"), JSON.stringify(c.lock));
            if (c.record !== null) {
                fs.writeFileSync(path.join(tree, ".package-lock.json"), typeof c.record === "string" ? c.record : JSON.stringify(c.record));
            }
            fs.writeFileSync(path.join(dir, "name"), c.name);
            fs.writeFileSync(path.join(dir, "agree"), c.agree ? "0" : "1");
            fs.writeFileSync(path.join(dir, "mismatch"), c.mismatch ?? "");
        });
    ' "$THIS_DIR/../test/runner/internal/reuse/testdata/npm-records.json" "$root"
    for dir in "$root"/case-*; do
        count=$((count + 1)); rc=0
        got="$(in_node_store node_tree_record_mismatch "$dir")" || true
        STUB_LOG="$root/stub.log" PATH="$root:$PATH" in_node_store node_tree_complete "$dir" || rc=$?
        want="$(cat "$dir/mismatch")"
        [ "$rc" -eq "$(cat "$dir/agree")" ] || bad="$bad [$(cat "$dir/name"): complete answered $rc]"
        # A record that cannot be read is named in each program's own words.
        if [ -n "$want" ] || [ "$rc" -eq 0 ]; then
            [ "$got" = "$want" ] || bad="$bad [$(cat "$dir/name"): said '$got', want '$want']"
        else
            [ -n "$got" ] || bad="$bad [$(cat "$dir/name"): said nothing]"
        fi
    done
    if [ "$count" -gt 1 ] && [ -z "$bad" ]; then
        pass "heal: the store judges every case of the test runner's record rule as the runner does"
    else
        fail "heal: the store judges every case of the test runner's record rule as the runner does" "$count cases:$bad"
    fi
    scrap "$root"
}

# A caller that asks for one package after another gets each one's own entry,
# or none: never the entry of the package before.
t_store_answers_are_each_packages_own() {
    local root bad target entry got; root="$(cd "$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")" && pwd -P)"
    mkdir -p "$root/locked" "$root/unlocked" "$root/empty"
    echo '{"lockfileVersion":3}' > "$root/locked/package-lock.json"; echo '{}' > "$root/locked/package.json"
    echo '{"name":"u"}' > "$root/unlocked/package.json"
    wrong_store_answers() {
        load_node_store_entry "$root/locked" && [ "$NODE_STORE_ENTRY" = "$root/store/locked-$(store_key_of "$root/locked/package-lock.json")" ] || echo locked
        load_node_store_entry "$root/unlocked" && [ "$NODE_STORE_ENTRY" = "$root/store/unlocked-$(store_key_of "$root/unlocked/package.json")" ] || echo unlocked
        ! load_node_store_entry "$root/empty" && [ -z "$NODE_STORE_ENTRY" ] || echo empty
        ZETTEL_NODE_STORE=""; ZETTEL_HOME="$root/home"
        load_node_store_root && [ "$NODE_STORE_ROOT" = "$root/home/node-store" ] || echo home
        ZETTEL_HOME=relative
        ! load_node_store_root 2>/dev/null && [ -z "$NODE_STORE_ROOT" ] || echo no-home
    }
    ZETTEL_NODE_STORE="$root/store" in_node_store wrong_store_answers > "$root/bad"
    # What links into the store: an entry directly under it, however the link is
    # spelled, and nothing else.
    mkdir -p "$root/store/e-1/node_modules" "$root/store/deep/e-2/node_modules" "$root/other/node_modules"
    while IFS='|' read -r target entry; do
        ln -sfn "$root/$target" "$root/link"
        got="$(ZETTEL_NODE_STORE="$root/store" in_node_store node_store_entry_of_link "$root/link")" || true
        [ "$got" = "${entry:+$root/$entry}" ] || echo "link:$target=$got" >> "$root/bad"
    done <<'LINKS'
store/e-1/node_modules|store/e-1
store/e-1/node_modules/|store/e-1
store/e-1//node_modules|store/e-1
store/gone/node_modules|store/gone
store/e-1|
store/deep/e-2/node_modules|
other/node_modules|
LINKS
    bad="$(paste -sd' ' - < "$root/bad")"
    if [ -z "$bad" ]; then
        pass "store: each package gets its own entry or none, and only a link to an entry names one"
    else
        fail "store: each package gets its own entry or none, and only a link to an entry names one" "wrong: $bad"
    fi
    rm -rf "$root"
}

t_heal_a_changed_lockfile_relinks() {
    local root old new; root="$(heal_fixture)"; old="$(heal_lockfile_entry "$root")"
    touch -t 202001010000 "$old"
    sed -i.bak 's/1\.0\.0/2.0.0/' "$root/src/webapp/package-lock.json"
    new="$root/store/webapp-$(store_key_of "$root/src/webapp/package-lock.json")"
    # The run mints an entry, so it sweeps too: the old one, that nothing links
    # any more, stays for its grace window.
    WORKTREE_ROOTS="$root" run_script "$root" deps >"$root/out" 2>"$root/err"
    if [ "$(readlink "$root/src/webapp/node_modules")" = "$new/node_modules" ] &&
           grep -q '"version":"2.0.0"' "$root/src/webapp/node_modules/.package-lock.json" &&
           [ -f "$old/node_modules/sentinel" ] && grep -q "is another lockfile's" "$root/err" &&
           grep -q 'gc:' "$root/out" && ! grep -q 'INSTALL-THROUGH-LINK' "$root/stub.log"; then
        pass "deps: a changed lockfile links its own entry, installed when missing, and leaves the old one"
    else
        fail "deps: a changed lockfile links its own entry" "err: $(cat "$root/err") out: $(cat "$root/out") log: $(cat "$root/stub.log")"
    fi
    scrap "$root"
}

t_heal_a_changed_lockfile_links_an_entry_already_there() {
    local root old new; root="$(heal_fixture)"; old="$(heal_entry "$root")"; new="$(heal_lockfile_entry "$root")"
    rm "$root/src/webapp/node_modules"; ln -s "$old/node_modules" "$root/src/webapp/node_modules"
    run_script "$root" deps >/dev/null 2>"$root/err"
    # The old entry is broken, and stays so: nobody asked for its lockfile.
    if [ "$(readlink "$root/src/webapp/node_modules")" = "$new/node_modules" ] && [ -f "$new/node_modules/sentinel" ] &&
           [ -z "$(ls -A "$old/node_modules")" ] && ! grep -qE 'npm (ci|install)' "$root/stub.log"; then
        pass "deps: a changed lockfile links an entry another checkout installed, installing nothing"
    else
        fail "deps: a changed lockfile links an entry another checkout installed" "err: $(cat "$root/err") log: $(cat "$root/stub.log")"
    fi
    scrap "$root"
}

t_heal_a_changed_lockfile_that_cannot_install_keeps_the_link() {
    local root old rc=0; root="$(heal_fixture)"; old="$(heal_lockfile_entry "$root")"
    sed -i.bak 's/1\.0\.0/2.0.0/' "$root/src/webapp/package-lock.json"
    NPM_FAIL_IN_TREES=1 run_script "$root" deps >/dev/null 2>"$root/err" || rc=$?
    if [ "$rc" -ne 0 ] && [ "$(readlink "$root/src/webapp/node_modules")" = "$old/node_modules" ] &&
           [ -f "$old/node_modules/sentinel" ] && grep -q 'could not be installed' "$root/err"; then
        pass "deps: a changed lockfile whose entry cannot be installed fails loudly and keeps the old link"
    else
        fail "deps: a changed lockfile whose entry cannot be installed fails loudly" "rc=$rc err: $(cat "$root/err")"
    fi
    scrap "$root"
}

t_heal_a_link_outside_the_store_is_left_alone() {
    local root; root="$(heal_fixture)"
    mkdir -p "$root/elsewhere/node_modules"
    rm "$root/src/webapp/node_modules"; ln -s "$root/elsewhere/node_modules" "$root/src/webapp/node_modules"
    run_script "$root" deps >/dev/null 2>"$root/err"
    if [ "$(readlink "$root/src/webapp/node_modules")" = "$root/elsewhere/node_modules" ] && ! grep -qE 'npm (ci|install)' "$root/stub.log"; then
        pass "deps: a link to a tree outside the store is left alone"
    else
        fail "deps: a link to a tree outside the store is left alone" "err: $(cat "$root/err")"
    fi
    scrap "$root"
}

t_heal_healthy_entry_untouched() {
    local root entry; root="$(heal_fixture)"; entry="$(heal_entry "$root")"
    ed_complete_tree "$entry/node_modules"
    echo mine > "$entry/node_modules/sentinel"
    # The first run only makes the tree read-only (the read-only group's).
    run_script "$root" deps >/dev/null 2>&1
    run_script "$root" deps >/dev/null 2>"$root/err"
    if [ -f "$entry/node_modules/sentinel" ] && [ ! -L "$entry/node_modules" ] &&
           ! grep -qE 'npm (ci|install)' "$root/stub.log" && ! grep -q 'node-store' "$root/err"; then
        pass "heal: a HEALTHY store entry is left exactly as it is"
    else
        fail "heal: a healthy store entry is untouched" "err: $(cat "$root/err") log: $(cat "$root/stub.log")"
    fi
    scrap "$root"
}

t_heal_waits_for_a_concurrent_repair_then_skips() {
    local root entry lock fifo line pid rc=0 saw=0
    root="$(heal_fixture)"; entry="$(heal_entry "$root")"; lock="$(heal_lock "$entry")"
    # A live holder: this harness itself.
    mkdir -p "$lock"; echo "$$" > "$lock/pid"
    fifo="$root/err.fifo"; mkfifo "$fifo"
    run_script "$root" deps >/dev/null 2>"$fifo" &
    pid=$!
    exec 3<"$fifo"
    # The waiter's own announcement is the synchronization point: no sleeps.
    while IFS= read -r -t 30 -u 3 line; do
        echo "$line" >> "$root/err"
        case "$line" in *waiting*) saw=1; break ;; esac
    done
    # The holder finishes ITS repair and releases the lock.
    ed_complete_tree "$entry/node_modules"
    rm -rf "$lock"
    cat <&3 >> "$root/err"
    exec 3<&-
    wait "$pid" || rc=$?
    if [ "$saw" -eq 1 ] && [ "$rc" -eq 0 ] && grep -q 'repaired concurrently; skipping' "$root/err" &&
           ! grep -qE 'npm (ci|install)' "$root/stub.log"; then
        pass "heal: a second repairer waits for the holder's lock, re-checks, and skips"
    else
        fail "heal: a concurrent repair waits then skips" "saw=$saw rc=$rc err: $(cat "$root/err")"
    fi
    scrap "$root"
}

t_heal_breaks_a_dead_holders_lock() {
    local root entry lock dead
    root="$(heal_fixture)"; entry="$(heal_entry "$root")"; lock="$(heal_lock "$entry")"
    true & dead=$!
    wait "$dead"
    mkdir -p "$lock"; echo "$dead" > "$lock/pid"
    run_script "$root" deps >/dev/null 2>"$root/err"
    if grep -q "breaking .*pid $dead" "$root/err" && [ -f "$entry/node_modules/.ok" ] && [ ! -d "$lock" ]; then
        pass "heal: a lock whose holder is dead is broken, loudly, and the repair proceeds"
    else
        fail "heal: a dead holder's lock is broken" "err: $(cat "$root/err")"
    fi
    scrap "$root"
}

t_heal_gives_up_a_wait_that_times_out() {
    local root entry lock rc=0
    root="$(heal_fixture)"; entry="$(heal_entry "$root")"; lock="$(heal_lock "$entry")"
    mkdir -p "$lock"; echo "$$" > "$lock/pid"
    ZETTEL_NODE_STORE_REPAIR_WAIT_SECS=0 run_script "$root" deps >/dev/null 2>"$root/err" || rc=$?
    if [ "$rc" -ne 0 ] && grep -q 'gave up waiting' "$root/err" && ! grep -qE 'npm (ci|install)' "$root/stub.log"; then
        pass "heal: a repair that cannot get the lock in time fails loudly and installs nothing"
    else
        fail "heal: a timed-out wait fails loudly" "rc=$rc err: $(cat "$root/err")"
    fi
    scrap "$root"
}

t_heal_failed_repair_fails_the_build_loudly() {
    local root entry rc=0
    root="$(heal_fixture)"; entry="$(heal_entry "$root")"
    echo half > "$entry/node_modules/half-installed"
    NPM_FAIL_IN_TREES=1 run_script "$root" deps >/dev/null 2>"$root/err" || rc=$?
    if [ "$rc" -ne 0 ] && grep -q 'FAILED' "$root/err" && grep -q 'could not be repaired' "$root/err" &&
           [ -f "$entry/node_modules/half-installed" ] && [ -z "$(ls -A "$entry/.trees" 2>/dev/null)" ] &&
           [ ! -d "$(heal_lock "$entry")" ]; then
        pass "heal: a failed repair fails deps loudly, leaves the live tree as it was, and releases the lock"
    else
        fail "heal: a failed repair fails loudly" "rc=$rc err: $(cat "$root/err")"
    fi
    scrap "$root"
}

# heal_ensure_deps ROOT — ensure-deps over heal_fixture: the package is the
# webapp, the store is the fixture's, and npm is the store-aware stub.
heal_ensure_deps() {
    local root="$1"
    STUB_LOG="$root/stub.log" ZETTEL_NODE_STORE="$root/store" \
        PATH="$root/stubs:$PATH" bash "$THIS_DIR/ensure-deps.sh" "$root/src/webapp" 2>"$root/err"
}

t_ensure_deps_repairs_a_broken_entry_keeping_the_link() {
    local root entry; root="$(heal_fixture)"; entry="$(heal_entry "$root")"
    heal_ensure_deps "$root"
    if [ -L "$root/src/webapp/node_modules" ] && [ -f "$entry/node_modules/.ok" ] &&
           grep -q 'repaired the store entry' "$root/err" && ! grep -q 'INSTALL-THROUGH-LINK' "$root/stub.log"; then
        pass "ensure-deps: a broken store entry is repaired in place and the link is kept"
    else
        fail "ensure-deps: a broken store entry is repaired keeping the link" "err: $(cat "$root/err")"
    fi
    scrap "$root"
}

t_ensure_deps_falls_back_loudly_when_the_repair_fails() {
    local root; root="$(heal_fixture)"
    NPM_FAIL_IN_TREES=1 heal_ensure_deps "$root"
    if [ -d "$root/src/webapp/node_modules" ] && [ ! -L "$root/src/webapp/node_modules" ] &&
           [ -f "$root/src/webapp/node_modules/.ok" ] && grep -q 'REPAIRING the store entry .* FAILED' "$root/err" &&
           grep -q 'removing the LINK only' "$root/err"; then
        pass "ensure-deps: a failed repair falls back to a private install, loudly"
    else
        fail "ensure-deps: a failed repair falls back loudly" "err: $(cat "$root/err")"
    fi
    scrap "$root"
}

# heal_lock_aware_npm ROOT — an npm stub whose `npm ls` passes only when the
# tree was installed from the manifest beside it, as the real one judges a
# package whose lockfile changed under its link. The fixture has no lockfile,
# so its package.json keys the store entry and the store runs `npm install`.
heal_lock_aware_npm() {
    cat > "$1/stubs/npm" <<'NPM'
#!/usr/bin/env bash
echo "npm $* @ $PWD" >> "$STUB_LOG"
case "${1:-}" in
    ls) cmp -s package.json node_modules/.package-lock.json ;;
    ci|install)
        if [ -L node_modules ]; then echo "INSTALL-THROUGH-LINK $PWD" >> "$STUB_LOG"; exit 70; fi
        mkdir -p node_modules && cp package.json node_modules/.package-lock.json ;;
esac
NPM
    chmod +x "$1/stubs/npm"
}

# heal_changed_lockfile ROOT — change the package's manifest, so its lockfile's
# store entry is no longer the one node_modules links.
heal_changed_lockfile() {
    printf '{"name":"webapp","devDependencies":{"new":"1"}}\n' > "$1/src/webapp/package.json"
}

t_ensure_deps_links_the_changed_lockfiles_entry() {
    local state root old new
    for state in whole broken; do
        root="$(heal_fixture)"; old="$(heal_entry "$root")"
        heal_lock_aware_npm "$root"
        [ "$state" = broken ] || cp "$root/src/webapp/package.json" "$old/node_modules/.package-lock.json"
        echo mine > "$old/node_modules/sentinel"
        heal_changed_lockfile "$root"
        new="$(heal_entry "$root")"
        heal_ensure_deps "$root"
        if [ "$old" != "$new" ] && [ "$(readlink "$root/src/webapp/node_modules")" = "$new/node_modules" ] &&
               cmp -s "$root/src/webapp/package.json" "$root/src/webapp/node_modules/.package-lock.json" &&
               [ -f "$old/node_modules/sentinel" ] && ! grep -q 'INSTALL-THROUGH-LINK' "$root/stub.log" &&
               [ "$(grep -cE '^npm (ci|install)' "$root/stub.log")" -eq 1 ] && grep -q "is another lockfile's" "$root/err"; then
            pass "ensure-deps: a changed lockfile links its own store entry and leaves the old one, $state, alone"
        else
            fail "ensure-deps: a changed lockfile links its own store entry, the old one $state" "err: $(cat "$root/err") log: $(cat "$root/stub.log")"
        fi
        scrap "$root"
    done
}

t_ensure_deps_goes_private_when_the_entry_it_linked_does_not_satisfy_it() {
    local root new; root="$(heal_fixture)"
    # `npm ls` passes in a store entry and in a private tree, never through
    # the package's link: its manifest and lockfile disagree.
    cat > "$root/stubs/npm" <<'NPM'
#!/usr/bin/env bash
echo "npm $* @ $PWD" >> "$STUB_LOG"
case "${1:-}" in
    ls) [ -f node_modules/.package-lock.json ] && { [ "${PWD##*/}" != webapp ] || [ ! -L node_modules ]; } ;;
    ci|install)
        if [ -L node_modules ]; then echo "INSTALL-THROUGH-LINK $PWD" >> "$STUB_LOG"; exit 70; fi
        mkdir -p node_modules && touch node_modules/.package-lock.json ;;
esac
NPM
    chmod +x "$root/stubs/npm"
    heal_changed_lockfile "$root"
    new="$(heal_entry "$root")"
    heal_ensure_deps "$root"
    if [ -d "$root/src/webapp/node_modules" ] && [ ! -L "$root/src/webapp/node_modules" ] &&
           [ -f "$new/node_modules/.package-lock.json" ] && ! grep -q 'INSTALL-THROUGH-LINK' "$root/stub.log" &&
           grep -q 'the store entry of this lockfile does not satisfy' "$root/err"; then
        pass "ensure-deps: a new link whose tree does not satisfy the package goes private, loudly"
    else
        fail "ensure-deps: a new link whose tree does not satisfy the package goes private" "err: $(cat "$root/err") log: $(cat "$root/stub.log")"
    fi
    scrap "$root"
}

t_ensure_deps_goes_private_when_its_own_lockfiles_entry_does_not_satisfy_it() {
    local root entry; root="$(heal_fixture)"; entry="$(heal_entry "$root")"
    ed_complete_tree "$entry/node_modules"
    echo mine > "$entry/node_modules/sentinel"
    # The entry of this very lockfile is whole, yet this package's `npm ls`
    # fails through the link: its package.json and lockfile disagree. The
    # marker in the package is how the stub says so.
    touch "$root/src/webapp/disagrees"
    cat > "$root/stubs/npm" <<'NPM'
#!/bin/bash
echo "npm $* @ $PWD" >> "$STUB_LOG"
case "${1:-}" in
    ls)
        if [ -f disagrees ]; then [ -f node_modules/.private ]; else [ -f node_modules/.ok ]; fi
        exit $? ;;
    ci)
        if [ -L node_modules ]; then echo "INSTALL-THROUGH-LINK $PWD" >> "$STUB_LOG"; exit 70; fi
        mkdir -p node_modules && touch node_modules/.private node_modules/.package-lock.json ;;
esac
exit 0
NPM
    chmod +x "$root/stubs/npm"
    heal_ensure_deps "$root"
    if [ -f "$entry/node_modules/sentinel" ] && [ ! -L "$root/src/webapp/node_modules" ] &&
           grep -q 'its own lockfile but not this package' "$root/err"; then
        pass "ensure-deps: an entry of this lockfile that does not satisfy the package is left alone and the package goes private"
    else
        fail "ensure-deps: an entry of this lockfile that does not satisfy the package goes private" "err: $(cat "$root/err")"
    fi
    scrap "$root"
}

# --- read-only trees ----------------------------------------------------------
#
# A finished tree of the store takes no write through a checkout's link
# (lib-node-store.sh's node_store_seal), but in the directories tools keep there.

# seal_fixture — heal_fixture with its webapp linked to its lockfile's whole
# entry (heal_lockfile_entry), a package `dep` and an old vitest cache in it, as
# one installed before trees were read-only. Echoes the root.
seal_fixture() {
    local root entry; root="$(heal_fixture)"; entry="$(heal_lockfile_entry "$root")"
    mkdir -p "$entry/node_modules/dep/lib" "$entry/node_modules/.vitest-cache/old"
    echo v1 > "$entry/node_modules/dep/lib/index.js"
    echo "$root"
}

# seal_entry_of ROOT — the store entry ROOT's webapp lockfile keys.
seal_entry_of() {
    echo "$1/store/webapp-$(store_key_of "$1/src/webapp/package-lock.json")"
}

# seal_unlocked TREE — print what of node_modules TREE may still be written,
# outside the directories that stay writable. A TREE that is not there is said,
# so an absent tree never reads as a locked one.
seal_unlocked() {
    if [ ! -f "$1/.package-lock.json" ]; then echo "no tree at $1"; return; fi
    ( cd "$1" && find . -path ./.cache -prune -o -path ./.vite -prune -o -path ./.vite-temp -prune -o \
        -path ./.vitest-cache -prune -o ! -type l -perm -u+w -print )
}

# seal_state TREE — every path of TREE with its mode, and its record's text.
seal_state() {
    ( cd "$1" && find . -exec ls -ld {} + | awk '{print $1, $5, $NF}' && cat .package-lock.json dep/lib/index.js )
}

# seal_failing_chmod BINDIR [CALLS] — a chmod that refuses, as one on another
# user's files would, after CALLS calls (default 0) that work.
seal_failing_chmod() {
    cat > "$1/chmod" <<EOF2
#!/usr/bin/env bash
echo x >> "$1/chmod.calls"
[ "\$(wc -l < "$1/chmod.calls")" -le "${2:-0}" ] && exec /bin/chmod "\$@"
echo "chmod: refused" >&2
exit 1
EOF2
    /bin/chmod +x "$1/chmod"
}

# What npm does through a link: rewrite the record, empty a package, replace a
# file, add a package.
t_seal_a_write_through_a_link_changes_nothing() {
    local root link before after bad=""; root="$(seal_fixture)"; link="$root/src/webapp/node_modules"
    run_script "$root" deps >/dev/null 2>"$root/err"
    before="$(seal_state "$link/")"
    ( echo '{}' > "$link/.package-lock.json" ) 2>/dev/null && bad="$bad record"
    rm -rf "$link/dep" 2>/dev/null && bad="$bad package"
    ( echo v2 > "$link/dep/lib/index.js" ) 2>/dev/null && bad="$bad file"
    mkdir "$link/added" 2>/dev/null && bad="$bad added"
    after="$(seal_state "$link/")"
    if [ -z "$bad" ] && [ "$before" = "$after" ]; then
        pass "read-only: a write through a checkout's link fails and changes nothing"
    else
        fail "read-only: a write through a checkout's link fails and changes nothing" "written:$bad before: $before after: $after"
    fi
    scrap "$root"
}

t_seal_a_fresh_install_is_read_only() {
    local root entry left; root="$(seal_fixture)"; entry="$(seal_entry_of "$root")"
    rm -rf "$entry" "$root/src/webapp/node_modules"
    run_script "$root" deps >/dev/null 2>"$root/err"
    left="$(seal_unlocked "$entry/node_modules/")"
    if [ -f "$entry/node_modules/.ok" ] && [ -z "$left" ]; then
        pass "read-only: a tree the store installs is read-only once it is linked"
    else
        fail "read-only: a tree the store installs is read-only" "writable: $left err: $(cat "$root/err")"
    fi
    scrap "$root"
}

print_writable_dirs() { echo "${NODE_STORE_WRITABLE_DIRS[*]}"; }

t_seal_the_listed_directories_stay_writable() {
    local root entry name bad="" names; root="$(seal_fixture)"; entry="$(seal_entry_of "$root")"
    names="$(in_node_store print_writable_dirs)"
    run_script "$root" deps >/dev/null 2>"$root/err"
    for name in $names; do
        ( echo x > "$entry/node_modules/$name/made" && mkdir "$entry/node_modules/$name/sub" ) 2>/dev/null || bad="$bad $name"
    done
    ( echo x > "$entry/node_modules/.vitest-cache/old/made" ) 2>/dev/null || bad="$bad .vitest-cache/old"
    if [ "$names" = ".cache .vite .vite-temp .vitest-cache" ] && [ -z "$bad" ]; then
        pass "read-only: the directories tools write to are made and stay writable, what they hold included"
    else
        fail "read-only: the directories tools write to stay writable" "list: $names refused:$bad"
    fi
    scrap "$root"
}

t_seal_deps_locks_an_entry_installed_before() {
    local root entry left; root="$(seal_fixture)"; entry="$(seal_entry_of "$root")"
    run_script "$root" deps >/dev/null 2>"$root/err"
    left="$(seal_unlocked "$entry/node_modules/")"
    if [ -z "$left" ] && [ -f "$entry/node_modules/sentinel" ] && grep -q "making $entry read-only" "$root/err" &&
           ! grep -qE 'npm (ci|install)' "$root/stub.log" && [ ! -e "$(heal_lock "$entry")" ]; then
        pass "read-only: deps makes a whole entry installed before read-only, in place, and says so"
    else
        fail "read-only: deps makes a whole entry installed before read-only" "writable: $left err: $(cat "$root/err")"
    fi
    scrap "$root"
}

t_seal_ensure_deps_locks_an_entry_installed_before() {
    local root entry left again; root="$(seal_fixture)"; entry="$(seal_entry_of "$root")"
    heal_ensure_deps "$root"
    left="$(seal_unlocked "$entry/node_modules/")"
    heal_ensure_deps "$root"; again="$(cat "$root/err")"
    if [ -z "$left" ] && [ -z "$again" ] && [ -L "$root/src/webapp/node_modules" ] && ! grep -qE 'npm (ci|install)' "$root/stub.log"; then
        pass "read-only: ensure-deps makes a whole entry installed before read-only, once"
    else
        fail "read-only: ensure-deps makes a whole entry installed before read-only, once" "writable: $left second run: $again"
    fi
    scrap "$root"
}

t_seal_a_lock_cut_short_is_finished() {
    local root entry left record=locked; root="$(seal_fixture)"; entry="$(seal_entry_of "$root")"
    # Cut short once the packages are locked and before the record is.
    seal_failing_chmod "$root/stubs" 1
    heal_ensure_deps "$root" || true
    [ -w "$entry/node_modules/.package-lock.json" ] && [ ! -w "$entry/node_modules/dep" ] && record=last
    rm "$root/stubs/chmod"
    heal_ensure_deps "$root"
    left="$(seal_unlocked "$entry/node_modules/")"
    if [ "$record" = last ] && [ -z "$left" ]; then
        pass "read-only: a tree whose locking was cut short is locked whole by the next check"
    else
        fail "read-only: a tree whose locking was cut short is locked whole by the next check" "record $record, writable: $left err: $(cat "$root/err")"
    fi
    scrap "$root"
}

t_seal_a_removal_cut_short_is_locked_again() {
    local root entry open left rc=0; root="$(seal_fixture)"; entry="$(seal_entry_of "$root")"
    heal_ensure_deps "$root"
    # Cut short once the permission is back and before anything is removed.
    mkdir "$root/norm"; printf '#!/usr/bin/env bash\nexit 1\n' > "$root/norm/rm"; chmod +x "$root/norm/rm"
    PATH="$root/norm:$PATH" in_node_store node_store_remove "$entry" || rc=$?
    open="$(seal_unlocked "$entry/node_modules/")"
    heal_ensure_deps "$root"
    left="$(seal_unlocked "$entry/node_modules/")"
    if [ "$rc" -ne 0 ] && [ -n "$open" ] && [ -z "$left" ] && [ -f "$entry/node_modules/sentinel" ]; then
        pass "read-only: a tree whose removal was cut short is locked again by the next check"
    else
        fail "read-only: a tree whose removal was cut short is locked again by the next check" "rc=$rc opened: $open writable: $left err: $(cat "$root/err")"
    fi
    scrap "$root"
}

t_seal_a_tree_that_is_gone_is_not_made_again() {
    local root rc=0; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    in_node_store node_store_seal "$root/gone/node_modules" 2>/dev/null || rc=$?
    if [ "$rc" -ne 0 ] && [ ! -e "$root/gone" ]; then
        pass "read-only: locking a tree that is gone fails and makes nothing"
    else
        fail "read-only: locking a tree that is gone fails and makes nothing" "rc=$rc $(find "$root")"
    fi
    scrap "$root"
}

# What an older version of the lock leaves when it is killed before it writes
# its pid.
t_seal_a_lock_naming_no_holder_blocks_nothing() {
    local root entry rc=0; root="$(seal_fixture)"; entry="$(seal_entry_of "$root")"
    mkdir "$(heal_lock "$entry")"
    ZETTEL_NODE_STORE_REPAIR_WAIT_SECS=0 heal_ensure_deps "$root" || rc=$?
    if [ "$rc" -eq 0 ] && [ -z "$(seal_unlocked "$entry/node_modules/")" ] && [ ! -e "$(heal_lock "$entry")" ]; then
        pass "read-only: a repair lock naming no holder is taken over, waiting for nobody"
    else
        fail "read-only: a repair lock naming no holder is taken over, waiting for nobody" "rc=$rc err: $(cat "$root/err")"
    fi
    scrap "$root"
}

# Two waiters may both find a holder dead. The slower must not break the lock
# the faster has taken since.
t_seal_breaking_a_dead_holders_lock_spares_a_new_one() {
    local root entry lock dead rc=0; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    entry="$root/webapp-0"; lock="$(heal_lock "$entry")"
    true & dead=$!
    wait "$dead"
    mkdir -p "$lock"; : > "$lock/holder.$dead"
    # The faster waiter's lock is there by the time the slower acts on the dead
    # holder's name, which it read before.
    lock_taken_since() {
        node_store_say() { command rm -rf "$lock"; mkdir "$lock"; : > "$lock/holder.$PPID"; }
        node_store_try_lock "$entry"
    }
    in_node_store lock_taken_since || rc=$?
    if [ "$rc" -eq 1 ] && [ "$(ls "$lock")" = "holder.$PPID" ] && [ -z "$(find "$root" -name '*.lock.*')" ]; then
        pass "read-only: breaking a dead holder's lock leaves one taken since alone"
    else
        fail "read-only: breaking a dead holder's lock leaves one taken since alone" "rc=$rc $(find "$root")"
    fi
    scrap "$root"
}

t_seal_a_private_install_stays_writable() {
    local root; root="$(seal_fixture)"
    rm "$root/src/webapp/node_modules"
    ed_complete_tree "$root/src/webapp/node_modules"
    heal_ensure_deps "$root"
    if ( echo mine > "$root/src/webapp/node_modules/added" ) 2>/dev/null && [ -w "$root/src/webapp/node_modules/.package-lock.json" ]; then
        pass "read-only: a checkout's private install is left writable"
    else
        fail "read-only: a checkout's private install is left writable" "err: $(cat "$root/err")"
    fi
    scrap "$root"
}

t_seal_a_changed_lockfile_installs_beside_a_locked_entry() {
    local root old new before; root="$(seal_fixture)"; old="$(seal_entry_of "$root")"
    run_script "$root" deps >/dev/null 2>"$root/err"
    before="$(seal_state "$old/node_modules/")"
    sed -i.bak 's/1\.0\.0/2.0.0/' "$root/src/webapp/package-lock.json"; new="$(seal_entry_of "$root")"
    run_script "$root" deps >/dev/null 2>"$root/err"
    if [ "$new" != "$old" ] && [ "$(readlink "$root/src/webapp/node_modules")" = "$new/node_modules" ] &&
           grep -q '"version":"2.0.0"' "$new/node_modules/.package-lock.json" && [ -z "$(seal_unlocked "$new/node_modules/")" ] &&
           [ "$(seal_state "$old/node_modules/")" = "$before" ]; then
        pass "read-only: a changed lockfile installs and links its own entry beside a locked one"
    else
        fail "read-only: a changed lockfile installs and links its own entry beside a locked one" "link: $(readlink "$root/src/webapp/node_modules") err: $(cat "$root/err")"
    fi
    scrap "$root"
}

# A locked tree can still break (a person gives the permission back), in either
# shape an entry has: its node_modules a directory, or a link to a tree.
t_seal_a_broken_locked_entry_is_repaired() {
    local root entry shape bad=""; root="$(seal_fixture)"; entry="$(seal_entry_of "$root")"
    run_script "$root" deps >/dev/null 2>"$root/err"
    for shape in directory link; do
        chmod u+w "$entry/node_modules/"; rm -f "$entry/node_modules/.ok"; chmod a-w "$entry/node_modules/"
        run_script "$root" deps >/dev/null 2>"$root/err" || bad="$bad $shape(failed)"
        [ -f "$entry/node_modules/.ok" ] && [ -L "$entry/node_modules" ] && [ -z "$(seal_unlocked "$entry/node_modules/")" ] || bad="$bad $shape"
    done
    if [ -z "$bad" ]; then
        pass "read-only: a locked entry that broke is repaired, whichever shape it has"
    else
        fail "read-only: a locked entry that broke is repaired" "bad:$bad err: $(cat "$root/err")"
    fi
    scrap "$root"
}

t_seal_gc_removes_a_locked_entry() {
    local root dead locked; root="$(seal_fixture)"; dead="$root/store/webapp-deadbeefdeadbeef"
    run_script "$root" deps >/dev/null 2>"$root/err"
    cp -Rp "$(seal_entry_of "$root")" "$dead"
    age_entries "$root/store"
    locked="$(seal_unlocked "$dead/node_modules/")"
    WORKTREE_ROOTS="$root" run_script "$root" gc >"$root/gc.log" 2>&1
    if [ -z "$locked" ] && [ ! -e "$dead" ] && [ -d "$(seal_entry_of "$root")" ] && grep -q 'collecting webapp-deadbeefdeadbeef' "$root/gc.log"; then
        pass "read-only: gc removes a locked entry nothing references"
    else
        fail "read-only: gc removes a locked entry nothing references" "$(cat "$root/gc.log")"
    fi
    scrap "$root"
}

t_seal_gc_removes_a_locked_retired_tree() {
    local root entry locked; root="$(seal_fixture)"; entry="$(seal_entry_of "$root")"
    run_script "$root" deps >/dev/null 2>"$root/err"
    mkdir -p "$entry/.trees/old"
    cp -Rp "$entry/node_modules/" "$entry/.trees/old/node_modules"
    touch -t 202001010000 "$entry/.trees/old"
    locked="$(seal_unlocked "$entry/.trees/old/node_modules/")"
    WORKTREE_ROOTS="$root" run_script "$root" gc >"$root/gc.log" 2>&1
    if [ -z "$locked" ] && [ ! -e "$entry/.trees/old" ] && [ -f "$entry/node_modules/.ok" ]; then
        pass "read-only: gc removes a locked tree retired over a day ago"
    else
        fail "read-only: gc removes a locked tree retired over a day ago" "$(cat "$root/gc.log")"
    fi
    scrap "$root"
}

t_seal_gc_leaves_an_entry_whose_lock_is_held() {
    local root dead; root="$(seal_fixture)"; dead="$root/store/webapp-deadbeefdeadbeef"
    seed_entry "$root/store" "$(basename "$dead")"
    age_entries "$root/store"
    mkdir "$(heal_lock "$dead")"; : > "$(heal_lock "$dead")/holder.$$"
    WORKTREE_ROOTS="$root" run_script "$root" gc >"$root/gc.log" 2>&1
    if [ -d "$dead" ] && [ -e "$(heal_lock "$dead")/holder.$$" ] && grep -q 'keep webapp-deadbeefdeadbeef (its entry' "$root/gc.log"; then
        pass "read-only: gc leaves an entry another process is repairing or locking"
    else
        fail "read-only: gc leaves an entry another process is repairing or locking" "$(cat "$root/gc.log")"
    fi
    scrap "$root"
}

t_seal_gc_keeps_an_entry_linked_during_the_sweep() {
    local root dead; root="$(seal_fixture)"; dead="$root/store/webapp-deadbeefdeadbeef"
    seed_entry "$root/store" "$(basename "$dead")"
    age_entries "$root/store"
    # The sweep measures an entry once it has judged it unreferenced: a checkout
    # links it right then.
    printf '#!/usr/bin/env bash\nln -sfn "%s/node_modules" "%s/src/webapp/node_modules"\necho 1\n' "$dead" "$root" > "$root/stubs/du"
    chmod +x "$root/stubs/du"
    WORKTREE_ROOTS="$root" run_script "$root" gc >"$root/gc.log" 2>&1
    if [ -d "$dead/node_modules" ] && grep -q 'keep webapp-deadbeefdeadbeef (referenced since' "$root/gc.log" &&
           [ ! -e "$(heal_lock "$dead")" ]; then
        pass "read-only: gc keeps an entry a checkout linked since the sweep began"
    else
        fail "read-only: gc keeps an entry a checkout linked since the sweep began" "$(cat "$root/gc.log")"
    fi
    scrap "$root"
}

t_seal_an_install_that_cannot_be_locked_links_nothing() {
    local root entry rc=0; root="$(seal_fixture)"; entry="$(seal_entry_of "$root")"
    rm -rf "$entry" "$root/src/webapp/node_modules"
    seal_failing_chmod "$root/stubs"
    run_script "$root" deps >/dev/null 2>"$root/err" || rc=$?
    if [ "$rc" -ne 0 ] && [ ! -e "$root/src/webapp/node_modules" ] && [ ! -e "$entry/node_modules" ] &&
           [ -z "$(ls -A "$entry/.trees")" ] && [ ! -e "$(heal_lock "$entry")" ] && grep -q 'could not make the fresh tree .* read-only' "$root/err"; then
        pass "read-only: an install that cannot be locked fails loudly and links nothing"
    else
        fail "read-only: an install that cannot be locked fails loudly and links nothing" "rc=$rc err: $(cat "$root/err")"
    fi
    scrap "$root"
}

t_seal_an_old_entry_that_cannot_be_locked_fails_loudly() {
    local root entry rc=0; root="$(seal_fixture)"; entry="$(seal_entry_of "$root")"
    seal_failing_chmod "$root/stubs"
    heal_ensure_deps "$root" || rc=$?
    if [ "$rc" -ne 0 ] && grep -q "could not make $entry read-only" "$root/err" && [ -f "$entry/node_modules/sentinel" ] &&
           [ ! -e "$(heal_lock "$entry")" ]; then
        pass "read-only: an entry that cannot be locked fails ensure-deps loudly and keeps its tree"
    else
        fail "read-only: an entry that cannot be locked fails ensure-deps loudly" "rc=$rc err: $(cat "$root/err")"
    fi
    scrap "$root"
}

# --- --looks-fresh: the answer that builds nothing ---------------------------

# looks_fresh_tree — a fixture every default target of which looks fresh, at
# ROOT, with an empty stub.log.
looks_fresh_tree() {
    ROOT="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_tree "$ROOT" nogit; make_stubs "$ROOT/stubs"
    mkdir -p "$ROOT/src/proto/ts" "$ROOT/src/proto/gen/ts" "$ROOT/src/proto/vocab" "$ROOT/src/logging/ts" "$ROOT/assets/glyphs" "$ROOT/.zettel"
    : > "$ROOT/tools/build/vite-server.mjs"; : > "$ROOT/tools/build/vite-server.d.mts"; : > "$ROOT/tools/test/require-background.mjs"
    : > "$ROOT/.zettel/lifecycle.yaml"
    make_fresh_artifacts_files "$ROOT"
    local name
    for name in shim webapp daemon shim-lock vendor-holder; do
        write_source_tree "$(tree_stamp_path "$ROOT" "$name")" an-id
    done
    : > "$ROOT/stub.log"
}

# later PATH... — write each file, dated after every stamp.
later() {
    local path
    for path in "$@"; do
        mkdir -p "$(dirname "$path")"; echo changed >> "$path"; touch -t 203001010000 "$path"
    done
}

t_looks_fresh_answers() {
    local label want change bad="" rc out
    while IFS='|' read -r label want change; do
        looks_fresh_tree
        eval "$change"
        rc=0; out="$(run_script "$ROOT" --looks-fresh 2>&1)" || rc=$?
        [ "$rc" -eq "$want" ] && [ ! -s "$ROOT/stub.log" ] || bad="$bad [$label: rc=$rc $out $(cat "$ROOT/stub.log")]"
        rm -rf "$ROOT"
    done <<'CASES'
nothing changed|0|:
an artifact older than its sources beside a newer stamp|0|touch -t 200001010000 "$ROOT/home/Zettel Home/bin/shim-lock"
a page source|1|later "$ROOT/src/webapp/src/main.ts"
the page itself|1|later "$ROOT/src/webapp/index.html"
a shim configuration file|1|later "$ROOT/src/shim/claude/build-options.mjs"
the generated messages a bundle takes in|1|later "$ROOT/src/proto/gen/ts/entry_pb.ts"
the shared vocabulary a page takes in|1|later "$ROOT/src/proto/vocab/words.json"
the server helper the page's configuration imports|1|later "$ROOT/tools/build/vite-server.mjs"
a helper of that helper|1|later "$ROOT/tools/test/require-background.mjs"
an image the page draws|1|later "$ROOT/assets/glyphs/idle.svg"
the deploy configuration the daemon carries|1|later "$ROOT/.zettel/lifecycle.yaml"
no deploy configuration|0|rm "$ROOT/.zettel/lifecycle.yaml"
a page test's coverage and caches|0|later "$ROOT/src/webapp/coverage/a.json" "$ROOT/src/webapp/.vite-cache/b" "$ROOT/src/webapp/node_modules/c"
a daemon source|1|later "$ROOT/src/daemon/cmd/zettel/main.go"
a module the daemon compiles in|1|later "$ROOT/src/proto/helpers/go/walk.go"
a module the vendor holder compiles in|1|later "$ROOT/src/logging/go/timestamp.go"
a file no build reads|0|later "$ROOT/src/daemon/AGENTS.md"
a program inside the daemon|0|later "$ROOT/src/daemon/bin/tool.go"
a service outside the default targets|0|later "$ROOT/src/store/main.go"
no artifact|1|rm "$ROOT/src/daemon/bin/zettel"
no stamp|1|rm "$ROOT/src/daemon/bin/.source-tree"
a source folder that is gone|1|rm -r "$ROOT/src/proto/gen/ts"
CASES
    if [ -z "$bad" ]; then pass "looks-fresh: answers by the stamps' times, and builds nothing"; else fail "looks-fresh: answers" "$bad"; fi
}

t_looks_fresh_asks_about_the_named_targets() {
    local bad="" rc
    looks_fresh_tree
    later "$ROOT/src/store/main.go"
    run_script "$ROOT" --looks-fresh daemon lock >/dev/null 2>&1 || bad="$bad [daemon and lock are fresh]"
    rc=0; run_script "$ROOT" --looks-fresh store >/dev/null 2>&1 || rc=$?
    [ "$rc" -eq 1 ] || bad="$bad [store: rc=$rc]"
    rc=0; run_script "$ROOT" --looks-fresh sockethold >/dev/null 2>&1 || rc=$?
    [ "$rc" -eq 1 ] || bad="$bad [a target with no source list: rc=$rc]"
    rm -rf "$ROOT"
    if [ -z "$bad" ]; then pass "looks-fresh: asks about the named targets, and one it cannot judge is worth a build"; else fail "looks-fresh: named targets" "$bad"; fi
}

# A source saved again with nothing changed leads to one run that finds the
# target fresh, and to no second one.
t_a_skipped_build_looks_fresh_afterward() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_tree "$root"; make_stubs "$root/stubs"; make_fresh_artifacts "$root"
    touch -t 202001010000 "$(tree_stamp_path "$root" daemon)"
    local before=0 after=0
    run_script "$root" --looks-fresh daemon >/dev/null 2>&1 || before=$?
    run_script "$root" daemon >/dev/null 2>&1
    run_script "$root" --looks-fresh daemon >/dev/null 2>&1 || after=$?
    if [ "$before" -eq 1 ] && [ "$after" -eq 0 ]; then
        pass "looks-fresh: a build that found the target fresh dates its stamp"
    else
        fail "looks-fresh: a skipped build dates the stamp" "before=$before after=$after"
    fi
    rm -rf "$root"
}

# A source saved while its target builds is not in the artifact for certain, so
# the finished build must not look fresh. The build tool's stand-in saves one.
t_a_source_saved_during_a_build_is_worth_another() {
    local how root rc bad=""
    for how in forced "with no artifact"; do
        root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
        make_tree "$root"; make_stubs "$root/stubs"; make_fresh_artifacts "$root"
        mv "$root/stubs/go" "$root/stubs/real-go"
        # shellcheck disable=SC2016 # the stand-in's own words
        printf '#!/bin/bash\n[ "$1" != build ] || touch "%s"\nexec "%s" "$@"\n' \
            "$root/src/daemon/cmd/zettel/main.go" "$root/stubs/real-go" > "$root/stubs/go"
        chmod +x "$root/stubs/go"
        if [ "$how" = forced ]; then
            run_script "$root" --force daemon >/dev/null 2>"$root/err" || bad="$bad [$how: $(cat "$root/err")]"
        else
            rm "$root/src/daemon/bin/zettel"
            run_script "$root" daemon >/dev/null 2>"$root/err" || bad="$bad [$how: $(cat "$root/err")]"
        fi
        rc=0; run_script "$root" --looks-fresh daemon >/dev/null 2>&1 || rc=$?
        [ "$rc" -eq 1 ] || bad="$bad [$how: looks fresh, rc=$rc]"
        rm -rf "$root"
    done
    if [ -z "$bad" ]; then pass "looks-fresh: a source saved during a build is worth another"; else fail "looks-fresh: saved during a build" "$bad"; fi
}

build_group_core() {
    t_looks_fresh_answers
    t_looks_fresh_asks_about_the_named_targets
    t_a_skipped_build_looks_fresh_afterward
    t_a_source_saved_during_a_build_is_worth_another
    t_all_fresh
    t_one_stale
    t_missing_artifact
    t_force
    t_deps_linked_from_store
    t_deps_links_every_npm_package
    t_deps_store_shared_across_worktrees
}

build_group_store_gc() {
    t_deps_lockfile_change_rekeys_store
    t_gc_collects_stranded_keeps_referenced
    t_gc_protects_symlink_target
    t_gc_protects_other_worktrees
    t_gc_protects_retired_package_places
    t_gc_skips_when_lock_held
    t_gc_releases_lock
    t_gc_dry_run_deletes_nothing
    t_gc_respects_grace_window
    t_gc_removes_only_old_retired_trees
    t_gc_dry_run_keeps_retired_trees
    t_gc_goes_on_past_a_tree_it_cannot_remove
    t_gc_runs_after_minting_an_entry
    t_gc_not_run_when_nothing_minted
}

build_group_stamps() {
    t_stamp_written_on_build
    t_stamp_marks_a_dirty_tree
    t_stamp_untouched_by_a_skipped_build
    t_no_git_leaves_no_stamp
    t_stale_source_with_space_in_name
    t_stale_source_with_glob_chars
    t_undeterminable_source_set_rebuilds
}

build_group_components() {
    t_services_fresh_then_shared_dependency_stales_both
    t_services_shared_logging_edit_rebuilds_both
    t_services_missing_shared_source_fails_loudly
    t_daemon_shared_proto_edit_rebuilds
    t_shim_bundle_and_stamp_share_one_revision
    t_build_mjs_stales_the_shim
    t_webapp_build_id_is_the_entry_hash
    t_webapp_build_id_written_by_a_skipped_build
    t_webapp_build_id_missing_entry_fails_loudly
    t_shim_helper_is_in_the_default_target_set lock shim-lock
    t_shim_helper_is_in_the_default_target_set vendor-holder vendor-holder
    t_shim_helper_installs_beside_shim_store lock shim-lock
    t_shim_helper_installs_beside_shim_store vendor-holder vendor-holder
}

build_group_revision_staleness() {
    t_committed_change_in_the_shim_sources_stales_the_shim
    t_committed_change_under_shim_test_keeps_the_shim_fresh
    t_committed_change_in_shared_logging_stales_the_daemon_not_the_webapp
    t_older_mtime_source_change_still_rebuilds
    t_unchanged_tree_skips_even_with_an_older_artifact
    t_dirty_tree_always_rebuilds
    t_change_outside_the_pathspec_leaves_the_system_fresh
    t_build_records_the_source_tree_stamp
    t_committed_lifecycle_config_change_stales_the_daemon
    t_in_place_go_builds_pass_buildvcs_false
    t_in_place_go_builds_pass_trimpath
    t_in_place_go_builds_run_without_the_module_index
    t_daemon_build_stamps_its_checkout
    t_every_go_build_goes_through_go_build
    t_every_go_build_passes_one_ldflags
    t_the_checkout_stamp_survives_a_space_in_the_path
    t_a_symlinked_checkout_builds_under_its_real_path
}

build_group_carried_config() {
    t_the_built_daemon_carries_the_lifecycle_config
    t_a_daemon_of_a_repository_with_no_config_carries_none
    t_out_reuse_declines_a_daemon_carrying_another_config
    t_a_build_that_claims_a_config_it_lacks_does_not_compile
    t_no_build_touches_the_snapshot_an_older_daemon_reads
}

build_group_healing() {
    t_heal_empty_entry_repaired
    t_heal_partial_entry_repaired
    t_heal_never_installs_through_a_link
    t_heal_keeps_a_replaced_tree_for_a_day
    t_heal_removes_a_tree_retired_over_a_day_ago
    t_heal_repairs_a_record_of_another_lockfile
    t_heal_leaves_a_record_of_its_lockfile_alone
    t_heal_a_fresh_install_is_complete_on_the_next_check
    t_heal_an_incomplete_fresh_install_is_not_swapped_in
    t_ensure_deps_keeps_the_link_whenever_another_repair_lands
    t_heal_record_rule_agrees_with_the_test_runners
    t_store_answers_are_each_packages_own
    t_heal_a_changed_lockfile_relinks
    t_heal_a_changed_lockfile_links_an_entry_already_there
    t_heal_a_changed_lockfile_that_cannot_install_keeps_the_link
    t_heal_a_link_outside_the_store_is_left_alone
    t_heal_healthy_entry_untouched
    t_heal_waits_for_a_concurrent_repair_then_skips
    t_heal_breaks_a_dead_holders_lock
    t_heal_gives_up_a_wait_that_times_out
    t_heal_failed_repair_fails_the_build_loudly
    t_ensure_deps_repairs_a_broken_entry_keeping_the_link
    t_ensure_deps_falls_back_loudly_when_the_repair_fails
    t_ensure_deps_goes_private_when_its_own_lockfiles_entry_does_not_satisfy_it
    t_ensure_deps_links_the_changed_lockfiles_entry
    t_ensure_deps_goes_private_when_the_entry_it_linked_does_not_satisfy_it
}

build_group_read_only() {
    t_seal_a_write_through_a_link_changes_nothing
    t_seal_a_fresh_install_is_read_only
    t_seal_the_listed_directories_stay_writable
    t_seal_deps_locks_an_entry_installed_before
    t_seal_ensure_deps_locks_an_entry_installed_before
    t_seal_a_lock_cut_short_is_finished
    t_seal_a_removal_cut_short_is_locked_again
    t_seal_a_tree_that_is_gone_is_not_made_again
    t_seal_a_lock_naming_no_holder_blocks_nothing
    t_seal_breaking_a_dead_holders_lock_spares_a_new_one
    t_seal_a_private_install_stays_writable
    t_seal_a_changed_lockfile_installs_beside_a_locked_entry
    t_seal_a_broken_locked_entry_is_repaired
    t_seal_gc_removes_a_locked_entry
    t_seal_gc_removes_a_locked_retired_tree
    t_seal_gc_leaves_an_entry_whose_lock_is_held
    t_seal_gc_keeps_an_entry_linked_during_the_sweep
    t_seal_an_install_that_cannot_be_locked_links_nothing
    t_seal_an_old_entry_that_cannot_be_locked_fails_loudly
}

build_group_dependencies() {
    t_ensure_deps_leaves_a_satisfied_link_alone
    t_ensure_deps_never_empties_the_store_through_a_link
    t_ensure_deps_installs_privately_in_place_of_an_unsatisfied_link
    t_ensure_deps_links_an_absent_tree_into_the_store
    t_ensure_deps_clears_the_vitest_cache_with_the_deps_it_was_made_on
    t_ensure_deps_fails_when_the_vitest_cache_cannot_be_cleared
    t_the_cleared_vitest_cache_is_the_one_every_package_uses
    t_ensure_deps_links_a_second_checkout_without_installing
    t_ensure_deps_fails_loudly_when_the_store_install_fails
    t_ensure_deps_kills_an_install_past_its_bound
    t_a_store_install_past_its_bound_fails_and_links_nothing
    t_ensure_deps_fails_when_the_install_fails
    t_ensure_deps_installs_nothing_a_lock_holder_already_installed
    t_ensure_deps_reinstalls_a_tree_an_install_was_cut_short_in
    t_ensure_deps_fails_at_once_when_the_install_lock_cannot_be_made
    t_ensure_deps_releases_the_install_lock
    t_ensure_deps_releases_the_install_lock_when_the_install_fails
    t_ensure_e2e_deps_ensures_every_e2e_package
    t_ensure_e2e_deps_fails_naming_the_package
    t_test_e2e_ensures_deps_before_the_suite
    t_test_e2e_never_runs_the_suite_without_its_deps
    t_e2e_runners_share_ensure_e2e_deps
}

# --- the installed record (lib-layout.sh) -----------------------------------

# A staging run reuses from where the checkout's installed record says an
# artifact stands, which after a landing that moves it is not where the tree
# builds it.
t_out_reuses_from_the_installed_record() {
    local root out log; root="$(new_staging_root fresh)"; STAGING_ROOT="$root"
    mkdir -p "$root/bin/was"
    mv "$root/src/daemon/bin/zettel" "$root/src/daemon/bin/.source-tree" "$root/bin/was/"
    printf '{"daemon":"bin/was/zettel","shim":"src/shim/claude/dist/main.js","webapp":"src/webapp/dist"}\n' \
        >"$root/.zettel/installed.json"
    out="$root/staging"
    log="$(run_script "$root" --out "$out" daemon)"
    if [ "$(outcome_of "$log" daemon)" = reused ] && cmp -s "$root/bin/was/zettel" "$out/daemon/bin/zettel"; then
        pass "record: a staging run reuses the artifact from where it is recorded as installed"
    else
        fail "record: a staging run reuses the artifact from where it is recorded as installed" "log: $log"
    fi
    rm -rf "$root"
}

# A build in place installs what it built where the layout names it, so the
# record follows; what it did not build keeps its recorded place.
t_in_place_records_what_it_built() {
    local root recorded; root="$(new_staging_root fresh)"; STAGING_ROOT="$root"
    printf '{"daemon":"bin/was/zettel","shim":"bin/was/main.js","webapp":"bin/was/dist"}\n' \
        >"$root/.zettel/installed.json"
    run_script "$root" daemon webapp >/dev/null
    recorded="$(jq -c . "$root/.zettel/installed.json")"
    if [ "$recorded" = '{"daemon":"src/daemon/bin/zettel","shim":"bin/was/main.js","webapp":"src/webapp/dist"}' ]; then
        pass "record: a build in place records where it installed what it built"
    else
        fail "record: a build in place records where it installed what it built" "record: $recorded"
    fi
    rm -rf "$root"
}

# A layout naming a place the build does not install to is refused, and no
# record claims an artifact stands there.
t_in_place_refuses_a_layout_naming_an_empty_place() {
    local root out rc=0; root="$(new_staging_root fresh)"; STAGING_ROOT="$root"
    jq '.artifacts.daemon = "daemon/elsewhere/zettel"' "$root/.zettel/layout.json" >"$root/.zettel/layout.next"
    mv "$root/.zettel/layout.next" "$root/.zettel/layout.json"
    out="$(run_script "$root" daemon 2>&1)" || rc=$?
    if [ "$rc" -ne 0 ] && [[ "$out" == *"daemon/elsewhere/zettel, where nothing stands"* ]] &&
           [ ! -e "$root/.zettel/installed.json" ]; then
        pass "record: a layout naming a place nothing was built is refused"
    else
        fail "record: a layout naming a place nothing was built is refused" "rc=$rc out: $out"
    fi
    rm -rf "$root"
}

build_group_staging() {
    t_the_script_takes_the_vocabularys_targets
    t_out_stages_the_shim
    t_out_stages_the_webapp
    t_out_stages_a_go_binary daemon
    local service
    for service in $(cache_bin_services); do
        t_out_stages_a_go_binary "$service"
    done
    t_launcher_stages_without_installing_and_installs_in_place
    t_out_writes_nothing_live
    t_in_place_fresh_fixture_builds_nothing
    t_in_place_launcher_stamps_the_installed_app
    t_in_place_launcher_is_judged_by_the_installed_app
    t_out_logs_a_built_target_with_its_source_tree
    t_out_go_builds_pass_buildvcs_false
    t_out_go_builds_pass_trimpath
    t_out_go_builds_link_without_dwarf
    t_out_refuses_a_relative_dir
    t_out_creates_an_absent_dir
    t_out_reuses_from_the_installed_record
    t_in_place_records_what_it_built
    t_in_place_refuses_a_layout_naming_an_empty_place
}

build_group_staging_reuse() {
    t_out_reuses_every_installed_artifact_of_an_unchanged_tree
    t_out_reuse_stamps_the_staged_artifact_like_a_fresh_build
    t_out_reuse_takes_the_webapp_build_id_from_the_copied_dist
    t_out_reuse_declines_a_dirty_tree
    t_out_reuse_declines_a_missing_stamp
    t_out_reuse_declines_a_mismatched_stamp
    t_out_reuse_declines_a_missing_artifact
    t_out_reuse_declines_a_binary_of_another_toolchain
    t_out_reuse_declines_a_daemon_built_for_another_checkout
    t_out_reuse_asks_the_go_command_of_every_go_binary
    t_out_reuse_declines_a_service_linked_with_debug_information
    t_out_reuse_declines_a_binary_with_no_build_id
    t_out_reuse_check_writes_nothing_live_and_links_once
    t_out_reuse_check_failing_build_fails_the_target
    t_out_reuse_copies_the_installed_launcher
}

# --- the proto target: generation only when proto's sources changed ---------

# generator_stamp_of ID — the generator stamp build-frontend.sh writes when the
# stub make's generator-id target answers ID.
generator_stamp_of() {
    printf '%s\n' "$1" | deploy_stamp_hash
}

# stamp_fresh_proto ROOT — record that the fixture's bindings were generated
# from the proto tree standing there now, by the stub's default generators.
stamp_fresh_proto() {
    write_source_tree "$1/src/proto/.source-tree" "$(deploy_stamp_source_id proto "$1" "")"
    write_source_tree "$1/src/proto/.generators" "$(generator_stamp_of generators-1)"
}

# proto_case ROOT — a fixture whose stub log is empty.
proto_case() {
    make_stubbed_tree "$1"; : > "$1/stub.log"
}

# proto_generated ROOT / proto_gated_only ROOT — what the proto target ran.
proto_generated() { grep -q "^make -C .*/proto all$" "$1/stub.log"; }
proto_gated_only() {
    grep -q "^make -C .*/proto codegen-gate$" "$1/stub.log" && ! proto_generated "$1"
}

t_proto_without_a_stamp_generates_and_stamps() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    proto_case "$root"
    local want; want="$(deploy_stamp_source_id proto "$root" "")"
    if run_script "$root" proto >/dev/null && proto_generated "$root" &&
           [ "$(read_source_tree "$root/src/proto/.source-tree")" = "$want" ]; then
        pass "proto: with no stamp it generates, then stamps the proto tree"
    else
        fail "proto: with no stamp it generates, then stamps the proto tree" \
             "stub.log: $(cat "$root/stub.log"); stamp: $(cat "$root/src/proto/.source-tree" 2>&1); want $want"
    fi
    rm -rf "$root"
}

t_proto_unchanged_tree_runs_only_the_gate() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    proto_case "$root"; stamp_fresh_proto "$root"
    if run_script "$root" proto >/dev/null && proto_gated_only "$root"; then
        pass "proto: an unchanged proto tree skips generation and still runs the codegen gate"
    else
        fail "proto: an unchanged proto tree skips generation and still runs the codegen gate" \
             "stub.log: $(cat "$root/stub.log")"
    fi
    rm -rf "$root"
}

t_proto_committed_schema_change_regenerates() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    proto_case "$root"; stamp_fresh_proto "$root"
    commit_change "$root" src/proto/src/conversation/v1/entry.proto "message M {}" "proto: add M"
    if run_script "$root" proto >/dev/null && proto_generated "$root"; then
        pass "proto: a committed schema change regenerates"
    else
        fail "proto: a committed schema change regenerates" "stub.log: $(cat "$root/stub.log")"
    fi
    rm -rf "$root"
}

t_proto_dirty_tree_regenerates() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    proto_case "$root"; stamp_fresh_proto "$root"
    printf '// uncommitted\n' >> "$root/src/proto/gen/go/proto.go"
    if run_script "$root" proto >/dev/null && proto_generated "$root"; then
        pass "proto: an uncommitted edit under proto, bindings included, regenerates"
    else
        fail "proto: an uncommitted edit under proto, bindings included, regenerates" \
             "stub.log: $(cat "$root/stub.log")"
    fi
    rm -rf "$root"
}

t_proto_change_outside_the_pathspec_runs_only_the_gate() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    proto_case "$root"; stamp_fresh_proto "$root"
    commit_change "$root" src/daemon/cmd/zettel/main.go "// edit" "daemon: edit"
    if run_script "$root" proto >/dev/null && proto_gated_only "$root"; then
        pass "proto: a commit outside proto skips generation and still runs the codegen gate"
    else
        fail "proto: a commit outside proto skips generation and still runs the codegen gate" \
             "stub.log: $(cat "$root/stub.log")"
    fi
    rm -rf "$root"
}

t_proto_force_regenerates() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    proto_case "$root"; stamp_fresh_proto "$root"
    if run_script "$root" --force proto >/dev/null && proto_generated "$root"; then
        pass "proto: --force regenerates an unchanged tree"
    else
        fail "proto: --force regenerates an unchanged tree" "stub.log: $(cat "$root/stub.log")"
    fi
    rm -rf "$root"
}

# The bindings are never staged, so a staging run consults the stamp too: the
# staging rule (every target built unconditionally) would regenerate on every
# deploy.
t_proto_staging_run_consults_the_stamp() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    proto_case "$root"; stamp_fresh_proto "$root"
    if run_script "$root" --out "$root/staging" proto >/dev/null && proto_gated_only "$root"; then
        pass "proto: a staging run skips generation of an unchanged tree"
    else
        fail "proto: a staging run skips generation of an unchanged tree" "stub.log: $(cat "$root/stub.log")"
    fi
    rm -rf "$root"
}

t_proto_failed_generation_fails_and_stamps_nothing() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    proto_case "$root"
    if ! FAKE_MAKE_FAIL=all run_script "$root" proto >/dev/null 2>&1 &&
           [ ! -e "$root/src/proto/.source-tree" ]; then
        pass "proto: a failed generation fails the build and writes no stamp"
    else
        fail "proto: a failed generation fails the build and writes no stamp" \
             "stub.log: $(cat "$root/stub.log"); stamp: $(cat "$root/src/proto/.source-tree" 2>&1)"
    fi
    rm -rf "$root"
}

t_proto_failed_gate_fails_an_unchanged_tree() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    proto_case "$root"; stamp_fresh_proto "$root"
    if ! FAKE_MAKE_FAIL=codegen-gate run_script "$root" proto >/dev/null 2>&1; then
        pass "proto: a failed codegen gate fails the build of an unchanged tree"
    else
        fail "proto: a failed codegen gate fails the build of an unchanged tree" \
             "stub.log: $(cat "$root/stub.log")"
    fi
    rm -rf "$root"
}

t_proto_generation_stamps_the_generators() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    proto_case "$root"
    local want; want="$(generator_stamp_of generators-1)"
    if run_script "$root" proto >/dev/null && proto_generated "$root" &&
           [ "$(read_source_tree "$root/src/proto/.generators")" = "$want" ]; then
        pass "proto: a generation stamps the identity of the generators it ran"
    else
        fail "proto: a generation stamps the identity of the generators it ran" \
             "stub.log: $(cat "$root/stub.log"); stamp: $(cat "$root/src/proto/.generators" 2>&1); want $want"
    fi
    rm -rf "$root"
}

t_proto_changed_generator_regenerates() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    proto_case "$root"; stamp_fresh_proto "$root"
    local want; want="$(generator_stamp_of generators-2)"
    if FAKE_GENERATOR_ID=generators-2 run_script "$root" proto >/dev/null && proto_generated "$root" &&
           [ "$(read_source_tree "$root/src/proto/.generators")" = "$want" ]; then
        pass "proto: a changed generator regenerates an unchanged tree and stamps the new generators"
    else
        fail "proto: a changed generator regenerates an unchanged tree and stamps the new generators" \
             "stub.log: $(cat "$root/stub.log"); stamp: $(cat "$root/src/proto/.generators" 2>&1); want $want"
    fi
    rm -rf "$root"
}

t_proto_missing_generator_stamp_regenerates() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    proto_case "$root"; stamp_fresh_proto "$root"
    rm -f "$root/src/proto/.generators"
    if run_script "$root" proto >/dev/null && proto_generated "$root"; then
        pass "proto: bindings with no generator stamp regenerate"
    else
        fail "proto: bindings with no generator stamp regenerate" "stub.log: $(cat "$root/stub.log")"
    fi
    rm -rf "$root"
}

# FAKE_MAKE_FAIL=generator-id fails both askings, the one before generation
# and the one after it, so the stamp is removed rather than kept.
t_proto_unknown_generators_regenerate_and_stamp_nothing() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    proto_case "$root"; stamp_fresh_proto "$root"
    local err
    if err="$(FAKE_MAKE_FAIL=generator-id run_script "$root" proto 2>&1 >/dev/null)" &&
           proto_generated "$root" && [ ! -e "$root/src/proto/.generators" ] &&
           grep -q "the generators' identity cannot be determined" <<<"$err"; then
        pass "proto: generators whose identity cannot be determined regenerate, say so, and leave no generator stamp"
    else
        fail "proto: generators whose identity cannot be determined regenerate, say so, and leave no generator stamp" \
             "stub.log: $(cat "$root/stub.log"); stderr: $err; stamp: $(cat "$root/src/proto/.generators" 2>&1)"
    fi
    rm -rf "$root"
}

t_proto_failed_generation_keeps_the_generator_stamp() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    proto_case "$root"; stamp_fresh_proto "$root"
    local want; want="$(generator_stamp_of generators-1)"
    if ! FAKE_GENERATOR_ID=generators-2 FAKE_MAKE_FAIL=all run_script "$root" proto >/dev/null 2>&1 &&
           [ "$(read_source_tree "$root/src/proto/.generators")" = "$want" ]; then
        pass "proto: a failed generation by changed generators fails and leaves the old generator stamp, so the next build regenerates"
    else
        fail "proto: a failed generation by changed generators fails and leaves the old generator stamp, so the next build regenerates" \
             "stub.log: $(cat "$root/stub.log"); stamp: $(cat "$root/src/proto/.generators" 2>&1); want $want"
    fi
    rm -rf "$root"
}

build_group_proto() {
    t_proto_without_a_stamp_generates_and_stamps
    t_proto_generation_stamps_the_generators
    t_proto_changed_generator_regenerates
    t_proto_missing_generator_stamp_regenerates
    t_proto_unknown_generators_regenerate_and_stamp_nothing
    t_proto_failed_generation_keeps_the_generator_stamp
    t_proto_unchanged_tree_runs_only_the_gate
    t_proto_committed_schema_change_regenerates
    t_proto_dirty_tree_regenerates
    t_proto_change_outside_the_pathspec_runs_only_the_gate
    t_proto_force_regenerates
    t_proto_staging_run_consults_the_stamp
    t_proto_failed_generation_fails_and_stamps_nothing
    t_proto_failed_gate_fails_an_unchanged_tree
}

# --- the webapp's production typecheck: incremental and seeded -------------

t_webapp_build_runs_under_the_seeded_typecheck() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_stubbed_tree "$root"; : > "$root/stub.log"
    if run_script "$root" --out "$root/staging" webapp >/dev/null &&
           grep -q "^testrun typecheck -name webapp -- npm run build -- --outDir $root/staging/webapp/dist --emptyOutDir (in .*/webapp)$" "$root/stub.log" &&
           grep -q "^npm run build -- --outDir" "$root/stub.log"; then
        pass "webapp: the build runs in the webapp under testrun's seeded typecheck"
    else
        fail "webapp: the build runs in the webapp under testrun's seeded typecheck" "stub.log: $(cat "$root/stub.log")"
    fi
    rm -rf "$root"
}

t_webapp_build_leaves_no_testrun_binary_behind() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_stubbed_tree "$root"; : > "$root/stub.log"
    mkdir -p "$root/tmp"
    if TMPDIR="$root/tmp" run_script "$root" webapp >/dev/null &&
           [ -z "$(ls -A "$root/tmp")" ]; then
        pass "webapp: the seeded typecheck removes the testrun binary it built"
    else
        fail "webapp: the seeded typecheck removes the testrun binary it built" "left: $(ls -A "$root/tmp")"
    fi
    rm -rf "$root"
}

t_webapp_failed_typecheck_fails_the_build() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_stubbed_tree "$root"; : > "$root/stub.log"
    if ! FAKE_TYPECHECK_FAIL=1 run_script "$root" webapp >/dev/null 2>&1 &&
           [ ! -e "$root/src/webapp/dist/.source-tree" ]; then
        pass "webapp: a failed seeded typecheck fails the build and stamps nothing"
    else
        fail "webapp: a failed seeded typecheck fails the build and stamps nothing" "stub.log: $(cat "$root/stub.log")"
    fi
    rm -rf "$root"
}

t_webapp_failed_testrun_build_fails_the_build() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    make_stubbed_tree "$root"; : > "$root/stub.log"
    if ! FAKE_GO_FAIL=testrun run_script "$root" webapp >/dev/null 2>&1 &&
           ! grep -q "^npm run build" "$root/stub.log"; then
        pass "webapp: a testrun binary that fails to build fails the build before it runs"
    else
        fail "webapp: a testrun binary that fails to build fails the build before it runs" "stub.log: $(cat "$root/stub.log")"
    fi
    rm -rf "$root"
}

build_group_webapp_typecheck() {
    t_webapp_build_runs_under_the_seeded_typecheck
    t_webapp_build_leaves_no_testrun_binary_behind
    t_webapp_failed_typecheck_fails_the_build
    t_webapp_failed_testrun_build_fails_the_build
}

build_pristine_fixtures
test_split_run core build_group_core
test_split_run store-gc build_group_store_gc
test_split_run stamps build_group_stamps
test_split_run components build_group_components
test_split_run revision-staleness build_group_revision_staleness
test_split_run carried-config build_group_carried_config
test_split_run healing build_group_healing
test_split_run read-only build_group_read_only
test_split_run dependencies build_group_dependencies
test_split_run staging build_group_staging
test_split_run staging-reuse build_group_staging_reuse
test_split_run proto build_group_proto
test_split_run webapp-typecheck build_group_webapp_typecheck

harness_finish
