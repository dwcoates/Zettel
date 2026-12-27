#!/usr/bin/env bash
# Delete the old directories an updated checkout is left with after Zettel's
# directories moved (docs/user/USER-GUIDE.md, "Updating an install from before
# Zettel's directories moved"). git moves only what it tracks, so the build
# output a checkout held in a moved directory stays at the old place.
#
# It deletes the build output named below, then each old directory that is left
# empty. Anything else it finds is kept, listed, and fails the run. It refuses
# while the installed artifacts are still recorded at an old place, since the
# running Zettel reads them there.
#
#   bash tools/install/remove-old-directories.sh

set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd -P)"
cd "$ROOT"

# The top-level directories the moves emptied.
OLD_DIRECTORIES=(
    agent-shim daemon doom e2e emacs hooks images launcher learn lisp metrics
    proto scripts testdata testrun testservice tree-sitter-tldr webapp wifi-helper
)

# The build output those directories could hold.
BUILD_OUTPUT=(
    agent-shim/claude/shim/.typecheck-cache
    agent-shim/claude/shim/.vite-cache
    agent-shim/claude/shim/coverage
    agent-shim/claude/shim/dist
    agent-shim/claude/shim/node_modules
    agent-shim/sockethold/sockethold
    agent-shim/vendor-holder/vendor-holder
    daemon/bin
    daemon/cmd/zettel/zettel
    daemon/fakeshim
    daemon/integration/fakeshim/fakeshim
    daemon/zettel
    launcher/.build
    lisp/testsupport/fakedaemon/fakedaemon
    proto/.build
    proto/.generators
    proto/.source-tree
    proto/node_modules
    tree-sitter-tldr/node_modules
    webapp/.lint-cache
    webapp/.typecheck-cache
    webapp/.vite-cache
    webapp/coverage
    webapp/dist
    webapp/node_modules
)

record="$ROOT/.zettel/installed.json"
if [ -f "$record" ] && grep -Eq '"(agent-shim|daemon|webapp)/' "$record"; then
    echo "remove-old-directories: $record still has Zettel installed in an old directory; run 'zettel deploy', then run this again. Nothing was deleted." >&2
    exit 1
fi

# rm of a link removes the link alone, never what it points at.
for path in "${BUILD_OUTPUT[@]}"; do
    rm -rf -- "$path"
done

kept=""
for dir in "${OLD_DIRECTORIES[@]}"; do
    [ -d "$dir" ] && [ ! -L "$dir" ] || continue
    # What a build, an editor or Finder leaves anywhere in a directory.
    find "$dir" \( -name '*.elc' -o -name .DS_Store -o -name '.node_modules.swap.*' \) \( -type f -o -type l \) -delete
    find "$dir" -depth -type d \( -name '.node_modules.lock' -o -name '.node_modules.lock.*' -o -name __pycache__ \) -exec rm -rf -- {} +
    find "$dir" -depth -type d -empty -delete
    [ -d "$dir" ] || continue
    kept="$kept$(find "$dir" ! -type d)
"
done

if [ -n "$kept" ]; then
    echo "remove-old-directories: these files are not Zettel's build output, so they were kept:" >&2
    printf '%s' "$kept" >&2
    exit 1
fi
echo "remove-old-directories: done"
