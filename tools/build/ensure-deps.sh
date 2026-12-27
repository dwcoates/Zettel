#!/usr/bin/env bash
#
# ensure-deps.sh — make one npm package's node_modules satisfy its lockfile,
# NEVER by reinstalling through a shared dependency-store symlink.
#
# Usage: ensure-deps.sh [PACKAGE_DIR]   (default: the current directory)
#
# The webapp's and the shim's `ensure-deps` npm scripts call this (their
# `pre*` hooks run it before every test, typecheck and coverage run), and so
# does tree-sitter-tldr's test script: every package of NODE_STORE_PACKAGES
# (lib-node-store.sh) installs only through here.
#
# AN ABSENT node_modules IS LINKED INTO THE STORE (node_store_link), the same
# link build-frontend.sh's `deps` makes, so a fresh worktree -- every merge
# gate's -- installs nothing a store entry already holds. Before, it ran a
# private `npm ci`, and tree-sitter-cli's postinstall downloaded its binary
# from GitHub on every gate: a GitHub 504 failed gates, and a stalled download
# held the queue for 30+ minutes (2026-11-09).
#
# EVERY INSTALL IS BOUNDED (node_store_bounded), so a hung one fails loudly.
#
# WHY IT EXISTS. tools/build/build-frontend.sh links each checkout's node_modules into
# ONE shared store entry per lockfile hash ($ZETTEL_HOME/node-store), so
# every worktree with that lockfile shares one tree. The old script was
# `npm ls --depth=0 || npm ci`, and `npm ci` deletes node_modules before it
# installs -- THROUGH the symlink, so one worktree's failed `npm ls` emptied
# the store entry every other worktree was running on (2026-09-23: every
# worktree lost its webapp deps mid-suite, `vitest: not found`).
#
# SO A SYMLINK IS NEVER INSTALLED THROUGH. Deps that already resolve are left
# exactly as they are. When they do not and node_modules is a link into the
# store:
#
#   1. AN ENTRY OF ANOTHER LOCKFILE (this package's lockfile changed since it
#      was linked), whole or broken, has the LINK removed and replaced by one
#      to this lockfile's own entry, installed in the store when no checkout
#      has it yet. A private install here would cost every checkout its own
#      copy of one tree after each lockfile change (843 MB for the webapp and
#      the shim together, 2026-12-23).
#   2. THIS LOCKFILE'S ENTRY, BROKEN (it does not satisfy its own lockfile:
#      emptied, partial), is REPAIRED IN PLACE, keeping the link, through the
#      store's one repair path (lib-node-store.sh): under the entry's lock,
#      into a fresh tree, swapped in atomically. Every other worktree on that
#      entry is healed by the same repair.
#   3. Only when that repair FAILS, or this lockfile's entry is whole and does
#      not satisfy this package, is the LINK removed (the entry is not touched)
#      and a private node_modules installed here, loudly.
#
# ONE INSTALLER PER PACKAGE AT A TIME. Every caller that finds the deps
# unsatisfied takes the package's install lock (lib-node-store.sh's lock, on
# `<package>/node_modules`) and asks again under it, so concurrent callers --
# the several processes one suite's units run as -- never install into one
# node_modules side by side: the first installs, the rest find it satisfied.
# Two `npm ci` runs interleaving into one tree once left a test building
# against a half-extracted esbuild binary (2026-10-12).
set -euo pipefail

# shellcheck source=../lib/lib-node-store.sh
. "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/../lib/lib-node-store.sh"

dir="${1:-$PWD}"
cd "$dir"

if node_tree_complete "$PWD"; then
    # An entry installed before the store's trees were read-only is made so by
    # the first checkout that finds it whole.
    node_store_seal_linked "$PWD"
    exit 0
fi

node_store_lock "$PWD/node_modules"
trap 'node_store_unlock "$PWD/node_modules"' EXIT

# A LINK TO THIS LOCKFILE'S ENTRY HAS THE ENTRY REPAIRED BEFORE THE PACKAGE IS
# ASKED AGAIN. Asked first, the package could meet the broken tree just before
# another worktree's repair replaced it; the entry, whole by then, would read as
# one that does not satisfy this package, and the package would go private for
# good.
if entry="$(node_store_entry_of_link node_modules)" && own="$(node_store_entry_for "$PWD")" &&
        [ "$(basename "$entry")" = "$(basename "$own")" ] &&
        node_store_repair "$entry" "$PWD" && node_tree_complete "$PWD"; then
    printf 'ensure-deps: repaired the store entry %s in place, in this run or another; the link is kept.\n' "$entry" >&2
    exit 0
fi
if node_tree_complete "$PWD"; then
    exit 0
fi

# link_into_store — link the package's absent node_modules to its own
# lockfile's store entry, and end the script when that tree satisfies the
# package or no entry could be linked. Otherwise the package's manifest and
# lockfile disagree: the link is removed again and the caller goes private.
link_into_store() {
    if ! node_store_link "$PWD"; then
        printf 'ensure-deps: %s/node_modules could not be linked into the shared store.\n' "$PWD" >&2
        exit 1
    fi
    if node_tree_complete "$PWD"; then
        exit 0
    fi
    printf 'ensure-deps: the store entry of this lockfile does not satisfy %s.\n' "$PWD" >&2
    drop_link
}

# drop_link — remove the package's LINK, never the entry it names: the path
# has no trailing slash.
drop_link() {
    printf 'ensure-deps: removing the LINK only and installing a private node_modules here; the store entry is left untouched.\n' >&2
    rm node_modules
}

if [ -L node_modules ]; then
    target="$(readlink node_modules)"
    printf 'ensure-deps: %s/node_modules is a link into the shared store (%s), and that tree does not satisfy this package.\n' "$PWD" "$target" >&2
    if ! entry="$(node_store_entry_of_link node_modules)"; then
        printf 'ensure-deps: the link does not name an entry of the store at %s, so it is not repaired.\n' "$(node_store_root)" >&2
        drop_link
    elif own="$(node_store_entry_for "$PWD")" && [ "$(basename "$own")" != "$(basename "$entry")" ]; then
        printf "ensure-deps: the store entry %s is another lockfile's; linking this one's, %s, in its place.\n" "$entry" "$own" >&2
        rm node_modules
        link_into_store
    elif node_store_entry_healthy "$entry"; then
        printf 'ensure-deps: the store entry %s satisfies its own lockfile but not this package.\n' "$entry" >&2
        drop_link
    elif node_store_repair "$entry" "$PWD"; then
        if node_tree_complete "$PWD"; then
            printf 'ensure-deps: repaired the store entry %s in place; the link is kept.\n' "$entry" >&2
            exit 0
        fi
        printf 'ensure-deps: the repaired store entry %s still does not satisfy this package.\n' "$entry" >&2
        drop_link
    else
        printf 'ensure-deps: REPAIRING the store entry %s FAILED; falling back to a private install.\n' "$entry" >&2
        drop_link
    fi
elif [ ! -e node_modules ]; then
    link_into_store
fi

node_store_drop_vitest_cache "$PWD"
node_store_bounded "npm ci of $PWD" npm ci --no-audit --no-fund
