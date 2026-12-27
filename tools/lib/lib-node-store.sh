#!/usr/bin/env bash

# shellcheck shell=bash
# shellcheck disable=SC2250,SC2292,SC2312,SC2310
# Opt-in (`-o all`) style checks, declined for the same reasons spelled out at
# the top of build-frontend.sh.
#
# lib-node-store.sh — the shared node-dependency store's ONE repair path,
# sourced by build-frontend.sh (link_node_modules) and ensure-deps.sh. Sourced,
# never executed.
#
# THE STORE. $ZETTEL_NODE_STORE (default $ZETTEL_HOME/node-store)
# holds one ENTRY per package and lockfile hash, `<name>-<key>/`, carrying that
# package's manifests and a node_modules every checkout with that lockfile links
# to (`<checkout>/node_modules -> <entry>/node_modules`).
#
# WHY A REPAIR PATH. An entry used to be installed only when
# `<entry>/node_modules` was ABSENT. On 2026-09-23 a worktree's `npm ci` emptied
# the webapp entry THROUGH its link, the entry still existed, and so every
# checkout kept linking an empty tree and nothing ever refilled it. An entry is
# therefore judged by whether it SATISFIES ITS OWN LOCKFILE (node_tree_complete),
# never by whether a directory exists.
#
# HOW A REPAIR IS SAFE.
#   - EXCLUSIVE PER ENTRY. The directory `<store>/.<entry>.lock` is the lock,
#     renamed into place with its holder's pid in it (flock(1) does not exist on
#     macOS). The store's gc takes it too, before it removes anything of ENTRY.
#     A second repairer WAITS for it, then re-checks: the entry the first one
#     repaired is healthy, and the second skips. A lock whose pid is dead is
#     broken, loudly. The wait is bounded
#     ($ZETTEL_NODE_STORE_REPAIR_WAIT_SECS, default 900) and a timeout
#     fails the repair rather than installing beside a live holder.
#   - NEVER A HALF TREE. The install runs in a fresh tree beside the live one,
#     `<entry>/.trees/<id>/`, and `<entry>/node_modules` becomes a symlink to
#     it by rename(2), which replaces a symlink atomically: a concurrent reader
#     of the link sees the old tree or the new one, never a partial install.
#     The one non-atomic moment is retiring a LEGACY entry whose node_modules
#     is still a real directory, and that only ever happens to a tree already
#     judged broken.
#   - A REPLACED TREE IS KEPT FOR A DAY (NODE_STORE_RETIRED_MINS). A process that
#     started on it goes on importing from its real path, and a tree judged
#     broken may still be usable (only its record was wrong on 2026-12-23, with
#     21 worktrees linked to it). The entry's next repair and the store's gc
#     remove it after that; the tree the entry's link names is never removed.
#   - NOTHING RUNS `npm ci` THROUGH A SYMLINK. The install's cwd is the fresh
#     tree, whose node_modules does not exist yet.
#   - The trees live INSIDE the entry, so the store's gc removes them with it.
#
# A FINISHED TREE IS READ-ONLY (node_store_seal). Every directory and file of it
# loses its write permission, node_modules itself and its .package-lock.json
# included, so an npm command run through a checkout's link fails instead of
# changing what every other checkout runs on. On 2026-12-23 `npm install
# --package-lock-only` rewrote a shared .package-lock.json that way, and every
# gate then reran the webapp and e2e tests. Only NODE_STORE_WRITABLE_DIRS stay
# writable. Whatever removes a tree goes through node_store_remove, which gives
# the permission back first. A private install is never sealed.
#
# Every repair line goes to stderr with the `[node-store]` prefix, and a repair
# is always announced, with why: it means a tree other checkouts were running on
# was broken.

# shellcheck source=lib-home.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib-home.sh"
# shellcheck source=lib-bounded.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib-bounded.sh"

# NODE_STORE_PACKAGES — every npm package of the module, relative to the module
# root. THE ONE LIST: each one's node_modules is a link into the store
# (node_store_link), build-frontend.sh's `deps` target links them all, and the
# store's gc protects each one's entries. Its test entry installs only through
# tools/build/ensure-deps.sh (test-build-frontend.sh holds every package to both).
# shellcheck disable=SC2034 # read by the scripts that source this library
NODE_STORE_PACKAGES=(src/shim/claude src/webapp src/tree-sitter-tldr)

# NODE_STORE_RETIRED_PACKAGES — TEMPORARY, for the source reorganization: where
# the shim and the webapp stood before src/. A checkout keeps the untracked
# node_modules link it had there, a shim already running reads its dependencies
# through it, and a branch from before the move still has its package there, so
# the store's gc protects what they name. Nothing installs or links here.
# shellcheck disable=SC2034 # read by the scripts that source this library
NODE_STORE_RETIRED_PACKAGES=(agent-shim/claude/shim webapp)

# NODE_STORE_INSTALL_SECS — the bound on one npm install of a package
# (node_store_bounded). The slowest healthy install measured is
# tree-sitter-tldr's `npm ci`, 17s under merge-gate load with its
# tree-sitter-cli postinstall downloading its binary from GitHub (gate logs of
# 2026-11-10); on an idle host the three packages install in 1.5s, 3.8s and
# 5.2s (2026-11-14). 50s is three times the slowest. An install past it hung,
# as tree-sitter-cli's postinstall did for 30+ minutes on 2026-11-09 (a bare
# https.get with no timeout) and held the merge queue with it.
NODE_STORE_INSTALL_SECS="${ZETTEL_NODE_INSTALL_SECS:-50}"

# NODE_STORE_WRITABLE_DIRS — the directories of a sealed tree's node_modules
# that stay writable, because a tool keeps its own files there. THE ONE LIST,
# read from the installed tools on 2026-12-24:
#   .cache         jiti's compiled configs (knip's too, under its --cache flag)
#   .vite          vite's default cache, and vitest's results in it
#   .vite-temp     vite bundles a config here before importing it
#   .vitest-cache  vitest's default module cache; no config here uses it any
#                  more, but a branch from before 2026-12-24 still does
# A name added here reaches only the trees locked after it.
# eslint, typescript, esbuild and tree-sitter write nothing here, nor
# do `npm ls` and `npm run`. vitest writes .vitest only when it cannot write the
# user's own data directory, which has never happened to a tree of the store.
NODE_STORE_WRITABLE_DIRS=(.cache .vite .vite-temp .vitest-cache)

# NODE_STORE_VITEST_CACHE — where a package's vitest keeps its transformed
# modules, relative to the package (each vite-cache.ts's vitestModuleCacheDir;
# test-build-frontend.sh holds them to one path).
NODE_STORE_VITEST_CACHE=.vite-cache/vitest-modules

# NODE_STORE_RETIRED_MINS — how long a tree a repair replaced is kept, in
# minutes: a day, far past the longest test run or build that may have started
# on it.
NODE_STORE_RETIRED_MINS=1440

# THE load_ FUNCTIONS ANSWER IN A VARIABLE, so a caller asks without a process:
# a sweep asks for the entry of every package of every worktree. Each leaves its
# variable empty and fails when it has no answer.

# load_node_store_root — leave the store's root directory in NODE_STORE_ROOT.
NODE_STORE_ROOT=""
load_node_store_root() {
    NODE_STORE_ROOT="${ZETTEL_NODE_STORE:-}"
    [ -z "$NODE_STORE_ROOT" ] || return 0
    load_home || return
    NODE_STORE_ROOT="$ZETTEL_FACT_HOME/node-store"
}

# node_store_root — echo the store's root directory.
node_store_root() {
    load_node_store_root || return
    printf '%s\n' "$NODE_STORE_ROOT"
}

# load_node_store_key DIR — leave in NODE_STORE_KEY a short content hash of DIR's
# dependency manifest, so a lockfile (or, absent one, package.json) change keys a
# different entry. Fails when DIR has neither.
NODE_STORE_KEY=""
load_node_store_key() {
    local manifest="$1/package-lock.json"
    NODE_STORE_KEY=""
    [ -f "$manifest" ] || manifest="$1/package.json"
    [ -f "$manifest" ] || return 1
    load_sha256 < "$manifest" || return
    NODE_STORE_KEY="${ZETTEL_SHA256:0:16}"
}

# node_store_say MESSAGE... — one loud repair line on stderr.
node_store_say() {
    printf '[node-store] %s\n' "$*" >&2
}

# load_node_store_name DIR — leave in NODE_STORE_NAME the name a package's store
# entries carry: its directory's own name (`webapp`, `tree-sitter-tldr`), except
# that the Claude shim at shim/claude is `shim`, the name its entries have had
# since before it moved there.
NODE_STORE_NAME=""
load_node_store_name() {
    case "$1" in
        */shim/claude | shim/claude) NODE_STORE_NAME=shim ;;
        *) NODE_STORE_NAME="${1##*/}" ;;
    esac
}

# node_store_name DIR — echo the name a package's store entries carry.
node_store_name() {
    load_node_store_name "$1"
    printf '%s\n' "$NODE_STORE_NAME"
}

# load_node_store_entry DIR — leave in NODE_STORE_ENTRY the store entry DIR's
# current manifests key. DIR ends in the package's own name, never in a slash.
NODE_STORE_ENTRY=""
load_node_store_entry() {
    NODE_STORE_ENTRY=""
    load_node_store_key "$1" || return 1
    load_node_store_root || return 1
    load_node_store_name "$1"
    NODE_STORE_ENTRY="$NODE_STORE_ROOT/$NODE_STORE_NAME-$NODE_STORE_KEY"
}

# node_store_entry_for DIR — echo the store entry DIR's current manifests key.
node_store_entry_for() {
    load_node_store_entry "$1" || return 1
    printf '%s\n' "$NODE_STORE_ENTRY"
}

# node_store_bounded LABEL COMMAND... — run COMMAND, killing it and every
# process under it once it has run NODE_STORE_INSTALL_SECS (bounded,
# lib-bounded.sh). A bound that fires answers 124 and says so, naming LABEL,
# the bound and the measured time.
node_store_bounded() {
    local label="$1" rc=0
    shift
    bounded "$NODE_STORE_INSTALL_SECS" "$@" || rc=$?
    if [ "$rc" -eq 124 ]; then
        node_store_say "$label ran past its ${NODE_STORE_INSTALL_SECS}s bound (the slowest healthy install takes 17s, measured 2026-11-10) and was killed"
    fi
    return "$rc"
}

# node_store_link DIR — point DIR/node_modules at the store entry DIR's
# manifests key, making sure that entry SATISFIES ITS LOCKFILE: installed once,
# for every checkout, when it is not there yet, and repaired in place under the
# entry's lock when it is broken.
#
#   - A real directory, or a link to anywhere but the store, is a deliberate
#     local install and is left exactly as it is.
#   - A link to that entry is kept.
#   - A link to ANOTHER lockfile's entry (DIR's lockfile changed since it was
#     linked) is replaced, atomically, once the new entry is whole. Kept, it
#     would run and build DIR on the old packages. The old entry is not
#     changed, only touched, so gc leaves it for its grace window to whatever
#     still runs on it.
#   - An absent or dangling link is made.
#
# A DIR given another tree loses its vitest cache first
# (node_store_drop_vitest_cache).
#
# Fails, loudly, leaving DIR/node_modules as it was, when the entry could not
# be installed or repaired: a checkout linked to a tree that does not satisfy
# its lockfile would run against missing dependencies.
node_store_link() {
    local dir="$1" entry linked=""
    if [ -d "$dir/node_modules" ] && ! linked="$(node_store_entry_of_link "$dir/node_modules")"; then
        return 0
    fi
    if ! load_node_store_entry "$dir"; then
        node_store_say "$dir has no package.json to key a store entry by"
        return 1
    fi
    entry="$NODE_STORE_ENTRY"
    if [ -n "$linked" ] && [ "${linked##*/}" = "${entry##*/}" ]; then
        if ! node_store_repair "$linked" "$dir"; then
            node_store_say "the store entry $linked that $dir links could not be repaired or made read-only"
            return 1
        fi
        return 0
    fi
    if [ -n "$linked" ]; then
        node_store_say "$dir links $linked, which is another lockfile's; linking this one's, $entry, in its place"
    fi
    if ! node_store_repair "$entry" "$dir"; then
        node_store_say "the store entry $entry could not be installed for $dir"
        return 1
    fi
    # -c: an entry gone meanwhile is not made again, as a file.
    if [ -n "$linked" ] && ! touch -c "$linked"; then
        node_store_say "could not touch $linked, which $dir is leaving"
        return 1
    fi
    node_store_drop_vitest_cache "$dir" || return 1
    if ! node_store_point_link "$dir/node_modules" "$entry/node_modules"; then
        node_store_say "could not link $dir/node_modules to $entry/node_modules"
        return 1
    fi
    node_store_say "$dir/node_modules -> $entry/node_modules"
}

# node_store_drop_vitest_cache DIR — remove the modules DIR's vitest transformed
# on the dependencies DIR is leaving, and what a removal cut short left of any.
#
# WHOEVER CHANGES A PACKAGE'S DEPENDENCIES CLEARS THIS, inside the bound of the
# install. Left there, the first vitest to start finds that the lockfile changed
# and removes the cache itself before anything else, whatever that vitest was
# started for. A cache holds some 7,000 files, which take 10-12s to remove
# (2026-12-26): a merge gate's file listing, which answers in 0.4s and is bound
# at 4.5s, was killed doing it.
#
# The cache is moved aside first, so a vitest that starts meanwhile finds none.
node_store_drop_vitest_cache() {
    local cache="$1/$NODE_STORE_VITEST_CACHE"
    if [ -d "$cache" ] && ! mv "$cache" "$cache.tmp-relinked-$$"; then
        node_store_say "could not move $cache aside, which was made on the dependencies $1 is leaving"
        return 1
    fi
    if ! rm -rf "$cache".tmp-*; then
        node_store_say "could not remove $cache.tmp-*, a vitest cache made on dependencies $1 has left"
        return 1
    fi
}

# node_store_point_link LINK TARGET — make LINK a symlink to TARGET, replacing a
# LINK that is one atomically: a reader sees the old target or the new one.
node_store_point_link() {
    local swap
    swap="$(dirname "$1")/.node_modules.swap.$$"
    if ! ln -sfn "$2" "$swap" || ! node_store_rename_over "$swap" "$1"; then
        rm -f "$swap"
        return 1
    fi
}

# node_tree_record_mismatch DIR — succeed, printing nothing, when DIR's
# node_modules was installed FROM DIR's package-lock.json. npm writes what it
# installed to node_modules/.package-lock.json, and the two must agree package
# by package: every installed one is in the lock at the same version, integrity
# and resolved URL, and every one in the lock is installed unless the lock marks
# it optional (npm skips another platform's binaries). Otherwise print the first
# package that differs and fail; a file that cannot be read or parsed fails too.
# A DIR with no package-lock.json has nothing to compare and succeeds.
#
# THE TEST RUNNER HOLDS A RUN TO THE SAME RULE before it records a pass
# (NodeModulesMismatch, tools/test/runner/internal/reuse/npm.go). Both run every case of
# tools/test/runner/internal/reuse/testdata/npm-records.json, so neither changes alone.
node_tree_record_mismatch() {
    local dir="$1"
    [ -f "$dir/package-lock.json" ] || return 0
    # shellcheck disable=SC2016 # the ${} are JavaScript's
    node -e '
        const fs = require("fs");
        const differs = (why) => { fs.writeSync(1, `${why}\n`); process.exit(1); };
        const isMap = (v) => typeof v === "object" && v !== null && !Array.isArray(v);
        const packagesOf = (file) => {
            let parsed;
            try {
                parsed = JSON.parse(fs.readFileSync(file, "utf8"));
            } catch (err) {
                differs(`${file} is not a readable npm lockfile: ${err.message}`);
            }
            const packages = isMap(parsed) ? (parsed.packages ?? {}) : null;
            if (!isMap(packages)) differs(`${file} is not an npm lockfile`);
            return packages;
        };
        const lock = packagesOf(process.argv[1]);
        const installed = packagesOf(process.argv[2]);
        const field = (pkg, name) => pkg[name] ?? "";
        for (const name of [...new Set([...Object.keys(lock), ...Object.keys(installed)])].sort()) {
            // The root entry is the package itself, which is not installed.
            if (name === "") continue;
            const want = lock[name];
            const got = installed[name];
            if (want === undefined) differs(`${name} is installed but not in package-lock.json`);
            if (got === undefined) {
                if (want.optional !== true) differs(`${name} is in package-lock.json but not installed`);
                continue;
            }
            if (["version", "integrity", "resolved"].some((f) => field(got, f) !== field(want, f))) {
                differs(`${name} is installed at ${field(got, "version")} but package-lock.json names ${field(want, "version")}`);
            }
        }
    ' "$dir/package-lock.json" "$dir/node_modules/.package-lock.json"
}

# node_tree_complete DIR — succeed when DIR's node_modules is a COMPLETE
# install that satisfies DIR's manifests. THE ONE JUDGMENT of a tree, for a
# package (ensure-deps.sh) and a store entry alike. Three things hold:
#
#   - `npm ls --depth=0` passes.
#   - The tree carries node_modules/.package-lock.json, which `npm ci` writes
#     last. A tree without it is one an install was cut short in, however much
#     `npm ls` accepts: on 2026-10-26 a killed `npm ci` left a worktree's webapp
#     tree that satisfied `npm ls` without it, and the test gate's reuse record,
#     which reads that file, failed every run.
#   - That file is an install of DIR's own package-lock.json
#     (node_tree_record_mismatch). On 2026-12-23 an `npm install
#     --package-lock-only` rewrote it through a checkout's link and left the
#     packages alone: `npm ls` passed, and every merge gate reran every webapp
#     and e2e test, since none could be recorded.
node_tree_complete() {
    local dir="$1"
    ( cd "$dir" && npm ls --depth=0 >/dev/null 2>&1 ) && [ -f "$dir/node_modules/.package-lock.json" ] &&
        node_tree_record_mismatch "$dir" >/dev/null
}

# node_tree_problem DIR — print why DIR's tree is not complete
# (node_tree_complete), for the line that says so.
node_tree_problem() {
    local why
    if ! why="$(node_tree_record_mismatch "$1")"; then
        printf 'its record of its packages is not its lockfile'"'"'s: %s\n' "${why:-the two could not be compared}"
    elif ! why="$(cd "$1" && npm ls --depth=0 2>&1)"; then
        printf 'npm ls refuses it: %s\n' "$why"
    else
        printf 'it has no package.json, or no node_modules/.package-lock.json\n'
    fi
}

# node_store_entry_healthy ENTRY — succeed when ENTRY's node_modules is a
# complete install of ENTRY's own manifests (node_tree_complete). An entry
# with no package.json or no node_modules is not healthy: there is nothing to
# satisfy, or nothing satisfying it.
node_store_entry_healthy() {
    local entry="$1"
    [ -f "$entry/package.json" ] && [ -d "$entry/node_modules" ] || return 1
    node_tree_complete "$entry"
}

# node_store_entry_of_link LINK — echo the store entry LINK points into, or
# fail when LINK is not a symlink to `<store>/<entry>/node_modules`. Only an
# entry that is a direct child of the store root is ever repaired: a link
# pointing anywhere else is somebody's deliberate choice.
node_store_entry_of_link() {
    local link="$1" target entry parent root
    [ -L "$link" ] || return 1
    target="$(readlink "$link")" || return 1
    [ "$(basename "$target")" = node_modules ] || return 1
    entry="$(dirname "$target")"
    load_node_store_root || return 1
    parent="$(cd -P "$(dirname "$entry")" 2>/dev/null && pwd)" || return 1
    root="$(cd -P "$NODE_STORE_ROOT" 2>/dev/null && pwd)" || return 1
    [ "$parent" = "$root" ] || return 1
    printf '%s\n' "$entry"
}

# node_store_manifest_source ENTRY CANDIDATE — echo the directory whose
# manifests ENTRY is installed from: CANDIDATE when its manifest keys to
# ENTRY's own name (the checkout asking IS on this lockfile), otherwise the
# copies ENTRY keeps of its own. Fails when neither is available, because
# installing an entry from a lockfile it is not keyed by would corrupt it for
# every checkout that is.
node_store_manifest_source() {
    local entry="$1" candidate="$2" key
    key="${entry##*-}"
    if [ -n "$candidate" ] && load_node_store_key "$candidate" 2>/dev/null && [ "$NODE_STORE_KEY" = "$key" ]; then
        printf '%s\n' "$candidate"
        return 0
    fi
    if [ -f "$entry/package.json" ]; then
        printf '%s\n' "$entry"
        return 0
    fi
    return 1
}

# node_store_rename_over SRC DST — rename SRC onto DST, replacing a DST that is
# a symlink as the link itself (rename(2), atomic) rather than moving SRC into
# the directory it names.
node_store_rename_over() {
    if [ "$(uname)" = Darwin ]; then
        mv -h -f "$1" "$2"
    else
        mv -T -f "$1" "$2"
    fi
}

# node_store_lock_path ENTRY — ENTRY's repair lock.
node_store_lock_path() {
    printf '%s/.%s.lock\n' "$(dirname "$1")" "$(basename "$1")"
}

# node_store_lock_holder LOCK — print the pid LOCK names, or nothing. An older
# version of this script keeps it in a file `pid` instead.
node_store_lock_holder() {
    local marker
    for marker in "$1"/holder.*; do
        [ -e "$marker" ] || continue
        printf '%s\n' "${marker##*.}"
        return 0
    done
    [ ! -f "$1/pid" ] || cat "$1/pid" 2>/dev/null || true
}

# node_store_try_lock ENTRY — take ENTRY's repair lock if nobody holds it,
# breaking a dead holder's. Answers 1 when a live process holds it, and 2,
# loudly, when the lock cannot be made for any other reason.
#
# THE LOCK IS A DIRECTORY HOLDING ONE FILE NAMED BY ITS HOLDER'S PID, made
# beside its place and renamed into it. rename(2) replaces no directory that
# holds anything, so only one process gets it, and it never stands without its
# holder's name. Breaking it removes the dead holder's file alone, so whoever
# took it meanwhile keeps it. A lock with no name in it, which an older version
# of this script killed half way leaves, is replaced.
node_store_try_lock() {
    local lock mine holder refusal rc=0
    lock="$(node_store_lock_path "$1")"
    mine="$lock.$$"
    holder="$(node_store_lock_holder "$lock")"
    if [ -n "$holder" ]; then
        kill -0 "$holder" 2>/dev/null && return 1
        node_store_say "breaking $lock: its holder (pid $holder) is gone"
        rm -f "$lock/holder.$holder" "$lock/pid"
    fi
    if ! refusal="$( { mkdir -p "$mine" && : > "$mine/holder.$$"; } 2>&1 )"; then
        node_store_say "could not take the repair lock $lock: $refusal"
        return 2
    fi
    refusal="$(perl -MErrno=ENOTEMPTY,EEXIST -e '
        rename($ARGV[0], $ARGV[1]) and exit 0;
        exit 1 if $! == ENOTEMPTY || $! == EEXIST;
        print "$!";
        exit 2;
    ' "$mine" "$lock")" || rc=$?
    [ "$rc" -eq 0 ] || rm -rf "$mine"
    [ "$rc" -le 1 ] || node_store_say "could not take the repair lock $lock: $refusal"
    return "$rc"
}

# node_store_lock ENTRY — take ENTRY's repair lock, waiting for a live holder.
# Fails, loudly, when the wait times out, and at once when the lock cannot be
# made for any reason but a holder having it: a directory this process may not
# write never becomes writable by waiting.
node_store_lock() {
    local entry="$1" lock holder rc waited=0 announced=0
    local limit="${ZETTEL_NODE_STORE_REPAIR_WAIT_SECS:-900}"
    lock="$(node_store_lock_path "$entry")"
    mkdir -p "$(dirname "$entry")"
    while rc=0; node_store_try_lock "$entry" || rc=$?; [ "$rc" -ne 0 ]; do
        [ "$rc" -eq 1 ] || return 1
        holder="$(node_store_lock_holder "$lock")"
        if [ "$announced" -eq 0 ]; then
            node_store_say "waiting for the repair of $entry that pid ${holder:-unknown} holds ($lock)"
            announced=1
        fi
        if [ "$waited" -ge "$((limit * 5))" ]; then
            node_store_say "gave up waiting ${limit}s for the repair lock $lock (held by pid ${holder:-unknown})"
            return 1
        fi
        sleep 0.2
        waited=$((waited + 1))
    done
}

# node_store_unlock ENTRY — release ENTRY's repair lock, which this process
# holds. It is renamed away whole, so it is never seen empty, as an abandoned
# one is.
node_store_unlock() {
    local lock
    lock="$(node_store_lock_path "$1")"
    mv "$lock" "$lock.$$" && rm -rf "$lock.$$"
}

# node_store_sealed MODULES — succeed when the tree at MODULES (a node_modules)
# is sealed. Its .package-lock.json is the last file node_store_seal takes the
# permission from, so that one file answers for the whole tree.
node_store_sealed() {
    [ -f "$1/.package-lock.json" ] && [ -z "$(find "$1/.package-lock.json" -maxdepth 0 -perm -u+w)" ]
}

# node_store_seal MODULES — take write permission off the tree at MODULES (a
# node_modules), but for NODE_STORE_WRITABLE_DIRS, which are made first.
#
# SAFE WHILE TESTS RUN FROM THE TREE: reading and running need no write
# permission, and what a tool does write is in a directory never touched here.
# A seal cut short leaves .package-lock.json writable, so the next one finishes
# it.
node_store_seal() {
    local name keep=()
    for name in "${NODE_STORE_WRITABLE_DIRS[@]}"; do
        # Never `mkdir -p`: a tree that is gone must not come back empty.
        [ -d "$1/$name" ] || mkdir "$1/$name" || [ -d "$1/$name" ] || return 1
        keep+=(-path "./$name" -prune -o)
    done
    ( cd "$1" &&
        find . "${keep[@]}" -path ./.package-lock.json -o ! -type l -perm -u+w -exec chmod a-w {} + &&
        chmod a-w .package-lock.json )
}

# node_store_remove PATH — remove a tree or an entry of the store, sealed or
# not. THE ONE WAY to remove either: `rm` cannot empty a directory it may not
# write. The records get the permission back first, so a removal cut short
# leaves a tree that reads as not sealed, and the next check seals it again.
node_store_remove() {
    [ -e "$1" ] || [ -L "$1" ] || return 0
    find "$1" -name .package-lock.json ! -perm -u+w -exec chmod u+w {} + &&
        find "$1" -type d ! -perm -u+w -exec chmod u+w {} + &&
        rm -rf "$1"
}

# node_store_seal_healthy ENTRY — seal ENTRY, a healthy entry, when it was
# installed before trees were sealed. It holds ENTRY's repair lock, so no repair
# or removal meets a tree half sealed.
node_store_seal_healthy() {
    local entry="$1" rc=0
    node_store_sealed "$entry/node_modules" && return 0
    node_store_lock "$entry" || return 1
    if ! node_store_sealed "$entry/node_modules"; then
        node_store_say "making $entry read-only: it was installed before the store's trees were"
        node_store_seal "$entry/node_modules" || rc=1
    fi
    node_store_unlock "$entry"
    [ "$rc" -eq 0 ] || node_store_say "could not make $entry read-only"
    return "$rc"
}

# node_store_seal_linked DIR — node_store_seal_healthy for the entry DIR's
# complete node_modules links. A private install, or a link to anywhere but an
# entry of the store, is left as it is.
node_store_seal_linked() {
    local entry
    entry="$(node_store_entry_of_link "$1/node_modules")" || return 0
    node_store_seal_healthy "$entry"
}

# node_store_install_tree ENTRY SOURCE — install SOURCE's manifests into a fresh
# tree under ENTRY, seal it, and swap ENTRY/node_modules onto it. The caller
# holds the lock. Every step is checked explicitly, because a caller testing
# this in an `if` has `set -e` suspended: a failure before the swap removes the
# fresh tree and leaves the live node_modules untouched. The tree it replaces is
# RETIRED, not removed (node_store_retired_trees).
node_store_install_tree() {
    local entry="$1" source="$2" id tree live="" old=""
    id="$(date +%Y%m%d%H%M%S)-$$"
    tree="$entry/.trees/$id"
    mkdir -p "$tree" || return 1
    if ! node_store_copy_manifests "$source" "$tree" ||
            { [ "$source" != "$entry" ] && ! node_store_copy_manifests "$source" "$entry"; }; then
        node_store_say "could not copy $source's manifests into $entry"
        node_store_remove "$tree"
        return 1
    fi
    local verb=install
    [ -f "$tree/package-lock.json" ] && verb=ci
    if ! ( cd "$tree" && node_store_bounded "npm $verb of $entry" npm "$verb" --no-audit --no-fund >&2 ); then
        node_store_remove "$tree"
        return 1
    fi
    # JUDGED BEFORE THE SWAP: the tree it would replace may still be usable, and
    # is not given up for one that is no better.
    if ! node_tree_complete "$tree"; then
        node_store_say "the fresh install for $entry does not satisfy its lockfile: $(node_tree_problem "$tree")"
        node_store_remove "$tree"
        return 1
    fi
    # Sealed before the swap, so no checkout ever links a tree it could write.
    if ! node_store_seal "$tree/node_modules"; then
        node_store_say "could not make the fresh tree $tree read-only"
        node_store_remove "$tree"
        return 1
    fi

    if [ -L "$entry/node_modules" ]; then
        live="$(dirname "$entry/$(readlink "$entry/node_modules")")"
    elif [ -e "$entry/node_modules" ]; then
        live="$entry/node_modules"
        old="$entry/.trees/retired-$id"
    fi
    # TOUCHED BEFORE THE SWAP, while the link still protects it, so no sweep ever
    # meets it unlinked and old.
    if [ -d "$live" ] && ! touch "$live"; then
        node_store_say "could not mark $live as retired now"
        node_store_remove "$tree"
        return 1
    fi
    # A LEGACY real directory cannot be replaced by rename; it is moved aside
    # first, writable, since moving a directory rewrites its `..`.
    if [ -n "$old" ] && { ! chmod u+w "$live" || ! mv "$live" "$old"; }; then
        node_store_say "could not move the broken $entry/node_modules aside"
        node_store_remove "$tree"
        return 1
    fi
    if ! node_store_point_link "$entry/node_modules" ".trees/$id/node_modules"; then
        node_store_say "could not swap $entry/node_modules onto the fresh tree"
        node_store_remove "$tree"
        return 1
    fi
    node_store_remove_retired "$entry"
}

# node_store_retired_trees ENTRY — print each tree of ENTRY that its link does
# not name and that was retired (or left behind by a killed install) more than
# NODE_STORE_RETIRED_MINS ago: the ones that may be removed.
#
# THE LINK IS READ BEFORE THE AGES. A repair touches the tree it replaces and
# then moves the link, so a tree this link no longer names is already young.
node_store_retired_trees() {
    local entry="$1" live=""
    [ -d "$entry/.trees" ] || return 0
    if [ -L "$entry/node_modules" ]; then
        live="$(basename "$(dirname "$(readlink "$entry/node_modules")")")"
    fi
    find "$entry/.trees" -mindepth 1 -maxdepth 1 ! -name "$live" -mmin +"$NODE_STORE_RETIRED_MINS"
}

# node_store_remove_retired ENTRY — remove ENTRY's trees that may be. One that
# cannot be removed is said and left: it is unused, and a later repair or sweep
# meets it again.
node_store_remove_retired() {
    local tree
    while IFS= read -r tree; do
        if node_store_remove "$tree"; then
            node_store_say "removed $tree, retired more than a day ago"
        else
            node_store_say "the retired tree $tree could not be removed"
        fi
    done < <(node_store_retired_trees "$1")
}

# node_store_copy_manifests FROM TO — copy FROM's package.json and, when it has
# one, its package-lock.json into TO.
node_store_copy_manifests() {
    cp "$1/package.json" "$2/package.json" || return 1
    [ -f "$1/package-lock.json" ] || return 0
    cp "$1/package-lock.json" "$2/package-lock.json"
}

# node_store_repair ENTRY [CANDIDATE] — make ENTRY satisfy its lockfile,
# installing it when absent and repairing it in place when broken. A healthy
# entry is left as it is, sealed if it was not yet. CANDIDATE is the checkout
# asking, whose manifests are used when they key to ENTRY. Succeeds only with
# ENTRY healthy and sealed.
node_store_repair() {
    local entry="$1" candidate="${2:-}" source absent=0
    if node_store_entry_healthy "$entry"; then
        node_store_seal_healthy "$entry"
        return
    fi
    [ -d "$entry/node_modules" ] || [ -L "$entry/node_modules" ] || absent=1

    node_store_lock "$entry" || return 1
    # THE RE-CHECK UNDER THE LOCK. A repairer that waited finds the entry the
    # holder just repaired, and must not install it a second time.
    if node_store_entry_healthy "$entry"; then
        node_store_say "$entry was repaired concurrently; skipping"
        node_store_unlock "$entry"
        node_store_seal_healthy "$entry"
        return
    fi
    if ! source="$(node_store_manifest_source "$entry" "$candidate")"; then
        node_store_say "cannot repair $entry: it keeps no manifests and ${candidate:-no checkout} is not on its lockfile"
        node_store_unlock "$entry"
        return 1
    fi
    if [ "$absent" -eq 1 ]; then
        node_store_say "populating $entry from $source"
    else
        node_store_say "REPAIRING $entry: it exists but is no complete install of its lockfile; reinstalling from $source into a fresh tree"
        node_store_say "why $entry is repaired: $(node_tree_problem "$entry")"
    fi
    if ! node_store_install_tree "$entry" "$source"; then
        node_store_say "the install for $entry FAILED; the entry is left as it was"
        node_store_unlock "$entry"
        return 1
    fi
    if ! node_store_entry_healthy "$entry"; then
        node_store_say "$entry still does not satisfy its lockfile after reinstalling"
        node_store_unlock "$entry"
        return 1
    fi
    [ "$absent" -eq 1 ] || node_store_say "repaired $entry"
    node_store_unlock "$entry"
    return 0
}
