#!/usr/bin/env bash
# Hermetic tests of tools/install/remove-old-directories.sh, each in a made-up
# checkout under a temporary directory.

# Tests run only at background priority: re-exec once through tools/test/background.sh.
[[ -n ${ZETTEL_BACKGROUND_PRIORITY:-} ]] || exec "$(dirname "${BASH_SOURCE[0]}")/../test/background.sh" bash "${BASH_SOURCE[0]}" "$@"

set -euo pipefail

THIS_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"

# shellcheck source=../lib/lib-harness-report.sh
. "$THIS_DIR/../lib/lib-harness-report.sh"

WORK="$(mktemp -d "${TMPDIR:-/tmp}/old-directories.XXXXXX")"
trap 'rm -rf "$WORK"' EXIT

# checkout NAME FILE... — a checkout holding the script and each FILE, whose
# path holds a space, as a user's may.
checkout() {
    local root="$WORK/a checkout/$1" file
    shift
    mkdir -p "$root/tools/install" "$root/.zettel"
    cp "$THIS_DIR/remove-old-directories.sh" "$root/tools/install/"
    for file in "$@"; do
        mkdir -p "$(dirname "$root/$file")"
        echo x >"$root/$file"
    done
    printf '%s\n' "$root"
}

run() {
    RC=0
    OUT="$(bash "$1/tools/install/remove-old-directories.sh" 2>&1)" || RC=$?
}

# left ROOT — every file and directory under ROOT but the script and record.
left() {
    (cd "$1" && find . -mindepth 1 ! -path './tools*' ! -path './.zettel*' | sort)
}

root="$(checkout clean \
    agent-shim/claude/shim/dist/main.js agent-shim/sockethold/sockethold daemon/bin/zettel \
    proto/.build/a/b proto/.source-tree webapp/dist/index.html webapp/.vite-cache/c \
    lisp/core.elc emacs/.DS_Store scripts/__pycache__/a.pyc launcher/.build/x \
    src/daemon/bin/zettel src/webapp/dist/index.html notes.txt)"
run "$root"
want="$(printf '%s\n' ./notes.txt ./src ./src/daemon ./src/daemon/bin ./src/daemon/bin/zettel ./src/webapp ./src/webapp/dist ./src/webapp/dist/index.html)"
if [ "$RC" -eq 0 ] && [ "$(left "$root")" = "$want" ]; then
    pass "old build output and the emptied directories are deleted, and nothing else"
else
    fail "old build output and the emptied directories are deleted, and nothing else" "rc=$RC" "$OUT" "$(left "$root")"
fi

root="$(checkout linked src/webapp/node_modules/dep)"
mkdir -p "$root/webapp"
ln -s "$root/src/webapp/node_modules" "$root/webapp/node_modules"
run "$root"
if [ "$RC" -eq 0 ] && [ ! -e "$root/webapp" ] && [ -f "$root/src/webapp/node_modules/dep" ]; then
    pass "an old link is removed and what it points at is kept"
else
    fail "an old link is removed and what it points at is kept" "rc=$RC" "$OUT" "$(left "$root")"
fi

root="$(checkout unexpected daemon/bin/zettel "daemon/my notes.txt" doom/config.el)"
run "$root"
if [ "$RC" -eq 1 ] && [ -f "$root/daemon/my notes.txt" ] && [ -f "$root/doom/config.el" ] && [ ! -e "$root/daemon/bin" ] &&
    grep -qF 'daemon/my notes.txt' <<<"$OUT" && grep -qF 'doom/config.el' <<<"$OUT"; then
    pass "a file that is no build output is kept, listed, and fails the run"
else
    fail "a file that is no build output is kept, listed, and fails the run" "rc=$RC" "$OUT" "$(left "$root")"
fi

for old in daemon/bin/zettel agent-shim/claude/shim/dist/main.js webapp/dist; do
    root="$(checkout "installed-${old%%/*}" daemon/bin/zettel)"
    printf '{\n  "daemon": "%s"\n}\n' "$old" >"$root/.zettel/installed.json"
    run "$root"
    if [ "$RC" -eq 1 ] && [ -f "$root/daemon/bin/zettel" ] && grep -qF 'zettel deploy' <<<"$OUT"; then
        pass "nothing is deleted while $old is still installed"
    else
        fail "nothing is deleted while $old is still installed" "rc=$RC" "$OUT"
    fi
done

root="$(checkout deployed daemon/bin/zettel)"
printf '{\n  "daemon": "src/daemon/bin/zettel",\n  "webapp": "src/webapp/dist"\n}\n' >"$root/.zettel/installed.json"
run "$root"
if [ "$RC" -eq 0 ] && [ ! -e "$root/daemon" ]; then
    pass "a record of the new places lets the old ones go"
else
    fail "a record of the new places lets the old ones go" "rc=$RC" "$OUT"
fi

harness_finish
