#!/usr/bin/env bash

# Tests run only at background priority: re-exec once through tools/test/background.sh.
[[ -n ${ZETTEL_BACKGROUND_PRIORITY:-} ]] || exec "$(dirname "${BASH_SOURCE[0]}")/../test/background.sh" bash "${BASH_SOURCE[0]}" "$@"

# shellcheck disable=SC2250,SC2292,SC2312,SC2310
# Opt-in (`-o all`) style checks, declined for the same reasons spelled out at
# the top of build-frontend.sh.
#
# test-readiness-report.sh — hermetic tests for readiness-report.sh.
#
# Builds a throwaway repository around a copy of readiness-report.sh (the
# script is all git plumbing, so a scratch repo with commits is the honest
# fixture — the same approach test-build-frontend.sh takes with a scratch tree)
# and stubs `pgrep` and `ps` on PATH so no real process, launchd job, or
# machine state is consulted.
#
# NO REAL GIT RUNS HERE (owner rule). The repository is tools/test/fake-git.sh's model
# (history, index and working tree as files under <root>/.fakegit), installed as
# the only `git` on PATH for the harness AND the script it runs; the harness
# refuses to start if any other `git` would answer. Tests assert what the JSON says under each
# deployed-vs-source scenario.
#
# Every scenario also re-asserts that the document PARSES. "Valid JSON always,
# even on partial failure" is the contract Emacs polls against, and a report
# that goes syntactically wrong on an error path is worse than no report at
# all: the poller would fail silently every 15 seconds.
#
# Run with:   bash tools/diagnose/test-readiness-report.sh

set -euo pipefail

# shellcheck source=../lib/lib-test-split.sh
. "$(dirname "${BASH_SOURCE[0]}")/../lib/lib-test-split.sh"
test_split_init "${BASH_SOURCE[0]}" "$@"

# A pre-commit hook exports its live index to children. The fake git ignores
# them, but nothing here should carry a binding to the caller's repository.
# shellcheck source=/dev/null
. "$(dirname "${BASH_SOURCE[0]}")/../lib/lib-fake-git-fixture.sh"
clear_live_git_bindings
# The services' build reports live under $ZETTEL_LOCK_DIR when it is set.
# A value inherited from the caller would point every fixture at a real run
# directory, so the harness sets it only where a test means to.
unset ZETTEL_LOCK_DIR
# The fixtures report every system, so the optional feature that gates one is on;
# a test of it being off says so. The applications directory is the fixture
# home's own.
export ZETTEL_CHESSCOM=on
unset ZETTEL_APPLICATIONS_DIR

THIS_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SCRIPT_UNDER_TEST="$THIS_DIR/readiness-report.sh"
LIB_UNDER_TEST="$THIS_DIR/../lib/lib-deploy-stamp.sh"

# The fake git, first on PATH for the whole run. Every invocation's argv is
# recorded in FAKE_GIT_LOG.
FAKE_GIT_BIN="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
# The compiled model itself, not the launcher: no shell per call.
"$THIS_DIR/../test/fake-git.sh" --install "$FAKE_GIT_BIN/git"
export PATH="$FAKE_GIT_BIN:$PATH"
export FAKE_GIT_LOG="$FAKE_GIT_BIN/argv.log"
trap 'rm -rf "$FAKE_GIT_BIN"' EXIT
if [ "$(command -v git)" != "$FAKE_GIT_BIN/git" ]; then
    echo "test-readiness-report.sh: the fake git is not the git on PATH; refusing to run real git" >&2
    exit 2
fi

# The fixtures stamp with the SAME functions the report reads with, so a
# hand-rolled id here can never agree with a broken script.
# shellcheck source=../lib/lib-deploy-stamp.sh
. "$LIB_UNDER_TEST"

command -v python3 >/dev/null 2>&1 || {
    echo "test-readiness-report.sh: python3 is required to validate the JSON" >&2
    exit 2
}

# shellcheck source=../lib/lib-harness-report.sh
. "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)/../lib/lib-harness-report.sh"
# shellcheck source=../lib/lib-source-set-stubs.sh
. "$THIS_DIR/../lib/lib-source-set-stubs.sh"

# --- fixture ----------------------------------------------------------------

# git_c ROOT ARGS... — git (the fake) run in the fixture ROOT.
git_c() {
    git -C "$1" "${@:2}"
}

# system_source_file DIR — the file the fixture edits to change system DIR's
# build input.
system_source_file() {
    case "$1" in
        proto)                       printf 'src/proto/gen/go/proto.go' ;;
        daemon)                      printf 'src/daemon/cmd/zettel/main.go' ;;
        webapp)                      printf 'src/webapp/src/main.ts' ;;
        src/shim/claude)      printf 'src/shim/claude/src/main.ts' ;;
        launcher)                    printf 'src/launcher/Sources/Zettel/main.swift' ;;
        src/sidecar/claude|src/store|src/shim/lock|src/shim/vendor-holder|src/services/*)
                                     printf '%s/main.go' "$1" ;;
    esac
}

# go_module_dir DIR — the directory holding DIR's go.mod.
go_module_dir() {
    case "$1" in
        daemon) printf 'src/daemon' ;;
        *)      printf '%s' "$1" ;;
    esac
}

# relpath_to FROM_DIR TO — the relative path from module FROM_DIR to TO.
relpath_to() {
    local up="" rest="$1"
    while [ -n "$rest" ]; do
        up="../$up"
        case "$rest" in */*) rest="${rest#*/}" ;; *) rest="" ;; esac
    done
    printf '%s%s' "$up" "$2"
}

# make_repo ROOT — a scratch git repo whose top level IS the module root, with
# one commit per system directory so every pathspec has distinct history.
#
# Commits are dated a fixed hour apart so minutes_behind is a deterministic
# number rather than whatever the clock did during the run.
make_repo() {
    local root="$1" n=0 d
    mkdir -p "$root/tools/build" "$root/tools/diagnose" "$root/tools/lib" "$root/src/daemon/bin" "$root/src/proto" \
             "$root/src/store" \
             "$root/src/shim/claude/dist" \
             "$root/src/sidecar/claude" \
             "$root/src/shim/lock" "$root/src/shim/vendor-holder" "$root/src/services/learn" "$root/src/launcher" \
             "$root/src/webapp/dist" "$root/home/Zettel Home/bin"
    cp "$SCRIPT_UNDER_TEST" "$root/tools/diagnose/readiness-report.sh"
    cp "$LIB_UNDER_TEST" "$root/tools/lib/lib-deploy-stamp.sh"
    cp "$THIS_DIR/../lib/lib-stat.sh" "$THIS_DIR/../lib/lib-home.sh" "$THIS_DIR/../lib/lib-layout.sh" "$root/tools/lib/"
    mkdir -p "$root/.zettel"
    cp "$THIS_DIR/../../.zettel/layout.json" "$root/.zettel/"
    cp "$THIS_DIR/../build/source-files.mjs" "$root/tools/build/source-files.mjs"

    # Mirror the real repo, where every build output is ignored. Without this a
    # fixture commit would SWEEP THE STAMPS INTO THE HISTORY, and a later revert
    # would delete the very stamps the test just wrote.
    printf 'build/\ndiagnose/\nlib/\ndist/\nhome/\nstubs/\nout.json\nerr.txt\n' > "$root/.gitignore"
    git_c "$root" init -q
    # Every system gets one real source file in its build's source set (the
    # file touch_system edits) and, for a Go system, the go.mod whose
    # `replace` lines say which modules it compiles from, as the real ones do.
    for d in proto src/store \
             src/shim/claude src/sidecar/claude \
             src/shim/lock src/shim/vendor-holder src/services/learn src/services/chessboard src/services/login src/services/news-digest \
             src/services/resources src/services/watcher src/services/wifi launcher webapp daemon; do
        f="$(system_source_file "$d")"
        mkdir -p "$(dirname "$root/$f")"
        echo "rev0" > "$root/$f"
        if [ "$d" = launcher ]; then
            mkdir -p "$root/src/launcher/Bundle"
            : > "$root/src/launcher/Package.swift"; : > "$root/src/launcher/Package.resolved"; : > "$root/src/launcher/Bundle/Info.plist"
        fi
        case "$d" in
            daemon|src/store|src/sidecar/claude|src/services/*)
                printf 'module m\nreplace zettel/proto => %s\n' "$(relpath_to "$(go_module_dir "$d")" src/proto/gen/go)" > "$root/$(go_module_dir "$d")/go.mod"
                # Only the daemon compiles the test runner's roster in.
                [ "$d" != daemon ] || printf 'replace zettel/testrun => %s\n' "$(relpath_to "$(go_module_dir "$d")" tools/test/runner)" >> "$root/src/daemon/go.mod" ;;
        esac
        git_c "$root" add -A
        n=$((n + 1))
        GIT_AUTHOR_DATE="@$((1700000000 + n * 3600)) +0000" \
        GIT_COMMITTER_DATE="@$((1700000000 + n * 3600)) +0000" \
            git_c "$root" commit -qm "seed $d"
    done
}

# touch_system ROOT DIR MESSAGE — one more commit under DIR, dated exactly an
# hour after the repo's current HEAD.
#
# The hour is read back from the repo rather than counted in a shell variable:
# the fixtures are built inside a command substitution (a subshell), so a
# counter would silently reset there and leave every timestamp assertion
# dependent on the order the tests happened to run in.
touch_system() {
    local root="$1" dir="$2" msg="$3" ts
    ts=$(( $(git_c "$root" log -1 --format=%ct) + 3600 ))
    echo "$msg" >> "$root/$(system_source_file "$dir")"
    git_c "$root" add -A
    GIT_AUTHOR_DATE="@$ts +0000" GIT_COMMITTER_DATE="@$ts +0000" \
        git_c "$root" commit -qm "$msg"
}

head_sha() { git_c "$1" rev-parse HEAD; }

# make_stubs DIR — pgrep/ps stubs driven by env, so a test names exactly one
# "running" process instead of whatever happens to be on the machine.
make_stubs() {
    local bindir="$1"
    mkdir -p "$bindir"
    cat > "$bindir/pgrep" <<'EOF'
#!/bin/bash
# pgrep -f PATTERN — a hit only for the substring the test declared running.
pattern="${2:-}"
case "$pattern" in
    *"${FAKE_PROC_MATCH:-__nothing_runs__}"*) echo "${FAKE_PROC_PID:-4242}"; exit 0 ;;
esac
exit 1
EOF
    cat > "$bindir/ps" <<'EOF'
#!/bin/bash
# ps -o etime= -p PID
[ "${!#}" != "${FAKE_DEAD_PID:-}" ] || exit 1
echo "${FAKE_PROC_ETIME:-10:00}"
EOF
    chmod +x "$bindir/pgrep" "$bindir/ps"
    stub_go_list_main "$bindir"
}

run_report() { # ROOT -> stdout on $OUT, exit status in $RC
    local root="$1"
    set +e
    HOME="$root/home" ZETTEL_HOME="$root/home/Zettel Home" PATH="$root/stubs:$PATH" \
        bash "$root/tools/diagnose/readiness-report.sh" >"$root/out.json" 2>"$root/err.txt"
    RC=$?
    set -e
    OUT="$root/out.json"
}

run_required_report() { # ROOT SYSTEM -> stdout on $OUT, exit status in $RC
    local root="$1" system="$2"
    set +e
    HOME="$root/home" ZETTEL_HOME="$root/home/Zettel Home" PATH="$root/stubs:$PATH" \
        bash "$root/tools/diagnose/readiness-report.sh" --require-ready "$system" >"$root/out.json" 2>"$root/err.txt"
    RC=$?
    set -e
    OUT="$root/out.json"
}

# report_says EXPR WANT [EXPR WANT]... — return 0 when each python EXPR over the
# report in $OUT (`d` the parsed document, `sysmap` its systems by name) prints
# exactly WANT; otherwise name on stderr every one that does not. One read of the
# document answers for all of them. Also the JSON-validity assertion: a malformed
# document makes every case that reads it fail loudly rather than silently
# comparing empty strings.
report_says() {
    python3 -I -S -c '
import json, sys
path, *pairs = sys.argv[1:]
if not pairs or len(pairs) % 2:
    sys.exit("report_says: wants pairs of an expression and its answer")
d = json.load(open(path))
sysmap = {s["name"]: s for s in d["systems"]}
names = {"d": d, "sysmap": sysmap}
wrong = 0
for expr, want in zip(pairs[::2], pairs[1::2]):
    got = str(eval(expr, names))
    if got != want:
        print(f"report_says: {expr} is {got}, want {want}", file=sys.stderr)
        wrong = 1
sys.exit(wrong)
' "$OUT" "$@"
}

# PRISTINE — the one fixture every case starts from a copy of. Its bytes name no
# path of their own (the fake git's files and the stubs are all relative to where
# they stand), so a copy is a repository like any other.
#
# Built here, where `set -e` holds, and not by the first case to ask: bash drops
# it inside $(...), so a step that failed there would leave half a fixture for
# every later case.
PRISTINE="$FAKE_GIT_BIN/pristine"
make_repo "$PRISTINE"
make_stubs "$PRISTINE/stubs"

# new_root — print the directory of a fresh fixture. macOS clones the files
# (cp -c) instead of writing them again.
new_root() {
    local root copy=(cp -R)
    root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    [ "$(uname)" != Darwin ] || copy=(cp -cR)
    "${copy[@]}" "$PRISTINE/." "$root"
    printf '%s' "$root"
}

stamp() { # FILE VALUE
    mkdir -p "$(dirname "$1")"
    printf '%s\n' "$2" > "$1"
}

# tree_stamp_path ROOT SYSTEM — where the system's `.source-tree` stamp lives in
# a fixture whose top level IS the module root and whose HOME is redirected.
tree_stamp_path() {
    case "$2" in
        daemon)  printf '%s' "$1/src/daemon/bin/.source-tree" ;;
        shim)    printf '%s' "$1/src/shim/claude/dist/.source-tree" ;;
        webapp)  printf '%s' "$1/src/webapp/dist/.source-tree" ;;
        # The launcher's stamps are named for its bundle, Zettel.app.
        launcher) printf '%s' "$1/home/Zettel Home/Applications/.Zettel.app.source-tree" ;;
        *)       printf '%s' "$1/home/Zettel Home/bin/.$2.source-tree" ;;
    esac
}

# stamp_tree ROOT SYSTEM — record that the system's artifact was built from the
# revision the fixture is standing at RIGHT NOW. This is the stamp the verdict
# turns on, and it is the same file build-frontend.sh writes and reads.
stamp_tree() {
    write_source_tree "$(tree_stamp_path "$1" "$2")" \
                      "$(PATH="$1/stubs:$PATH" deploy_stamp_source_id "$2" "$1" "")"
}

# --- 1. a missing stamp reports unknown, never a guess ----------------------
t_missing_stamp_is_unknown() {
    local root; root="$(new_root)"
    run_report "$root"
    if [ "$RC" -eq 0 ] \
       && report_says 'sysmap["daemon"]["deployed_sha"]' "None" \
                      'sysmap["daemon"]["ready"]' "False" \
                      '"built-sha" in sysmap["daemon"]["error"]' "True"; then
        pass "a missing .built-sha stamp reports null and never guesses repo HEAD"
    else
        fail "a missing .built-sha stamp reports null and never guesses repo HEAD" \
             "rc=$RC out: $(cat "$OUT") err: $(cat "$root/err.txt")"
    fi
    rm -rf "$root"
}

# --- 1a. a path that JSON must escape ----------------------------------------
# The missing stamp's path is part of the error, and a home may hold any
# character but NUL.
t_an_error_naming_a_quoted_path_is_valid_json() {
    local root home; root="$(new_root)"
    home="$root/home/a \"b\" \\c"$'\t'"d"
    set +e
    HOME="$root/home" ZETTEL_HOME="$home" PATH="$root/stubs:$PATH" \
        bash "$root/tools/diagnose/readiness-report.sh" >"$root/out.json" 2>"$root/err.txt"
    RC=$?
    set -e
    OUT="$root/out.json"
    if [ "$RC" -eq 0 ] \
       && report_says 'sysmap["learn"]["error"].split(";")[0]' "no .built-sha stamp at $home/bin/.learn.built-sha"; then
        pass "an error naming a path with quotes, a backslash and a tab is valid JSON holding that path"
    else
        fail "an error naming a path with quotes, a backslash and a tab is valid JSON holding that path" \
             "rc=$RC out: $(cat "$OUT") err: $(cat "$root/err.txt")"
    fi
    rm -rf "$root"
}

# --- 1a. every artifact is read where a build stamps it --------------------
# src/proto/vocab/staged-build.json states each artifact's name and stamps, which
# the build script and the daemon's deploy are held to as well. The socket
# holder is not reported: it is one process per held socket, and no one
# process or build answers for it.
t_every_artifact_is_read_from_its_listed_stamps() {
    local root want="" name stamp n=0 at; root="$(new_root)"
    # The report compares a system's source tree only when it can list the
    # system's sources, and the shared fixture holds none for the test service.
    mkdir -p "$root/tools/test/service"; echo rev0 > "$root/tools/test/service/main.go"
    git_c "$root" add -A
    git_c "$root" commit -qm "seed the test service"
    while IFS=$'\t' read -r name stamp; do
        [ "$name" != sockethold ] || continue
        # The launcher is reported on macOS alone.
        [ "$name" != launcher ] || [ "$(uname)" = Darwin ] || continue
        n=$((n + 1))
        case "$stamp" in
            # Staged in the cache bin, installed beside the app.
            cache-bin/.Zettel.app.) at="$root/home/Zettel Home/Applications/.Zettel.app." ;;
            cache-bin/*) at="$root/home/Zettel Home/bin/${stamp#cache-bin/}" ;;
            *)           at="$root/$stamp" ;;
        esac
        stamp "${at}built-sha" "$(printf '%040d' "$n")"
        stamp "${at}source-tree" "tree-of-$name"
        want+="$name $(printf '%040d' "$n") tree-of-$name"$'\n'
    done < <(python3 -c '
import json, posixpath, sys
# The staged paths are an interface of their own. An installed daemon, shim or
# webapp stamps beside where the layout installs it.
installed = json.load(open(sys.argv[2]))["artifacts"]
for a in json.load(open(sys.argv[1]))["artifacts"]:
    stamp, path = a["stamp"], installed.get(a["name"])
    if path:
        stamp = (path if a["name"] == "webapp" else posixpath.dirname(path)) + "/."
    print(a["name"], stamp, sep="\t")
' "$THIS_DIR/../../src/proto/vocab/staged-build.json" "$THIS_DIR/../../.zettel/layout.json")
    run_report "$root"
    want="$(LC_ALL=C sort <<<"${want%$'\n'}")"
    if [ "$RC" -eq 0 ] && [ "$n" -gt 0 ] \
       && report_says '"\n".join(sorted(" ".join(str(s[k]) for k in ("name", "deployed_sha", "built_tree")) for s in d["systems"]))' "$want"; then
        pass "every staged artifact is reported from the stamps the vocabulary lists"
    else
        fail "every staged artifact is reported from the stamps the vocabulary lists" \
             "rc=$RC want: $want out: $(cat "$OUT") err: $(cat "$root/err.txt")"
    fi
    rm -rf "$root"
}

# --- 2. a stamp at the system's newest commit is ready ----------------------
t_current_stamp_is_ready() {
    local root; root="$(new_root)"
    stamp "$root/src/webapp/dist/.built-sha" \
          "$(git_c "$root" log -1 --format=%H -- src/webapp src/proto)"
    stamp_tree "$root" webapp
    run_report "$root"
    if report_says 'sysmap["webapp"]["commits_behind"]' "0" \
                   'sysmap["webapp"]["minutes_behind"]' "0" \
                   'sysmap["webapp"]["ready"]' "True"; then
        pass "a stamp at the system's newest commit reports zero distance and ready"
    else
        fail "a stamp at the system's newest commit reports zero distance and ready" \
             "out: $(cat "$OUT")"
    fi
    rm -rf "$root"
}

# --- 3. commits behind are counted with the pathspec applied ----------------
t_commits_behind_counts_only_own_system() {
    local root behind; root="$(new_root)"
    behind="$(git_c "$root" log -1 --format=%H -- src/webapp src/proto)"
    stamp "$root/src/webapp/dist/.built-sha" "$behind"
    touch_system "$root" webapp "webapp change one"
    touch_system "$root" webapp "webapp change two"
    touch_system "$root" daemon "unrelated daemon change"
    run_report "$root"
    if report_says 'sysmap["webapp"]["commits_behind"]' "2" \
                   'sysmap["webapp"]["ready"]' "False"; then
        pass "commits_behind counts only commits touching the system's own pathspec"
    else
        fail "commits_behind counts only commits touching the system's own pathspec" \
             "out: $(cat "$OUT")"
    fi
    rm -rf "$root"
}

# --- 4. minutes behind is the commit-timestamp delta ------------------------
t_minutes_behind_is_timestamp_delta() {
    local root; root="$(new_root)"
    stamp "$root/src/webapp/dist/.built-sha" \
          "$(git_c "$root" log -1 --format=%H -- src/webapp src/proto)"
    touch_system "$root" webapp "webapp change"
    run_report "$root"
    # The webapp seed is the last but one and the seeds are an hour apart, so
    # the new commit (an hour past the last) sits exactly 2 hours after it.
    if report_says 'sysmap["webapp"]["minutes_behind"]' "120"; then
        pass "minutes_behind is the commit-timestamp delta between deployed and source"
    else
        fail "minutes_behind is the commit-timestamp delta between deployed and source" \
             "out: $(cat "$OUT")"
    fi
    rm -rf "$root"
}

# --- 5. a dirty stamp measures against its own sha and says so --------------
t_dirty_stamp_flagged_and_still_measured() {
    local root behind; root="$(new_root)"
    behind="$(git_c "$root" log -1 --format=%H -- src/webapp src/proto)"
    stamp "$root/src/webapp/dist/.built-sha" "$behind-dirty"
    touch_system "$root" webapp "webapp change"
    run_report "$root"
    if report_says 'sysmap["webapp"]["deployed_dirty"]' "True" \
                   'sysmap["webapp"]["commits_behind"]' "1"; then
        pass "a dirty stamp is flagged and still measured against its own sha"
    else
        fail "a dirty stamp is flagged and still measured against its own sha" \
             "out: $(cat "$OUT")"
    fi
    rm -rf "$root"
}

# --- 6. a stamp naming an unknown revision errors, without killing the run --
t_unknown_deployed_revision_errors_per_system() {
    local root systems=15; root="$(new_root)"
    # The launcher is reported on macOS alone.
    [ "$(uname)" != Darwin ] || systems=16
    stamp "$root/src/webapp/dist/.built-sha" "0123456789012345678901234567890123456789"
    run_report "$root"
    if [ "$RC" -eq 0 ] \
       && report_says 'sysmap["webapp"]["commits_behind"]' "None" \
                      '"not present in this checkout" in sysmap["webapp"]["error"]' "True" \
                      'len(d["systems"])' "$systems"; then
        pass "a stamp naming an unknown revision errors that system only, exit stays 0"
    else
        fail "a stamp naming an unknown revision errors that system only, exit stays 0" \
             "rc=$RC out: $(cat "$OUT")"
    fi
    rm -rf "$root"
}

# --- 7. a proto commit stales the systems that compile from it ---------------
t_proto_commit_stales_the_systems_that_compile_from_it() {
    local root; root="$(new_root)"
    touch_system "$root" proto "proto regeneration"
    run_report "$root"
    local want; want="$(head_sha "$root")"
    # The fixture's go.mod files say who compiles the generated Go: the daemon,
    # the store, the sidecar and learn `replace` it. Every other system's
    # build reads none of it (the shim-lock speaks no wire, the launcher reads
    # only src/proto/gen/swift, the shim and the webapp import none of it here), so
    # a proto regeneration genuinely cannot stale them.
    if report_says "sorted(s['name'] for s in d['systems'] if s['source_sha'] == '$want')" "['daemon', 'learn', 'shim-claude-sidecar', 'shim-store', 'zettel-chessboard', 'zettel-login', 'zettel-newsdigest', 'zettel-resources', 'zettel-watcher', 'zettel-wifi']"; then
        pass "a proto commit becomes the source revision of exactly the systems that compile from it"
    else
        fail "a proto commit becomes the source revision of exactly the systems that compile from it" \
             "want=$want out: $(cat "$OUT")"
    fi
    rm -rf "$root"
}

# --- 7a. the runner's roster is a daemon build input ------------------------
# The daemon compiles tools/test/runner/roster in (the merge gate's suite selection), so
# a roster commit stales the daemon and no other system. That the rest of
# tools/test/runner/ is no system's input is the package-level closure `go list` makes,
# pinned against real modules by test-lib-deploy-stamp.sh.
t_runner_roster_commit_stales_only_the_daemon() {
    local root before; root="$(new_root)"
    before="$(head_sha "$root")"
    mkdir -p "$root/tools/test/runner/roster"
    echo "package roster" > "$root/tools/test/runner/roster/roster.go"
    git_c "$root" add tools/test/runner/roster
    git_c "$root" commit -qm "roster change"
    local roster; roster="$(head_sha "$root")"
    run_report "$root"
    if report_says 'sysmap["daemon"]["source_sha"]' "$roster" \
                   "any(s['source_sha'] == '$roster' for s in d['systems'] if s['name'] not in ('daemon', 'zettel-wifi', 'zettel-watcher', 'zettel-login', 'zettel-chessboard', 'zettel-newsdigest', 'zettel-resources'))" "False"; then
        pass "a roster commit is the daemon's source revision and no other system's"
    else
        fail "a roster commit is the daemon's source revision and no other system's" \
             "before=$before roster=$roster out: $(cat "$OUT")"
    fi
    rm -rf "$root"
}

# --- 7b. proto review artifacts are not build inputs ------------------------
# A commit touching only src/proto/figma-idl-draft/ or the sketch must not advance
# any system's source revision: no build reads them, so the staleness check
# never rebuilds for them and a gate counting them can never be satisfied.
t_proto_review_artifact_commit_stales_nothing() {
    local root before; root="$(new_root)"
    before="$(head_sha "$root")"
    mkdir -p "$root/src/proto/figma-idl-draft"
    echo "draft round" > "$root/src/proto/figma-idl-draft/feed.proto"
    echo "sketch note" >> "$root/src/proto/SKETCH-figma-idl.md"
    git_c "$root" add src/proto/figma-idl-draft src/proto/SKETCH-figma-idl.md
    git_c "$root" commit -qm "draft review round"
    run_report "$root"
    local draft; draft="$(head_sha "$root")"
    if [ "$draft" != "$before" ] \
       && report_says "any(s['source_sha'] == '$draft' for s in d['systems'])" "False"; then
        pass "a draft/sketch-only commit advances no system's source revision"
    else
        fail "a draft/sketch-only commit advances no system's source revision" \
             "draft=$draft out: $(cat "$OUT")"
    fi
    rm -rf "$root"
}

# advertise_daemon ROOT PID — the daemon.addr a serving daemon publishes.
advertise_daemon() {
    stamp "$1/home/Zettel Home/state/daemon.addr" "127.0.0.1:56622
pid=$2
private=127.0.0.1:59159"
}

# --- the serving daemon is the one daemon.addr advertises -------------------
# Every `zettel` command runs the daemon's binary, so a process table search
# answers with whichever came first.
t_the_daemon_is_the_advertised_one_never_a_command() {
    local root; root="$(new_root)"
    echo binary > "$root/src/daemon/bin/zettel"
    advertise_daemon "$root" 999
    FAKE_PROC_MATCH="zettel" FAKE_PROC_PID=75626 run_report "$root"
    if report_says 'sysmap["daemon"]["running"]["pid"]' "999"; then
        pass "the running daemon is the advertised one, not a zettel command"
    else
        fail "the running daemon is the advertised one, not a zettel command" \
             "rc=$RC out: $(cat "$OUT") err: $(cat "$root/err.txt")"
    fi
    rm -rf "$root"
}

t_no_advertised_daemon_reports_none_running() {
    local case root
    for case in "no advertisement" "a dead advertiser"; do
        root="$(new_root)"
        echo binary > "$root/src/daemon/bin/zettel"
        [ "$case" = "no advertisement" ] || advertise_daemon "$root" 999
        FAKE_DEAD_PID=999 FAKE_PROC_MATCH="zettel" FAKE_PROC_PID=75626 run_report "$root"
        if report_says 'sysmap["daemon"]["running"]' "None"; then
            pass "$case reports no running daemon, though a zettel command runs"
        else
            fail "$case reports no running daemon, though a zettel command runs" \
                 "rc=$RC out: $(cat "$OUT") err: $(cat "$root/err.txt")"
        fi
        rm -rf "$root"
    done
}

t_an_advertisement_naming_no_pid_is_not_ready() {
    local root; root="$(new_root)"
    stamp "$root/src/daemon/bin/.built-sha" "$(head_sha "$root")"
    stamp_tree "$root" daemon
    stamp "$root/home/Zettel Home/state/daemon.addr" "127.0.0.1:56622"
    run_report "$root"
    if report_says 'sysmap["daemon"]["ready"]' "False" \
                   '"names no pid" in sysmap["daemon"]["error"]' "True"; then
        pass "an advertisement naming no pid leaves the daemon not ready, with the reason"
    else
        fail "an advertisement naming no pid leaves the daemon not ready, with the reason" \
             "rc=$RC out: $(cat "$OUT") err: $(cat "$root/err.txt")"
    fi
    rm -rf "$root"
}

# --- 8. a running daemon older than its binary is stale ---------------------
t_daemon_binary_newer_than_process_is_stale() {
    local root; root="$(new_root)"
    stamp "$root/src/daemon/bin/.built-sha" "$(head_sha "$root")"
    echo binary > "$root/src/daemon/bin/zettel"   # written just now
    advertise_daemon "$root" 999
    set +e
    HOME="$root/home" ZETTEL_HOME="$root/home/Zettel Home" PATH="$root/stubs:$PATH" \
        FAKE_PROC_ETIME="10:00" \
        bash "$root/tools/diagnose/readiness-report.sh" >"$root/out.json" 2>"$root/err.txt"
    RC=$?
    set -e
    OUT="$root/out.json"
    if report_says 'sysmap["daemon"]["running"]["pid"]' "999" \
                   'sysmap["daemon"]["running"]["stale_binary"]' "True" \
                   'sysmap["daemon"]["ready"]' "False"; then
        pass "a daemon process older than its binary is stale, and not ready"
    else
        fail "a daemon process older than its binary is stale, and not ready" \
             "rc=$RC out: $(cat "$OUT") err: $(cat "$root/err.txt")"
    fi
    rm -rf "$root"
}

# --- 9. a running daemon newer than its binary is not stale -----------------
t_daemon_started_after_binary_is_fresh() {
    local root; root="$(new_root)"
    stamp "$root/src/daemon/bin/.built-sha" "$(head_sha "$root")"
    stamp_tree "$root" daemon
    echo binary > "$root/src/daemon/bin/zettel"
    touch -t 202001010000 "$root/src/daemon/bin/zettel"
    advertise_daemon "$root" 1001
    set +e
    HOME="$root/home" ZETTEL_HOME="$root/home/Zettel Home" PATH="$root/stubs:$PATH" \
        FAKE_PROC_ETIME="00:05" \
        bash "$root/tools/diagnose/readiness-report.sh" >"$root/out.json" 2>"$root/err.txt"
    RC=$?
    set -e
    OUT="$root/out.json"
    if report_says 'sysmap["daemon"]["running"]["stale_binary"]' "False" \
                   'sysmap["daemon"]["ready"]' "True"; then
        pass "a daemon process started after its binary was written is not stale"
    else
        fail "a daemon process started after its binary was written is not stale" \
             "rc=$RC out: $(cat "$OUT") err: $(cat "$root/err.txt")"
    fi
    rm -rf "$root"
}

# --- 9b. an elapsed time that is no time ends the report --------------------
# The gate must not pass, and no document may read as a whole one, however ps
# answers: an arithmetic error on it once left the loop over the systems and
# passed the gate on an empty report.
unreadable_etime_fails() { # NAME ETIME ARG...
    local name="$1" etime="$2" root rc=0; shift 2
    root="$(new_root)"
    advertise_daemon "$root" 1002
    HOME="$root/home" ZETTEL_HOME="$root/home/Zettel Home" PATH="$root/stubs:$PATH" \
        FAKE_PROC_ETIME="$etime" \
        bash "$root/tools/diagnose/readiness-report.sh" "$@" >"$root/out.json" 2>"$root/err.txt" || rc=$?
    if [ "$rc" -eq 1 ] \
       && grep -qF "ps gives pid 1002 an elapsed time of \"$etime\"" "$root/err.txt" \
       && ! python3 -c 'import json, sys; json.load(open(sys.argv[1]))' "$root/out.json" 2>/dev/null; then
        pass "$name"
    else
        fail "$name" "rc=$rc out: $(cat "$root/out.json") err: $(cat "$root/err.txt")"
    fi
    rm -rf "$root"
}
t_an_unreadable_elapsed_time_fails_the_gate() {
    unreadable_etime_fails "a negative elapsed time fails the gate" "00:-3" --require-ready daemon
}
t_an_unreadable_elapsed_time_ends_the_report() {
    unreadable_etime_fails "an elapsed time with no number ends the report" "-"
}

# --- 9c. neither is a commit time or a file time that is no number ----------
# stub_program_answer ROOT PROGRAM MATCH ANSWER — PROGRAM prints ANSWER when its
# arguments hold MATCH, and is itself for every other call.
stub_program_answer() {
    local real; real="$(command -v "$2")"
    printf '#!/bin/bash\ncase "$*" in *%q*) printf "%%s\\n" %q; exit 0 ;; esac\nexec %q "$@"\n' \
        "$3" "$4" "$real" > "$1/stubs/$2"
    chmod +x "$1/stubs/$2"
}
t_an_unreadable_commit_time_ends_the_report() {
    local root; root="$(new_root)"
    stamp "$root/src/daemon/bin/.built-sha" "$(head_sha "$root")"
    touch_system "$root" daemon "daemon change"
    stub_program_answer "$root" git "show -s --format=%ct" "1700000000 1700000001"
    run_report "$root"
    if [ "$RC" -eq 1 ] \
       && grep -qF 'is "1700000000 1700000001", which is not a number' "$root/err.txt"; then
        pass "a commit time that is no number ends the report"
    else
        fail "a commit time that is no number ends the report" "rc=$RC err: $(cat "$root/err.txt")"
    fi
    rm -rf "$root"
}
t_an_unreadable_binary_time_ends_the_report() {
    local root; root="$(new_root)"
    echo binary > "$root/src/daemon/bin/zettel"
    stub_program_answer "$root" stat "src/daemon/bin/zettel" ""
    advertise_daemon "$root" 1003
    run_report "$root"
    if [ "$RC" -eq 1 ] \
       && grep -qF 'src/daemon/bin/zettel is "", which is not a number' "$root/err.txt"; then
        pass "a binary's modification time that is no number ends the report"
    else
        fail "a binary's modification time that is no number ends the report" "rc=$RC err: $(cat "$root/err.txt")"
    fi
    rm -rf "$root"
}

# write_service_report FILE PID BUILD — a report exactly as buildreport.Write
# lays it down: Go encoding/json's compact two-field object.
write_service_report() {
    mkdir -p "$(dirname "$1")"
    printf '{"pid":%s,"build":"%s"}' "$2" "$3" > "$1"
}

# --- 10. a launchd service reporting another build is stale -----------------
# The service's report (written at boot into the default run dir, since HOME is
# the fixture's) names a live pid running a DIFFERENT binary than the one
# installed: an install that restarted nothing.
t_service_fingerprint_mismatch_is_stale() {
    local root cache; root="$(new_root)"
    cache="$root/home/Zettel Home/bin"
    stamp "$cache/.shim-store.built-sha" "$(head_sha "$root")"
    printf 'installed-v2' > "$cache/shim-store"
    write_service_report "$root/home/Zettel Home/run/shim-store.build.json" \
        "$$" "$(printf 'installed-v1' | shasum -a 256 | cut -d' ' -f1)"
    set +e
    HOME="$root/home" ZETTEL_HOME="$root/home/Zettel Home" PATH="$root/stubs:$PATH" \
        FAKE_PROC_MATCH="shim-store" FAKE_PROC_PID=555 \
        bash "$root/tools/diagnose/readiness-report.sh" >"$root/out.json" 2>"$root/err.txt"
    RC=$?
    set -e
    OUT="$root/out.json"
    if report_says 'sysmap["shim-store"]["running"]["stale_binary"]' "True" \
                   'sysmap["shim-store"]["ready"]' "False"; then
        pass "a service whose build report names another binary than the installed one is stale"
    else
        fail "a service whose build report names another binary than the installed one is stale" \
             "rc=$RC out: $(cat "$OUT") err: $(cat "$root/err.txt")"
    fi
    rm -rf "$root"
}

# --- the launcher (macOS) is reported from the installed app's stamps ---
# The cache bin's stamps are left by a build of a staged bundle, and say
# nothing of the installed app.
t_launcher_is_reported_on_macos_from_its_stamps() {
    if [ "$(uname)" != Darwin ]; then
        pass "the launcher is reported only on macOS (skipped elsewhere)"
        return
    fi
    local root apps cache; root="$(new_root)"
    apps="$root/home/Zettel Home/Applications"
    cache="$root/home/Zettel Home/bin"
    mkdir -p "$apps" "$cache"
    stamp "$apps/.Zettel.app.built-sha" "$(head_sha "$root")"
    stamp_tree "$root" launcher
    stamp "$cache/.Zettel.app.built-sha" "$(printf '%040d' 1)"
    stamp "$cache/.Zettel.app.source-tree" "an-older-tree"
    run_report "$root"
    if report_says 'sysmap["launcher"]["ready"]' "True" \
                   'sysmap["launcher"]["deployed_sha"]' "$(head_sha "$root")"; then
        pass "the launcher is reported from the installed app's stamps"
    else
        fail "the launcher is reported from the installed app's stamps" "rc=$RC out: $(cat "$OUT") err: $(cat "$root/err.txt")"
    fi
    rm -rf "$root"
}

# A running launcher is current when its report names the INSTALLED app's
# executable.
t_a_running_launcher_is_judged_by_the_installed_executable() {
    if [ "$(uname)" != Darwin ]; then
        pass "the launcher is reported only on macOS (skipped elsewhere)"
        return
    fi
    local case build want_stale want_ready root apps exe
    for case in installed older; do
        root="$(new_root)"
        apps="$root/home/Zettel Home/Applications"
        exe="$apps/Zettel.app/Contents/MacOS/Zettel"
        mkdir -p "${exe%/*}"
        printf 'installed-v2' > "$exe"
        stamp "$apps/.Zettel.app.built-sha" "$(head_sha "$root")"
        stamp_tree "$root" launcher
        if [ "$case" = installed ]; then
            build="$(shasum -a 256 "$exe" | cut -d' ' -f1)" want_stale=False want_ready=True
        else
            build="$(printf 'installed-v1' | shasum -a 256 | cut -d' ' -f1)" want_stale=True want_ready=False
        fi
        mkdir -p "$root/home/Zettel Home/run"
        # As the launcher writes it: Swift sorts the keys, so build leads.
        printf '{"build":"%s","pid":%s}' "$build" "$$" \
            > "$root/home/Zettel Home/run/launcher.build.json"
        FAKE_PROC_MATCH="Zettel.app/Contents/MacOS/Zettel" FAKE_PROC_PID=557 run_report "$root"
        if report_says 'sysmap["launcher"]["running"]["stale_binary"]' "$want_stale" \
                       'sysmap["launcher"]["ready"]' "$want_ready"; then
            pass "a running launcher reporting the $case build: stale_binary $want_stale"
        else
            fail "a running launcher reporting the $case build: stale_binary $want_stale" \
                 "rc=$RC out: $(cat "$OUT") err: $(cat "$root/err.txt")"
        fi
        rm -rf "$root"
    done
}

# --- 11. a live service reporting the installed build is not stale ---------
t_service_fingerprint_match_is_fresh() {
    local root cache; root="$(new_root)"
    cache="$root/home/Zettel Home/bin"
    stamp "$cache/.shim-store.built-sha" "$(head_sha "$root")"
    stamp_tree "$root" shim-store
    printf 'installed-v2' > "$cache/shim-store"
    write_service_report "$root/home/Zettel Home/run/shim-store.build.json" \
        "$$" "$(shasum -a 256 "$cache/shim-store" | cut -d' ' -f1)"
    set +e
    HOME="$root/home" ZETTEL_HOME="$root/home/Zettel Home" PATH="$root/stubs:$PATH" \
        FAKE_PROC_MATCH="shim-store" FAKE_PROC_PID=556 \
        bash "$root/tools/diagnose/readiness-report.sh" >"$root/out.json" 2>"$root/err.txt"
    RC=$?
    set -e
    OUT="$root/out.json"
    if report_says 'sysmap["shim-store"]["running"]["stale_binary"]' "False" \
                   'sysmap["shim-store"]["ready"]' "True"; then
        pass "a live service whose build report is the installed binary's hash is not stale"
    else
        fail "a live service whose build report is the installed binary's hash is not stale" \
             "rc=$RC out: $(cat "$OUT") err: $(cat "$root/err.txt")"
    fi
    rm -rf "$root"
}

# --- 12. systems with no long-lived process report running: null ------------
t_processless_systems_report_null_running() {
    local root; root="$(new_root)"
    run_report "$root"
    if report_says 'sysmap["shim"]["running"]' "None" \
                   'sysmap["webapp"]["running"]' "None"; then
        pass "shim and webapp report a null running process rather than a fabricated one"
    else
        fail "shim and webapp report a null running process rather than a fabricated one" \
             "out: $(cat "$OUT")"
    fi
    rm -rf "$root"
}

# --- 13. elisp is absent from the report ------------------------------------
t_elisp_is_not_reported() {
    local root; root="$(new_root)"
    run_report "$root"
    if report_says '"elisp" in sysmap' "False"; then
        pass "elisp is deliberately absent from the systems list"
    else
        fail "elisp is deliberately absent from the systems list" "out: $(cat "$OUT")"
    fi
    rm -rf "$root"
}

# --- 14. outside a git checkout the report refuses rather than inventing ----
t_no_git_checkout_exits_nonzero() {
    local root; root="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    mkdir -p "$root/tools/diagnose" "$root/tools/lib" "$root/home"
    cp "$SCRIPT_UNDER_TEST" "$root/tools/diagnose/readiness-report.sh"
    cp "$LIB_UNDER_TEST" "$root/tools/lib/lib-deploy-stamp.sh"
    cp "$THIS_DIR/../lib/lib-stat.sh" "$THIS_DIR/../lib/lib-home.sh" "$root/tools/lib/"
    make_stubs "$root/stubs"
    # A temp dir can sit under an unrelated checkout on some machines; point
    # git at a ceiling so the probe is decided by THIS tree.
    set +e
    HOME="$root/home" ZETTEL_HOME="$root/home/Zettel Home" PATH="$root/stubs:$PATH" GIT_CEILING_DIRECTORIES="$root" \
        bash "$root/tools/diagnose/readiness-report.sh" >"$root/out.json" 2>"$root/err.txt"
    RC=$?
    set -e
    if [ "$RC" -eq 1 ] && grep -q "not inside a git checkout" "$root/err.txt"; then
        pass "outside a git checkout the report exits 1 rather than inventing one"
    else
        fail "outside a git checkout the report exits 1 rather than inventing one" \
             "rc=$RC err: $(cat "$root/err.txt")"
    fi
    rm -rf "$root"
}

# --- 15. an unknown argument is rejected ------------------------------------
t_unknown_argument_exits_two() {
    local root; root="$(new_root)"
    set +e
    HOME="$root/home" ZETTEL_HOME="$root/home/Zettel Home" PATH="$root/stubs:$PATH" \
        bash "$root/tools/diagnose/readiness-report.sh" --nope >"$root/out.json" 2>"$root/err.txt"
    RC=$?
    set -e
    if [ "$RC" -eq 2 ] && grep -q "unknown argument" "$root/err.txt"; then
        pass "an unknown argument exits 2 with a usage message"
    else
        fail "an unknown argument exits 2 with a usage message" \
             "rc=$RC err: $(cat "$root/err.txt")"
    fi
    rm -rf "$root"
}

# --- 16. the gate passes with source/deployed identities in JSON ------------
t_required_ready_gate_passes_with_revisions() {
    local root sha; root="$(new_root)"
    sha="$(git_c "$root" log -1 --format=%H -- src/webapp src/proto)"
    stamp "$root/src/webapp/dist/.built-sha" "$sha"
    stamp_tree "$root" webapp
    run_required_report "$root" webapp
    if [ "$RC" -eq 0 ] \
       && report_says 'd["gate"]["ready"]' "True" \
                      'd["gate"]["deployed_sha"]' "$sha" \
                      'd["gate"]["source_sha"]' "$sha"; then
        pass "a current required system passes with both revisions in the structured gate"
    else
        fail "a current required system passes with both revisions in the structured gate" \
             "rc=$RC out: $(cat "$OUT") err: $(cat "$root/err.txt")"
    fi
    rm -rf "$root"
}

# --- 17. the gate keeps JSON but fails loudly on revision drift -------------
t_required_ready_gate_fails_with_revisions_on_drift() {
    local root deployed source; root="$(new_root)"
    deployed="$(git_c "$root" log -1 --format=%H -- src/webapp src/proto)"
    stamp "$root/src/webapp/dist/.built-sha" "$deployed"
    stamp_tree "$root" webapp
    touch_system "$root" webapp "webapp gate drift"
    source="$(head_sha "$root")"
    run_required_report "$root" webapp
    if [ "$RC" -eq 3 ] \
       && report_says 'd["gate"]["ready"]' "False" \
                      'd["gate"]["deployed_sha"]' "$deployed" \
                      'd["gate"]["source_sha"]' "$source" \
                      '"built from source revision" in d["gate"]["error"]' "True"; then
        pass "a drifting required system exits nonzero with both revisions in valid JSON"
    else
        fail "a drifting required system exits nonzero with both revisions in valid JSON" \
             "rc=$RC out: $(cat "$OUT") err: $(cat "$root/err.txt")"
    fi
    rm -rf "$root"
}

# --- the verdict is the BUILD's staleness answer, off the same stamp --------
#
# On 2026-09-09 these were two separate computations — the build scanning
# hand-listed mtimes, the report counting commits over a pathspec — and they
# disagreed: the gate said the shim was three commits behind while every
# un-forced build said fresh and refused to rebuild it. These pin the four
# shapes of that disagreement shut.

# The defect itself: a commit under a path the old mtime scan never looked at.
# The report must call it not-ready, and the reason must name both revisions so
# the state is actionable from the JSON alone.
t_source_tree_drift_is_not_ready() {
    local root; root="$(new_root)"
    stamp "$root/src/webapp/dist/.built-sha" "$(head_sha "$root")"
    stamp_tree "$root" webapp
    touch_system "$root" webapp "webapp source moved on"
    run_report "$root"
    if report_says 'sysmap["webapp"]["source_tree_stale"]' "True" \
                   'sysmap["webapp"]["ready"]' "False" \
                   '"built from source revision" in sysmap["webapp"]["error"]' "True"; then
        pass "a source set that moved past the artifact's stamp is not ready"
    else
        fail "a source set that moved past the artifact's stamp is not ready" \
             "out: $(cat "$OUT")"
    fi
    rm -rf "$root"
}

# The mirror image, and the one that makes the gate CLEARABLE: a change and its
# own revert leave the system two commits behind with identical content. The
# build (correctly) will not rebuild that, so a gate that failed on the commit
# count would be a gate no rebuild could ever clear — exactly the trap `--force`
# had to be reached for. Distance is reported; readiness is not decided by it.
t_reverted_change_is_ready_though_commits_behind() {
    local root; root="$(new_root)"
    local deployed
    deployed="$(head_sha "$root")"
    touch_system "$root" webapp "webapp change"
    git_c "$root" revert --no-edit HEAD >/dev/null
    # Stamped from the state the artifact was built at, which the revert has
    # restored: same content, two commits later.
    stamp "$root/src/webapp/dist/.built-sha" "$deployed"
    stamp_tree "$root" webapp
    run_report "$root"
    if report_says 'sysmap["webapp"]["commits_behind"]' "2" \
                   'sysmap["webapp"]["source_tree_stale"]' "False" \
                   'sysmap["webapp"]["ready"]' "True"; then
        pass "a change and its revert are reported as distance but do not fail readiness"
    else
        fail "a change and its revert are reported as distance but do not fail readiness" \
             "out: $(cat "$OUT")"
    fi
    rm -rf "$root"
}

# A dirty tree is REPORTED, never blocking. Refusing while a checkout has
# uncommitted work would refuse every deploy a developer makes from a working
# tree, and no rebuild could clear that either.
t_dirty_tree_is_flagged_but_still_ready() {
    local root; root="$(new_root)"
    stamp "$root/src/webapp/dist/.built-sha" "$(head_sha "$root")"
    stamp_tree "$root" webapp
    echo "uncommitted" >> "$root/src/webapp/src/main.ts"
    run_report "$root"
    if report_says 'sysmap["webapp"]["source_dirty"]' "True" \
                   'sysmap["webapp"]["ready"]' "True"; then
        pass "an uncommitted edit is flagged as dirty without failing readiness"
    else
        fail "an uncommitted edit is flagged as dirty without failing readiness" \
             "out: $(cat "$OUT")"
    fi
    rm -rf "$root"
}

# A built-sha with no source-tree beside it is an artifact from a build that
# predates the stamp, and nothing can say what it was built from.
t_missing_source_tree_stamp_is_not_ready() {
    local root; root="$(new_root)"
    stamp "$root/src/webapp/dist/.built-sha" "$(head_sha "$root")"
    run_report "$root"
    if report_says 'sysmap["webapp"]["built_tree"]' "None" \
                   'sysmap["webapp"]["ready"]' "False" \
                   '"source-tree" in sysmap["webapp"]["error"]' "True"; then
        pass "a built-sha with no .source-tree beside it is not ready"
    else
        fail "a built-sha with no .source-tree beside it is not ready" \
             "out: $(cat "$OUT")"
    fi
    rm -rf "$root"
}

# --- service_needs_bounce, straight off the library ---------------------------
#
# The one authority for "is this launchd service running the installed binary",
# read by this report and restated by nothing: the service's own build report.
# Each edge is one case. The reports go under ZETTEL_LOCK_DIR, the variable
# the services themselves honor.

# bounce_fixture — a temp dir holding an installed shim-store binary, with
# ZETTEL_LOCK_DIR pointed at its run dir. Sets BOUNCE_DIR, BOUNCE_BIN,
# BOUNCE_REPORT, BOUNCE_BUILD.
bounce_fixture() {
    BOUNCE_DIR="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
    BOUNCE_BIN="$BOUNCE_DIR/bin"
    mkdir -p "$BOUNCE_BIN" "$BOUNCE_DIR/run"
    printf 'the-installed-store' > "$BOUNCE_BIN/shim-store"
    BOUNCE_BUILD="$(shasum -a 256 "$BOUNCE_BIN/shim-store" | cut -d' ' -f1)"
    BOUNCE_REPORT="$BOUNCE_DIR/run/shim-store.build.json"
}

# needs_bounce — run service_needs_bounce on the fixture; echo "bounce" or
# "fresh", stderr to $BOUNCE_DIR/err.
needs_bounce() {
    if ZETTEL_LOCK_DIR="$BOUNCE_DIR/run" \
           service_needs_bounce "$BOUNCE_BIN/shim-store" shim-store 2>"$BOUNCE_DIR/err"; then
        echo bounce
    else
        echo fresh
    fi
}

# dead_pid — the pid of a child that has already exited and been reaped.
dead_pid() {
    local pid
    true & pid=$!
    wait "$pid"
    printf '%s' "$pid"
}

t_bounce_live_matching_report_is_fresh() {
    local got; bounce_fixture
    write_service_report "$BOUNCE_REPORT" "$$" "$BOUNCE_BUILD"
    got="$(needs_bounce)"
    if [ "$got" = fresh ] && [ ! -s "$BOUNCE_DIR/err" ]; then
        pass "bounce: a live pid reporting the installed binary's hash needs no bounce"
    else
        fail "bounce: a live pid reporting the installed binary's hash needs no bounce" \
             "got=$got err: $(cat "$BOUNCE_DIR/err")"
    fi
    rm -rf "$BOUNCE_DIR"
}

t_bounce_live_report_with_build_first_is_fresh() {
    local got
    bounce_fixture
    printf '{"build":"%s","pid":%s}' "$BOUNCE_BUILD" "$$" > "$BOUNCE_REPORT"
    got="$(needs_bounce)"
    if [ "$got" = fresh ] && [ ! -s "$BOUNCE_DIR/err" ]; then
        pass "a live report written with build first, as the launcher writes it, is fresh"
    else
        fail "a live report written with build first, as the launcher writes it, is fresh" \
             "got=$got err: $(cat "$BOUNCE_DIR/err")"
    fi
    rm -rf "$BOUNCE_DIR"
}

t_bounce_missing_binary_is_stale() {
    local got; bounce_fixture
    write_service_report "$BOUNCE_REPORT" "$$" "$BOUNCE_BUILD"
    rm -f "$BOUNCE_BIN/shim-store"
    got="$(needs_bounce)"
    if [ "$got" = bounce ]; then
        pass "bounce: a missing installed binary needs a bounce"
    else
        fail "bounce: a missing installed binary needs a bounce" "got=$got"
    fi
    rm -rf "$BOUNCE_DIR"
}

t_bounce_missing_report_is_stale() {
    local got; bounce_fixture
    got="$(needs_bounce)"
    if [ "$got" = bounce ]; then
        pass "bounce: a service with no build report needs a bounce"
    else
        fail "bounce: a service with no build report needs a bounce" "got=$got"
    fi
    rm -rf "$BOUNCE_DIR"
}

t_bounce_dead_pid_is_stale() {
    local got; bounce_fixture
    write_service_report "$BOUNCE_REPORT" "$(dead_pid)" "$BOUNCE_BUILD"
    got="$(needs_bounce)"
    if [ "$got" = bounce ]; then
        pass "bounce: a report whose pid is not alive needs a bounce"
    else
        fail "bounce: a report whose pid is not alive needs a bounce" "got=$got"
    fi
    rm -rf "$BOUNCE_DIR"
}

t_bounce_mismatched_hash_is_stale() {
    local got; bounce_fixture
    write_service_report "$BOUNCE_REPORT" "$$" \
        "$(printf 'the-previous-store' | shasum -a 256 | cut -d' ' -f1)"
    got="$(needs_bounce)"
    if [ "$got" = bounce ]; then
        pass "bounce: a report naming another build than the installed binary needs a bounce"
    else
        fail "bounce: a report naming another build than the installed binary needs a bounce" \
             "got=$got"
    fi
    rm -rf "$BOUNCE_DIR"
}

# A report that exists and does not parse is a FAULT: stale, and said so on
# stderr naming the file, never silently fresh.
t_bounce_unparseable_report_is_stale_and_warns() {
    local got; bounce_fixture
    printf '{"pid":%s,"build":' "$$" > "$BOUNCE_REPORT"
    got="$(needs_bounce)"
    if [ "$got" = bounce ] && grep -q "WARNING" "$BOUNCE_DIR/err" &&
           grep -qF "$BOUNCE_REPORT" "$BOUNCE_DIR/err"; then
        pass "bounce: an unparseable report needs a bounce and warns naming the file"
    else
        fail "bounce: an unparseable report needs a bounce and warns naming the file" \
             "got=$got err: $(cat "$BOUNCE_DIR/err")"
    fi
    rm -rf "$BOUNCE_DIR"
}

readiness_group_build_distance() {
    t_missing_stamp_is_unknown
    t_an_error_naming_a_quoted_path_is_valid_json
    t_every_artifact_is_read_from_its_listed_stamps
    t_current_stamp_is_ready
    t_commits_behind_counts_only_own_system
    t_minutes_behind_is_timestamp_delta
    t_dirty_stamp_flagged_and_still_measured
    t_unknown_deployed_revision_errors_per_system
}

readiness_group_inputs() {
    t_proto_commit_stales_the_systems_that_compile_from_it
    t_runner_roster_commit_stales_only_the_daemon
    t_proto_review_artifact_commit_stales_nothing
}

# --- a system of a feature that is off is not installed ---------------------
t_a_system_of_a_feature_that_is_off_is_not_installed() {
    local value root
    for value in unset "" off; do
        root="$(new_root)"
        if [ "$value" = unset ]; then
            ( unset ZETTEL_CHESSCOM; run_report "$root" )
        else
            ( ZETTEL_CHESSCOM="$value" run_report "$root" )
        fi
        OUT="$root/out.json"
        if report_says 'sysmap["zettel-chessboard"]["installed"]' "False" \
                       'sysmap["zettel-chessboard"]["ready"]' "None" \
                       '"ZETTEL_CHESSCOM" in sysmap["zettel-chessboard"]["reason"]' "True" \
                       '"error" in sysmap["zettel-chessboard"]' "False"; then
            pass "ZETTEL_CHESSCOM '$value': the chess board service is not installed, not unready"
        else
            fail "ZETTEL_CHESSCOM '$value': the chess board service is not installed, not unready" \
                 "out: $(cat "$OUT") err: $(cat "$root/err.txt")"
        fi
        rm -rf "$root"
    done
}

# Exactly the reported services a manifest gates behind a feature are the ones
# the report calls not installed with every feature off.
t_the_not_installed_systems_are_the_manifests_gated_services() {
    local root want; root="$(new_root)"
    want="$(python3 -c '
import json, sys
m = json.load(open(sys.argv[1]))
print(sorted("zettel-" + r["label"].removeprefix("com.zettel.").replace("-", "") for r in m["requirements"] if r.get("kind") == "service" and r.get("enabled_by")))
' "$THIS_DIR/../../src/daemon/requirements.json")"
    ZETTEL_CHESSCOM=off run_report "$root"
    if report_says 'sorted(s["name"] for s in d["systems"] if s.get("installed") is False)' "$want"; then
        pass "the systems reported not installed are the manifest's feature-gated services"
    else
        fail "the systems reported not installed are the manifest's feature-gated services" \
             "want: $want out: $(cat "$OUT") err: $(cat "$root/err.txt")"
    fi
    rm -rf "$root"
}

t_an_unreadable_feature_variable_is_an_error() {
    local root; root="$(new_root)"
    ZETTEL_CHESSCOM=yes run_report "$root"
    if report_says 'sysmap["zettel-chessboard"]["ready"]' "False" \
                   '"ZETTEL_CHESSCOM is \"yes\"" in sysmap["zettel-chessboard"]["error"]' "True" \
                   '"installed" in sysmap["zettel-chessboard"]' "False"; then
        pass "a feature variable that is neither on nor off is an error, never a guess"
    else
        fail "a feature variable that is neither on nor off is an error, never a guess" \
             "rc=$RC out: $(cat "$OUT") err: $(cat "$root/err.txt")"
    fi
    rm -rf "$root"
}

t_requiring_a_system_that_is_not_installed_fails_the_gate() {
    local root; root="$(new_root)"
    ZETTEL_CHESSCOM=off run_required_report "$root" zettel-chessboard
    if [ "$RC" -eq 3 ] && report_says 'd["gate"]["ready"]' "False" \
                                      '"not installed" in d["gate"]["error"]' "True"; then
        pass "the gate for a system that is not installed fails and says so"
    else
        fail "the gate for a system that is not installed fails and says so" \
             "rc=$RC out: $(cat "$OUT") err: $(cat "$root/err.txt")"
    fi
    rm -rf "$root"
}

readiness_group_features() {
    t_a_system_of_a_feature_that_is_off_is_not_installed
    t_the_not_installed_systems_are_the_manifests_gated_services
    t_an_unreadable_feature_variable_is_an_error
    t_requiring_a_system_that_is_not_installed_fails_the_gate
}

readiness_group_processes() {
    t_the_daemon_is_the_advertised_one_never_a_command
    t_no_advertised_daemon_reports_none_running
    t_an_advertisement_naming_no_pid_is_not_ready
    t_daemon_binary_newer_than_process_is_stale
    t_daemon_started_after_binary_is_fresh
    t_an_unreadable_elapsed_time_fails_the_gate
    t_an_unreadable_elapsed_time_ends_the_report
    t_an_unreadable_commit_time_ends_the_report
    t_an_unreadable_binary_time_ends_the_report
    t_service_fingerprint_mismatch_is_stale
    t_service_fingerprint_match_is_fresh
    t_launcher_is_reported_on_macos_from_its_stamps
    t_a_running_launcher_is_judged_by_the_installed_executable
    t_processless_systems_report_null_running
    t_elisp_is_not_reported
}

readiness_group_cli() {
    t_no_git_checkout_exits_nonzero
    t_unknown_argument_exits_two
    t_required_ready_gate_passes_with_revisions
    t_required_ready_gate_fails_with_revisions_on_drift
}

readiness_group_source_tree() {
    t_source_tree_drift_is_not_ready
    t_reverted_change_is_ready_though_commits_behind
    t_dirty_tree_is_flagged_but_still_ready
    t_missing_source_tree_stamp_is_not_ready
}

readiness_group_bounce() {
    t_bounce_live_report_with_build_first_is_fresh
    t_bounce_live_matching_report_is_fresh
    t_bounce_missing_binary_is_stale
    t_bounce_missing_report_is_stale
    t_bounce_dead_pid_is_stale
    t_bounce_mismatched_hash_is_stale
    t_bounce_unparseable_report_is_stale_and_warns
}

test_split_run build-distance readiness_group_build_distance
test_split_run inputs readiness_group_inputs
test_split_run processes readiness_group_processes
test_split_run cli readiness_group_cli
test_split_run source-tree readiness_group_source_tree
test_split_run bounce readiness_group_bounce
test_split_run features readiness_group_features

harness_finish
