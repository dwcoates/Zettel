#!/usr/bin/env bash
#
# swift-store.sh — the host's one compiled copy of protoc-gen-swift, built from
# the swift-protobuf the launcher's package pins (src/launcher/Package.swift,
# Package.resolved). Compiling it is most of what generating the bindings costs
# a new worktree (37 CPU-seconds, measured 2026-12-23 in the merge gates).
#
#   swift-store.sh plugin        print the path of protoc-gen-swift, built first
#                                when the host has none for these inputs
#
# Only the path goes to stdout; everything else goes to stderr.
#
# THE STORE is $ZETTEL_HOME/swift-store (ZETTEL_SWIFT_STORE names another), one
# directory, `plugin-<key>/`, for each key. THE KEY holds everything an entry is
# built from: the two pin files, the Swift version, the SDK, and this script,
# which holds the configuration and the build's flags. So a changed input is
# another entry, never a changed one.
#
# A TEST RUN USES THE DEFAULT HOME'S STORE, whichever install runs it: the test
# runner hands no unit a ZETTEL_HOME. Two installs then share the store as two
# checkouts do, by a key that names every input.
#
# NO READER SEES PART OF AN ENTRY. A build runs in a scratch directory of its
# own, which no other build has ever used, and the finished entry reaches its
# name by one rename(2).
#
# TWO LOCKS, both flock(2), each held by the very processes it is for, so it is
# free the moment the last of them is gone and never before:
#   .build.lock   held by a build and the swift it runs: a host builds one entry
#                 at a time, and a call that waited for the same one finds it
#                 built. Scratch that stands while the lock is taken is a killed
#                 build's, and removed.
#   .store.lock   held for a moment. A use marks its entry (its time) under it
#                 shared; a publication renames under it alone, its own entry in
#                 and the old ones out.
#
# NOTHING GROWS WITHOUT END. The store grows only when an entry is published,
# and each publication removes every entry not used for SWIFT_STORE_KEEP_DAYS
# days. An entry in use was marked under the lock, so it is never one of those.
#
# SWIFT_BUILD_FLAGS is added to the build (the test suites' --disable-sandbox):
# it changes how SwiftPM runs, never what it builds, so no key holds it.

set -euo pipefail

SELF="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)/$(basename "${BASH_SOURCE[0]}")"
BIN="$(dirname "$SELF")"
LAUNCHER="${ZETTEL_SWIFT_STORE_PACKAGE:-$(dirname "$(dirname "$BIN")")/src/launcher}"
# shellcheck source=../lib/lib-bounded.sh
. "$BIN/../lib/lib-bounded.sh"

# A caller's own SDKROOT would build against an SDK the key does not name.
unset SDKROOT

SWIFT_STORE_KEEP_DAYS=5
# One build's bound, three times the slowest healthy one measured: 58.7s on a
# host at load 47 (2026-12-24). The slowest of 11 in the merge gates of the three
# days before took 34.4s.
SWIFT_STORE_BUILD_SECS="${ZETTEL_SWIFT_STORE_BUILD_SECS:-175}"
# A wait for the build lock: two builds ahead that run to their bound, or six
# of the slowest healthy ones.
SWIFT_STORE_WAIT_SECS="${ZETTEL_SWIFT_STORE_WAIT_SECS:-350}"
# A wait for the store lock, three times the longest it is held: a publication,
# 0.36s on a host at load 116 (2026-12-24).
SWIFT_STORE_MOMENT_SECS=1
# One question to the toolchain, three times the slowest measured: xcrun with
# nothing cached, 4.9s on a host at load 97 (2026-12-24).
SWIFT_STORE_PROBE_SECS="${ZETTEL_SWIFT_STORE_PROBE_SECS:-15}"
# What a lock that could not be taken answers, apart from any COMMAND's own.
NOT_LOCKED=75

say() { printf '[swift-store] %s\n' "$*" >&2; }
die() { say "$*"; exit 1; }

# store_root — the store's directory.
store_root() {
    local home
    if [ -n "${ZETTEL_SWIFT_STORE:-}" ]; then printf '%s\n' "$ZETTEL_SWIFT_STORE"; return; fi
    # shellcheck source=../lib/lib-home.sh
    . "$BIN/../lib/lib-home.sh"
    home="$(zettel_home)" || return
    printf '%s/swift-store\n' "$home"
}

# probe COMMAND... — what COMMAND answers. One that fails, hangs or answers
# nothing is a refusal, with all it said on stderr.
probe() {
    local out errors rc=0
    errors="$(mktemp "${TMPDIR:-/tmp}/zettel-swift-store.XXXXXX")" || return 1
    out="$(bounded "$SWIFT_STORE_PROBE_SECS" "$@" 2>"$errors")" || rc=$?
    if [ "$rc" -eq 0 ] && [ -n "$out" ]; then
        rm -f "$errors"
        printf '%s\n' "$out"
        return
    fi
    cat "$errors" >&2
    rm -f "$errors"
    case "$rc" in
        0) say "$* answered nothing" ;;
        124) say "$* ran past its ${SWIFT_STORE_PROBE_SECS}s bound (the slowest measured took 4.9s) and was killed" ;;
        *) say "$* failed ($rc)" ;;
    esac
    return 1
}

# sdk_id — the build of the SDK a build compiles against: macOS's alone, since
# elsewhere the toolchain's version is the whole of it. The test runner's keys
# hold the same answer (tools/test/runner/internal/reuse/toolchain.go), so no pass rests on
# an entry its key does not name.
sdk_id() {
    if [ "$(uname -s)" != Darwin ]; then echo "no sdk"; return; fi
    probe xcrun --sdk macosx --show-sdk-build-version
}

# built_from — every input of the entry, as text. A caller testing this has
# `set -e` suspended, so each step answers for itself.
built_from() {
    local file version sdk sum
    version="$(probe swift --version)" || return 1
    sdk="$(sdk_id)" || return 1
    printf 'swift %s\nsdk %s\n' "$version" "$sdk"
    for file in "$LAUNCHER/Package.swift" "$LAUNCHER/Package.resolved" "$SELF"; do
        sum="$(sha256_of "$file")" || { say "cannot read $file"; return 1; }
        printf '%s %s\n' "$(basename "$file")" "$sum"
    done
}

# sha256_of FILE — the hex SHA-256 of FILE.
sha256_of() {
    local sum
    sum="$({ shasum -a 256 2>/dev/null || sha256sum; } <"$1")" || return 1
    printf '%s\n' "${sum%% *}"
}

# key — the entry's key now.
key() {
    local from sum
    from="$(built_from)" || return 1
    sum="$({ shasum -a 256 2>/dev/null || sha256sum; } < <(printf '%s\n' "$from"))" || return 1
    printf '%s\n' "${sum:0:16}"
}

# locked MODE FILE SECS WHAT COMMAND... — COMMAND run holding FILE (MODE shared
# or exclusive), waited for at most SECS, a fraction allowed and 0 one try.
# Answers COMMAND's status, or NOT_LOCKED. The waiter becomes COMMAND, which
# inherits the open lock, as does everything COMMAND starts.
locked() {
    NOT_LOCKED="$NOT_LOCKED" perl -e '
        use strict; use Fcntl qw(:flock); use Time::HiRes qw(alarm);
        my ($mode, $file, $secs, $what, @command) = @ARGV;
        $^F = 255; # what is opened from here on is inherited through exec
        open(my $lock, ">>", $file) or do { print STDERR "[swift-store] cannot open the lock $file to $what: $!\n"; exit $ENV{NOT_LOCKED} };
        my $got = eval {
            local $SIG{ALRM} = sub { die "bound\n" };
            alarm $secs;
            # alarm(0) would set no bound at all.
            my $ok = flock($lock, ($mode eq "shared" ? LOCK_SH : LOCK_EX) | ($secs > 0 ? 0 : LOCK_NB));
            my $error = $secs > 0 ? "$!" : "bound";
            alarm 0;
            $ok or die "$error\n";
        };
        if (!$got) {
            chomp(my $why = $@);
            $why = "it was still held after its ${secs}s bound" if $why eq "bound";
            print STDERR "[swift-store] could not take $file to $what: $why\n";
            exit $ENV{NOT_LOCKED};
        }
        exec { $command[0] } @command or do { print STDERR "[swift-store] cannot run $command[0]: $!\n"; exit 127 };
    ' "$@"
}

# plugin — print the plugin's path, building its entry first when the store has
# none.
plugin() {
    local root key entry rc=0
    root="$(store_root)" || return 1
    key="$(key)" || return 1
    entry="$root/plugin-$key"
    mkdir -p "$root"
    use "$root" "$entry" || rc=$?
    if [ "$rc" -eq 1 ]; then
        rc=0
        locked exclusive "$root/.build.lock" "$SWIFT_STORE_WAIT_SECS" "build plugin-$key" \
            bash "$SELF" __build "$key" >&2 || return 1
        use "$root" "$entry" || rc=$?
        [ "$rc" -ne 1 ] || { say "$entry is not there after its build"; return 1; }
    fi
    # What refused the lock has said so.
    [ "$rc" -eq 0 ] || return 1
    [ -f "$entry/protoc-gen-swift" ] || { say "$entry holds no protoc-gen-swift; remove the directory to have it built again"; return 1; }
    printf '%s/protoc-gen-swift\n' "$entry"
}

# use ROOT ENTRY — mark ENTRY used now. Answers 1 when the store has none, and
# NOT_LOCKED when it could not be asked.
use() {
    [ -d "$2" ] || return 1
    locked shared "$1/.store.lock" "$SWIFT_STORE_MOMENT_SECS" "use $(basename "$2")" bash "$SELF" __mark "$2"
}

# mark ENTRY — with the store lock held: ENTRY was used now, if it is there.
mark() {
    touch -c "$1" && [ -d "$1" ] || return 1
}

# SCRATCH is a build's own directory, removed as the build ends.
SCRATCH=""
remove_scratch() { [ -z "$SCRATCH" ] || rm -rf "$SCRATCH"; }

# build KEY — holding the build lock: build KEY's entry in scratch of its own
# and publish it, unless a build this one waited for already has.
build() {
    local key="$1" root rc=0
    root="$(store_root)"
    [ ! -d "$root/plugin-$key" ] || return 0
    rm -rf "$root"/.scratch.* || die "a killed build's scratch in $root cannot be removed; nothing was built"
    trap remove_scratch EXIT
    SCRATCH="$(mktemp -d "$root/.scratch.XXXXXX")"
    say "building plugin-$key"
    mkdir "$SCRATCH/entry" "$SCRATCH/old"
    built_from >"$SCRATCH/entry/built-from"
    # shellcheck disable=SC2086 # flags, split on purpose
    bounded "$SWIFT_STORE_BUILD_SECS" swift build ${SWIFT_BUILD_FLAGS:-} --package-path "$LAUNCHER" \
        --scratch-path "$SCRATCH/build" -c release --product protoc-gen-swift || rc=$?
    [ "$rc" -ne 124 ] || die "the build of plugin-$key ran past its ${SWIFT_STORE_BUILD_SECS}s bound (the slowest measured took 59s) and was killed"
    [ "$rc" -eq 0 ] || die "the build of plugin-$key failed ($rc); nothing was published"
    cp "$SCRATCH/build/release/protoc-gen-swift" "$SCRATCH/entry/" || die "the build of plugin-$key made no protoc-gen-swift; nothing was published"
    # Inputs that moved while it was built: the entry may be of neither.
    [ "$(key)" = "$key" ] || die "what plugin-$key is built from changed while it was built; nothing was published"
    # A finished entry never changes: no write reaches a file of it.
    chmod a-w "$SCRATCH"/entry/*
    locked exclusive "$root/.store.lock" "$SWIFT_STORE_MOMENT_SECS" "publish plugin-$key" \
        bash "$SELF" __publish "$SCRATCH" "$root/plugin-$key"
    say "published plugin-$key"
}

# publish SCRATCH ENTRY — holding the store lock alone: SCRATCH/entry becomes
# ENTRY, and every entry not used for SWIFT_STORE_KEEP_DAYS days moves to
# SCRATCH/old, which goes with the scratch once the lock is free. One process
# makes every rename(2), so the lock is held no longer for many old entries.
publish() {
    perl -e '
        use strict; use File::Basename;
        my ($scratch, $entry, $days) = @ARGV;
        my $move = sub { rename($_[0], $_[1]) or die "[swift-store] cannot rename $_[0] to $_[1]: $!\n" };
        my $now = time;
        utime($now, $now, "$scratch/entry") or die "[swift-store] cannot mark $scratch/entry: $!\n";
        $move->("$scratch/entry", $entry);
        my $root = dirname($entry);
        opendir(my $dir, $root) or die "[swift-store] cannot list $root: $!\n";
        for my $name (grep { /^plugin-/ } readdir $dir) {
            my $used = (stat "$root/$name")[9] // die "[swift-store] cannot read $root/$name: $!\n";
            next if $now - $used <= $days * 86400;
            $move->("$root/$name", "$scratch/old/$name");
            print STDERR "[swift-store] removed $name, unused for $days days\n";
        }
    ' "$1" "$2" "$SWIFT_STORE_KEEP_DAYS"
}

case "${1:-}" in
    plugin) plugin ;;
    __mark) mark "$2" ;;
    __build) build "$2" ;;
    __publish) publish "$2" "$3" ;;
    *) echo "usage: swift-store.sh plugin" >&2; exit 2 ;;
esac
