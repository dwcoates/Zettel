#!/usr/bin/env bash

# shellcheck shell=bash
# shellcheck disable=SC2250,SC2292,SC2312,SC2310
# Opt-in (`-o all`) style checks, declined for the same reasons spelled out at
# the top of build-frontend.sh.
#
# lib-deploy-stamp.sh — the stamp vocabulary shared by build-frontend.sh and
# readiness-report.sh. Sourced, never executed.
#
# There are THREE INDEPENDENT stamp families here and conflating them is the
# whole reason this file exists:
#
#   1. BUILT-SHA stamps (`.built-sha` beside each artifact) answer "which
#      SOURCE REVISION is this artifact compiled from". Written by whoever
#      builds the artifact. Read by readiness-report.sh to compute how far
#      behind master a deployed artifact is. They say nothing about whether
#      anything is running that image.
#
#   2. SERVICE BUILD REPORTS (`<run dir>/<name>.build.json`) answer "is the
#      RUNNING launchd service executing the installed binary". Written by the
#      service ITSELF at boot (src/logging/go/buildreport): its pid and
#      the sha256 of the binary it was exec'd from. They are the
#      bounce-detection signal, and nothing here ever writes one — a report
#      written by anyone but the running process could say it runs a build it
#      does not.
#
#   3. SOURCE-TREE stamps (`.source-tree` beside each artifact) answer "which
#      SOURCE CONTENT is this artifact built from". They are what decides
#      whether a build is stale, and they are read by BOTH build-frontend.sh
#      (to decide whether to rebuild) and readiness-report.sh (to decide
#      whether the artifact is ready), off ONE pathspec table that also lives
#      here. That sharing is the point: a staleness rule and a readiness gate
#      that computed their own source sets could — and did — disagree, leaving
#      the gate reporting a system behind while the build insisted it was fresh
#      and refused to rebuild it.
#
# Family 2's file is owned by the Go package above, which the daemon's deploy
# (src/daemon/internal/deploy) reads too; the shape read here is that package's.
# All three live here so the scripts cannot drift apart on any.

# Every digest a stamp or a report is compared by comes from load_sha256, which
# lib-home.sh holds.
# shellcheck source=lib-home.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib-home.sh"

# ---- family 1: built-sha stamps -------------------------------------------

# source_revision DIR — echo the revision DIR's checkout is on, as
# "<sha>" or "<sha>-dirty" when DIR's subtree has uncommitted changes.
#
# Returns 1 (printing nothing) when DIR is not a git checkout or git is
# unavailable. Callers MUST treat that as "no stamp", never as a default:
# a guessed revision is worse than an absent one, because a report cannot
# tell a guess from a fact.
#
# Dirtiness is scoped to DIR's own subtree, not the whole repository: an
# unrelated edit elsewhere in a large checkout does not make THIS artifact a
# dirty build, and the repo-wide check would also cost a full-tree status on
# every build.
source_revision() {
    local dir="$1" sha
    command -v git >/dev/null 2>&1 || return 1
    sha="$(git -C "$dir" rev-parse HEAD 2>/dev/null)" || return 1
    [ -n "$sha" ] || return 1
    if [ -n "$(git -C "$dir" status --porcelain -- "$dir" 2>/dev/null)" ]; then
        printf '%s-dirty\n' "$sha"
    else
        printf '%s\n' "$sha"
    fi
}

# write_built_sha STAMP_FILE SOURCE_DIR — record SOURCE_DIR's revision beside a
# freshly built artifact.
#
# When the revision cannot be determined, any EXISTING stamp is removed rather
# than left in place: the artifact was just rebuilt, so an old stamp now
# describes a revision the artifact is not built from, which is exactly the
# guess the report must never see.
write_built_sha() {
    local stamp="$1" dir="$2" value
    if ! value="$(source_revision "$dir")"; then
        rm -f "$stamp"
        return 0
    fi
    mkdir -p "$(dirname "$stamp")"
    printf '%s\n' "$value" > "$stamp"
}

# write_built_sha_value STAMP_FILE VALUE — record an ALREADY-COMPUTED revision.
#
# This exists so a build that BAKES its revision into the artifact can stamp the
# very same value it baked, instead of computing the revision a second time and
# hoping the two agree. They can genuinely disagree: `source_revision` reports
# `-dirty` off a live working tree, which a build can enter and leave.
#
# An empty VALUE means "no revision", and any existing stamp is removed for the
# same reason write_built_sha removes one — an old stamp now describes a
# revision the artifact is not built from.
write_built_sha_value() {
    local stamp="$1" value="$2"
    if [ -z "$value" ]; then
        rm -f "$stamp"
        return 0
    fi
    mkdir -p "$(dirname "$stamp")"
    printf '%s\n' "$value" > "$stamp"
}

# load_stamp STAMP_FILE — leave the value a stamp of either family records in
# DEPLOY_STAMP_VALUE, or return 1, leaving it empty, when the stamp is missing or
# empty. A reader of many stamps calls this one, which starts no process.
DEPLOY_STAMP_VALUE=""
load_stamp() {
    DEPLOY_STAMP_VALUE=""
    [ -f "$1" ] || return 1
    IFS= read -r DEPLOY_STAMP_VALUE < "$1" || true
    [ -n "$DEPLOY_STAMP_VALUE" ]
}

# read_stamp STAMP_FILE — echo what load_stamp reads, or return 1.
read_stamp() {
    load_stamp "$1" || return 1
    printf '%s\n' "$DEPLOY_STAMP_VALUE"
}

# read_built_sha STAMP_FILE — echo the recorded revision, or return 1 when the
# stamp is missing or empty.
read_built_sha() { read_stamp "$1"; }

# built_sha_is_dirty VALUE — return 0 when a stamp value carries the dirty marker.
built_sha_is_dirty() {
    case "$1" in *-dirty) return 0 ;; *) return 1 ;; esac
}

# ---- family 2: service build reports --------------------------------------

binary_fingerprint() {
    load_sha256 < "$1" || return
    printf '%s\n' "$ZETTEL_SHA256"
}

# service_report_dir — the run directory the services write their reports in:
# $ZETTEL_LOCK_DIR when set, else `run` in Zettel's home. The same rule as
# buildreport.ResolveDir, so a harness that isolates the kernel locks isolates
# the reports with them.
service_report_dir() {
    if [ -n "${ZETTEL_LOCK_DIR:-}" ]; then
        printf '%s\n' "$ZETTEL_LOCK_DIR"
    else
        local home
        home="$(zettel_home)" || return
        printf '%s/run\n' "$home"
    fi
}

# read_service_report FILE — echo "<pid> <build>" from a report, or return 1
# when it does not parse.
#
# A report is a compact two-field JSON object, in either order: the Go services
# write {"pid":<n>,"build":"<hex>"}, and the launcher, whose Swift sorts the
# keys, writes {"build":"<hex>","pid":<n>}. The deploy reads both
# (buildreport.Read), so this must too. A sed over those two shapes is the whole
# parser; anything else — a truncated file, a hand edit, a future field — fails
# to match and is reported as unparseable, never read as a partial answer.
read_service_report() {
    local parsed
    parsed="$(sed -n \
        -e 's/^{"pid":\([1-9][0-9]*\),"build":"\([0-9a-f]\{64\}\)"}$/\1 \2/p' \
        -e 's/^{"build":"\([0-9a-f]\{64\}\)","pid":\([1-9][0-9]*\)}$/\2 \1/p' \
        "$1" 2>/dev/null)"
    [ -n "$parsed" ] || return 1
    printf '%s\n' "$parsed"
}

# service_needs_bounce BINARY NAME — return 0 when the RUNNING service NAME is
# not executing the installed BINARY, 1 when it is.
#
# The authority is the service's own report, not "did this build change the
# file": an install that restarted nothing leaves a new binary on disk while
# the live process still serves the old image, and only the process can say
# which one it runs. Needs a bounce when ANY of these holds:
#   - the installed BINARY is missing: there is nothing to be in
#     sync with, so say bounce and let the caller decide;
#   - no report exists: the service never booted, or predates reporting;
#   - the report does not parse (also warned on stderr — a report that exists
#     and cannot be read is a fault, never silently fresh);
#   - the reporting pid is not alive: nothing is running that build;
#   - the reported build is not the sha256 of the installed binary.
service_needs_bounce() {
    local binary="$1" name="$2"
    local report parsed pid build
    [ -f "$binary" ] || return 0
    report="$(service_report_dir)/$name.build.json"
    [ -f "$report" ] || return 0
    if ! parsed="$(read_service_report "$report")"; then
        echo "lib-deploy-stamp: WARNING: unparseable service build report $report; treating $name as needing a bounce" >&2
        return 0
    fi
    pid="${parsed%% *}"
    build="${parsed#* }"
    kill -0 "$pid" 2>/dev/null || return 0
    [ "$(binary_fingerprint "$binary")" = "$build" ] && return 1
    return 0
}

# ---- family 3: source-tree stamps ------------------------------------------
#
# WHY NOT MTIMES. Staleness used to be `make`'s rule done by hand: rebuild when
# any file under a hand-listed source directory is newer than the artifact.
# That rule has two independent ways to answer "fresh" about a stale artifact,
# and on 2026-09-09 both fired at once on a real deploy:
#
#   - The hand-listed set was NARROWER than the set the readiness report
#     attributes to the same system. The shim scanned only `shim/src` plus a
#     few manifests, while the report counted all of `shim/`, `src/proto/` and
#     `src/logging/`. Twelve merges landed changes under `shim/test/`
#     and `src/logging/go/`; the build saw nothing newer in its narrow
#     set and skipped, and the gate then reported the shim three commits
#     behind — a state no un-forced rebuild could ever clear.
#   - An mtime is wall-clock metadata, not content. A checkout, a rebase, a
#     `git restore`, or a copy can hand a changed file an OLD mtime, and a
#     staging step can hand an unchanged artifact a NEW one.
#
# So staleness is decided by SOURCE REVISION instead: the hash of the git index
# entries for the system's pathspec — the very pathspec the readiness report
# attributes to it — with a dirty working tree always reading as stale.

# deploy_stamp_rel_root REPO_ROOT MODULE_ROOT — where the module sits inside the
# checkout, as a repo-relative prefix ("" when the module IS the top level).
#
# Derived rather than assumed to be "": the layout is the
# repo's to change, and a stale hardcoded prefix would make every pathspec
# silently match nothing — which reads as "fully deployed".
deploy_stamp_rel_root() {
    local repo="$1" mod="$2" rel
    rel="${mod#"$repo"/}"
    if [ "$rel" = "$mod" ]; then rel=""; fi
    printf '%s' "$rel"
}

# deploy_stamp_prefix PATH REL_ROOT — a module-relative path as a repo-relative
# pathspec.
deploy_stamp_prefix() {
    if [ -n "$2" ]; then printf '%s/%s' "$2" "$1"; else printf '%s' "$1"; fi
}

# DEPLOY_STAMP_LIFECYCLE_CONFIG is the repository's deploy config, relative to
# the repository root as every pathspec here is.
DEPLOY_STAMP_LIFECYCLE_CONFIG=".zettel/lifecycle.yaml"

# DEPLOY_STAMP_DIR — where this library and source-files.mjs live.
DEPLOY_STAMP_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"

# THE SOURCE SET IS THE FILES THE BUILD READS. A target's set used to be a
# hand-kept list of directories, every Go target's with the whole src/proto/ tree
# in it. Landing one new field in one .proto therefore changed the id of every
# target, including those that compile none of the generated code that
# changed, and a deploy rebuilt all of them (2026-11-23: learn, the sidecar
# and the test service rebuilt for a change only the store compiles from).
# Each target's set is now derived from the build tool's own account of its
# inputs, so it is exact by construction and cannot drift from the build as a
# hand-kept list does:
#
#   Go          `go list -deps` of the package the build compiles: every file of
#               every in-checkout package it imports (sources, cgo and
#               assembly files, embedded files, files a build constraint
#               excludes here), plus each contributing module's go.mod and the
#               main module's go.sum. Test files are not in a package's build
#               files, so a test edit changes nothing.
#   shim        esbuild's import graph from the bundle's entry and from
#   webapp      the build's own config, plus the manifest and lockfile.
#               The webapp's graph also covers its src/ and test/ trees: its
#               build typechecks them first (source-files.mjs).
#   launcher    SwiftPM's own source list for its non-test targets
#               (`swift package describe`), resolved through the symlink to
#               the generated Swift bindings, plus Package.swift,
#               Package.resolved, the bundle's Info.plist and the build script.
#   proto       the whole src/proto/ tree minus review artifacts: the generator's
#               inputs are the schemas, the Makefile and a lockfile, and its
#               outputs are in the tree so a hand edit reads as dirty.
#
# Computing a set costs a fraction of the build it can save (measured
# 2026-11-23 on the repository: `go list` 0.04s (shim-lock) to 0.19s (daemon),
# the shim's graph 0.11s, the webapp's 0.3s warm, `swift package describe`
# 1.2s against a launcher build of 8-10s).

# deploy_stamp_go_list_format — the `go list -f` template that prints every
# file a package's build reads, one absolute path a line.
deploy_stamp_go_list_format() {
    local field format='{{if not .Standard}}{{$d := .Dir}}'
    for field in GoFiles CgoFiles CFiles CXXFiles MFiles HFiles FFiles SFiles SwigFiles SwigCXXFiles SysoFiles EmbedFiles IgnoredGoFiles IgnoredOtherFiles; do
        format="$format{{range .$field}}{{\$d}}/{{.}}{{\"\\n\"}}{{end}}"
    done
    format="$format{{with .Module}}{{.GoMod}}{{\"\\n\"}}{{if .Main}}{{.Dir}}/go.sum{{\"\\n\"}}{{end}}{{end}}"
    format="$format{{end}}"
    printf '%s' "$format"
}

# deploy_stamp_relativize REPO — read absolute paths on stdin and print those
# inside REPO, repo-relative, sorted and unique. Both spellings of REPO count
# (logical and physical): a tool run from a symlinked directory names files by
# whichever one it was started under. Paths outside it (the module cache,
# the toolchain) are not the checkout's sources and are dropped.
deploy_stamp_relativize() {
    local repo="$1" physical
    physical="$(cd "$repo" && pwd -P)"
    awk -v a="$repo/" -v b="$physical/" "$DEPLOY_STAMP_AWK_INSIDE"'
        (path = inside($0)) != "" { print path }
    ' | sort -u
}

# deploy_go ARGS... — run go with its module index off. The index stores what
# go read of a package's directory in the build cache, a failed read included,
# which then fails every go command on the host until the directory changes
# (testrun's suites.GoDebugEnv, whose runs do the same).
deploy_go() {
    GODEBUG="${GODEBUG:+$GODEBUG,}goindex=0" go "$@"
}

# DEPLOY_STAMP_AWK_INSIDE — the awk function `inside`: an absolute path made
# relative to the checkout spelled `a` or `b`, or "" for one outside it.
# shellcheck disable=SC2016 # awk's own $
DEPLOY_STAMP_AWK_INSIDE='
    function inside(path) {
        if (index(path, a) == 1) return substr(path, length(a) + 1)
        if (index(path, b) == 1) return substr(path, length(b) + 1)
        return ""
    }
'

# deploy_stamp_go_files REPO MODULE_DIR PACKAGE — the repo-relative files a
# `go build PACKAGE` in MODULE_DIR reads. The module is listed ALONE
# (GOWORK=off): the workspace a deploy builds in decides nothing a module
# compiles (tools/test/runner/internal/gowork), so go.work is no input, and in it every
# contributing module would count as the main one, its go.sum with it. Returns
# 1 (printing nothing) when `go list` fails, which callers treat as "source set
# unknown".
deploy_stamp_go_files() {
    local repo="$1" dir="$2" package="$3" listing
    command -v go >/dev/null 2>&1 || return 1
    listing="$(cd "$dir" && GOWORK=off deploy_go list -deps -f "$(deploy_stamp_go_list_format)" "$package" 2>/dev/null)" || return 1
    printf '%s\n' "$listing" | deploy_stamp_relativize "$repo"
}

# deploy_stamp_split SEPARATOR TEXT — leave TEXT's nonempty pieces in
# DEPLOY_STAMP_SPLIT, each exactly as written (no piece is read as a glob).
DEPLOY_STAMP_SPLIT=()
deploy_stamp_split() {
    local IFS="$1" globbing=1
    case "$-" in *f*) globbing=0 ;; esac
    set -f
    # shellcheck disable=SC2206 # splitting on IFS is the point
    DEPLOY_STAMP_SPLIT=($2)
    if [ "$globbing" -eq 1 ]; then set +f; fi
}

# deploy_stamp_js_files REPO PACKAGE_DIR ARGS... — the repo-relative files an
# esbuild-graph target reads (source-files.mjs esbuild).
deploy_stamp_js_files() {
    local repo="$1" dir="$2"; shift 2
    command -v node >/dev/null 2>&1 || return 1
    node "$DEPLOY_STAMP_DIR/../build/source-files.mjs" esbuild --repo "$repo" --package "$dir" "$@" 2>/dev/null
}

# deploy_stamp_swift_files REPO PACKAGE_DIR ARGS... — the repo-relative files
# a SwiftPM package's build reads.
deploy_stamp_swift_files() {
    local repo="$1" dir="$2"; shift 2
    command -v swift >/dev/null 2>&1 || return 1
    command -v node >/dev/null 2>&1 || return 1
    (cd "$dir" && swift package describe --type json 2>/dev/null) \
        | node "$DEPLOY_STAMP_DIR/../build/source-files.mjs" swift --repo "$repo" --package "$dir" "$@" 2>/dev/null
}

# deploy_stamp_proto_paths REL_ROOT — the proto tree as a BUILD input: the
# schemas minus the review artifacts that live beside them. figma-idl-draft/
# and the sketch are design documents no build reads, so a commit touching only
# them must not make any system read as behind — that state is undeployable by
# rebuilding, because the staleness check (correctly) sees no buildable input
# change and the stamp can never catch up to the gate.
deploy_stamp_proto_paths() {
    printf '%s %s %s' "$(deploy_stamp_prefix src/proto "$1")" \
        ":(exclude)$(deploy_stamp_prefix src/proto/figma-idl-draft "$1")" \
        ":(exclude)$(deploy_stamp_prefix src/proto/SKETCH-figma-idl.md "$1")"
}

# deploy_stamp_go_target NAME — for a system Go builds, leave its module's
# directory (module-relative) in DEPLOY_STAMP_GO_DIR and the package its build
# compiles in DEPLOY_STAMP_GO_PACKAGE; return 1 for any other name.
#
# An auxiliary service is a module of its own (src/services), so its closure is
# never the daemon's: a daemon, frontend or core proto change the service does
# not compile from leaves the service running through a deploy.
DEPLOY_STAMP_GO_DIR=""
DEPLOY_STAMP_GO_PACKAGE=""
deploy_stamp_go_target() {
    DEPLOY_STAMP_GO_PACKAGE=.
    case "$1" in
        daemon)              DEPLOY_STAMP_GO_DIR=src/daemon; DEPLOY_STAMP_GO_PACKAGE=./cmd/zettel ;;
        shim-store)          DEPLOY_STAMP_GO_DIR=src/store ;;
        shim-claude-sidecar) DEPLOY_STAMP_GO_DIR=src/sidecar/claude ;;
        shim-lock)           DEPLOY_STAMP_GO_DIR=src/shim/lock ;;
        vendor-holder)       DEPLOY_STAMP_GO_DIR=src/shim/vendor-holder ;;
        sockethold)          DEPLOY_STAMP_GO_DIR=src/sockethold ;;
        learn)               DEPLOY_STAMP_GO_DIR=src/services/learn ;;
        zettel-tests)        DEPLOY_STAMP_GO_DIR=tools/test/service ;;
        zettel-wifi)         DEPLOY_STAMP_GO_DIR=src/services/wifi ;;
        zettel-watcher)      DEPLOY_STAMP_GO_DIR=src/services/watcher ;;
        zettel-login)        DEPLOY_STAMP_GO_DIR=src/services/login ;;
        zettel-chessboard)   DEPLOY_STAMP_GO_DIR=src/services/chessboard ;;
        zettel-newsdigest)   DEPLOY_STAMP_GO_DIR=src/services/news-digest ;;
        zettel-resources)    DEPLOY_STAMP_GO_DIR=src/services/resources ;;
        *) return 1 ;;
    esac
}

# deploy_stamp_system_files NAME REPO REL_ROOT — the repo-relative files NAME's
# build reads, one a line and each once, or return 1 when they cannot be
# determined.
#
# THIS TABLE (with deploy_stamp_go_target, its Go rows) IS THE SINGLE
# DEFINITION. build-frontend.sh decides staleness from it and
# readiness-report.sh decides readiness from it; a second copy anywhere reopens
# the drift this file exists to close. NAME `proto` is the one pathspec
# (deploy_stamp_load_pathspec), not a file list.
deploy_stamp_system_files() {
    local name="$1" repo="$2" rel="$3" mod files
    mod="$repo"
    [ -z "$rel" ] || mod="$repo/$rel"
    if deploy_stamp_go_target "$name"; then
        deploy_stamp_go_files "$repo" "$mod/$DEPLOY_STAMP_GO_DIR" "$DEPLOY_STAMP_GO_PACKAGE" || return 1
        # The daemon's build also embeds the repository's own deploy config
        # (build-frontend.sh daemon_config_flags), which `go list` without that
        # build's overlay does not name, so the config is listed here. The test
        # runner's roster, which the daemon compiles in (the merge gate's suite
        # selection), is in its closure already.
        [ "$name" != daemon ] || printf '%s\n' "$DEPLOY_STAMP_LIFECYCLE_CONFIG"
        return
    fi
    case "$name" in
        shim)                deploy_stamp_js_files "$repo" "$mod/src/shim/claude" \
                                 --entry src/main.ts --entry build.mjs \
                                 --extra package.json --extra package-lock.json --extra tsconfig.json ;;
        webapp)              deploy_stamp_js_files "$repo" "$mod/src/webapp" \
                                 --html index.html --entry vite.config.ts --entry-dir src --entry-dir test \
                                 --extra index.html --extra package.json --extra package-lock.json --extra tsconfig.json ;;
        # Its build script and bundle plist belong to it; the bindings it
        # links come out of the package's own source list.
        launcher)            files="$(deploy_stamp_swift_files "$repo" "$mod/src/launcher" \
                                 --extra Package.swift --extra Package.resolved --extra Bundle/Info.plist)" || return 1
                             printf '%s\n%s\n' "$files" "$(deploy_stamp_prefix tools/build/build-launcher.sh "$rel")" ;;
        *) return 1 ;;
    esac
}

# DEPLOY_STAMP_PATHSPEC — the pathspec deploy_stamp_load_pathspec loaded, one
# array element per path. An array and not a string: a source file's name is
# whatever the build tool lists, and a space or a glob character in it must
# reach git as one literal path.
DEPLOY_STAMP_PATHSPEC=()

# deploy_stamp_load_pathspec NAME REPO REL_ROOT — set DEPLOY_STAMP_PATHSPEC to
# NAME's source set: its files (deploy_stamp_system_files), each as a literal
# path, or for `proto` the generator's directory. Returns 1, leaving it empty,
# when the set cannot be determined, and callers MUST treat that as stale,
# never fresh: a set that silently matches nothing is how a build talks itself
# out of work it owes.
deploy_stamp_load_pathspec() {
    local name="$1" repo="$2" rel="$3" files
    DEPLOY_STAMP_PATHSPEC=()
    if [ "$name" = proto ]; then
        # shellcheck disable=SC2207
        DEPLOY_STAMP_PATHSPEC=($(deploy_stamp_proto_paths "$rel"))
        return 0
    fi
    files="$(deploy_stamp_system_files "$name" "$repo" "$rel")" || return 1
    deploy_stamp_split $'\n' "$files"
    [ "${#DEPLOY_STAMP_SPLIT[@]}" -gt 0 ] || return 1
    DEPLOY_STAMP_PATHSPEC=("${DEPLOY_STAMP_SPLIT[@]/#/:(literal)}")
}

# deploy_stamp_source_id NAME REPO REL_ROOT — the source-tree id of the files
# NAME's build reads, or return 1 when they cannot be determined.
deploy_stamp_source_id() {
    deploy_stamp_load_pathspec "$1" "$2" "$3" || return 1
    source_tree_id "$2" "${DEPLOY_STAMP_PATHSPEC[@]}"
}

# deploy_stamp_hash — echo the first 40 hex digits of the sha256 of standard
# input: the one digest every id a stamp here records is made of (a source tree's,
# the proto generators'), so two stamps can never be hashed two ways.
deploy_stamp_hash() {
    load_stamp_hash || return
    printf '%s\n' "$DEPLOY_STAMP_HASH"
}

# load_stamp_hash — the same digits left in DEPLOY_STAMP_HASH.
DEPLOY_STAMP_HASH=""
load_stamp_hash() {
    load_sha256 || return
    DEPLOY_STAMP_HASH="${ZETTEL_SHA256:0:40}"
}

# source_tree_id REPO_ROOT PATHSPEC... — echo a stable id for the CONTENT of
# the given pathspec: a hash of the index entries (mode, blob sha, path), with
# "-dirty" appended when the working tree disagrees with the index anywhere
# under it.
#
# Returns 1 (printing nothing) when git is unavailable, REPO_ROOT is not a
# checkout, or the pathspec matches NO tracked file. Every one of those means
# "the source set could not be determined", and callers MUST treat it as stale
# rather than as fresh: a pathspec that silently matches nothing is precisely
# how a build talks itself out of work it owes.
source_tree_id() {
    load_source_tree_id "$@" || return 1
    printf '%s\n' "$DEPLOY_STAMP_TREE_ID"
}

# load_source_tree_id REPO_ROOT PATHSPEC... — the same id left in
# DEPLOY_STAMP_TREE_ID, or return 1 leaving it empty.
DEPLOY_STAMP_TREE_ID=""
load_source_tree_id() {
    local repo="$1"; shift
    local listing
    DEPLOY_STAMP_TREE_ID=""
    command -v git >/dev/null 2>&1 || return 1
    listing="$(git -C "$repo" ls-files -s -- "$@" 2>/dev/null)" || return 1
    [ -n "$listing" ] || return 1
    # Never a here-string: bash writes one before its reader starts, which can
    # block for ever. This writer runs beside the reader.
    load_stamp_hash < <(printf '%s\n' "$listing") || return 1
    [ -n "$DEPLOY_STAMP_HASH" ] || return 1
    DEPLOY_STAMP_TREE_ID="$DEPLOY_STAMP_HASH"
    if [ -n "$(git -C "$repo" status --porcelain -- "$@" 2>/dev/null)" ]; then
        DEPLOY_STAMP_TREE_ID="$DEPLOY_STAMP_TREE_ID-dirty"
    fi
}

# source_tree_is_dirty VALUE — return 0 when a source-tree id carries the dirty
# marker. A dirty id never matches a stamp, so a dirty tree always rebuilds.
source_tree_is_dirty() {
    case "$1" in *-dirty) return 0 ;; *) return 1 ;; esac
}

# source_trees_share_base A B — return 0 when two source-tree ids are the same
# but for the dirty marker, i.e. anchored to the same COMMITTED content.
#
# Comparing bases is what keeps a dirty tree deployable. A build off a dirty
# tree is stale by definition (the id cannot describe uncommitted content, so
# build-frontend.sh rebuilds every time), but a readiness gate that refused to
# pass while a tree was dirty would refuse every deploy a developer makes from a
# working checkout, and no rebuild could ever clear it. So staleness compares
# full ids and readiness compares bases, and the uncertainty is REPORTED (as the
# dirty flag) rather than turned into a block.
source_trees_share_base() { [ "${1%-dirty}" = "${2%-dirty}" ]; }

# write_source_tree STAMP_FILE VALUE — record the source-tree id an artifact was
# just built from. An empty VALUE removes any existing stamp, for the same
# reason write_built_sha does: a stamp that no longer describes the artifact
# beside it is worse than no stamp, because nothing downstream can tell the two
# apart.
write_source_tree() {
    local stamp="$1" value="$2"
    if [ -z "$value" ]; then
        rm -f "$stamp"
        return 0
    fi
    mkdir -p "$(dirname "$stamp")"
    printf '%s\n' "$value" > "$stamp"
}

# read_source_tree STAMP_FILE — echo the recorded id, or return 1 when the stamp
# is missing or empty.
read_source_tree() { read_stamp "$1"; }
