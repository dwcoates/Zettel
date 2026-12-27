#!/usr/bin/env bash
# test-swift-store.sh: the host's one compiled copy of protoc-gen-swift
# (swift-store.sh). swift, xcrun and uname are stubs, so nothing here compiles;
# each case has a store, a launcher package and stubs of its own. The store's
# path holds a space and an apostrophe, as a home may.

# shellcheck disable=SC2016 # the stubs are written single-quoted, to expand as they run

# Tests run only at background priority: re-exec once through tools/test/background.sh.
[[ -n ${ZETTEL_BACKGROUND_PRIORITY:-} ]] || exec "$(dirname "${BASH_SOURCE[0]}")/../test/background.sh" bash "${BASH_SOURCE[0]}" "$@"

set -uo pipefail

BIN="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
# shellcheck source=../lib/lib-harness-report.sh
. "$BIN/../lib/lib-harness-report.sh"
# shellcheck source=../lib/lib-harness-stub.sh
. "$BIN/../lib/lib-harness-stub.sh"
TMP="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
trap 'rm -rf "$TMP"' EXIT

# new_case NAME: CASE and its STORE, with a launcher package and stubs. The
# swift stub writes a plugin naming the pins it read; SWIFT_DOES is run between
# its reading the pins and its writing the plugin, and XCRUN_DOES before xcrun
# answers.
new_case() {
  CASE="$TMP/$1"
  STORE="$CASE/the host's store"
  mkdir -p "$CASE/stubs" "$CASE/src/launcher"
  : >"$CASE/transcript"
  pins v1
  write_stub uname 'echo "${SYSTEM-Darwin}"'
  write_stub xcrun 'eval "${XCRUN_DOES:-}"; echo "${SDK_BUILD-25C57}"'
  write_stub swift '
if [ "$1" = --version ]; then echo "swift-driver 1" >&2; eval "${VERSION_DOES:-}"; echo "${SWIFT_VERSION-swift 6}"; exit 0; fi
while [ $# -gt 0 ]; do case "$1" in --scratch-path) scratch="$2" ;; --package-path) package="$2" ;; esac; shift; done
pins="$(cat "$package/Package.resolved")"
eval "${SWIFT_DOES:-}"
mkdir -p "$scratch/release"
echo "plugin $pins" >"$scratch/release/protoc-gen-swift"'
}

# pins TEXT: the case's launcher pins TEXT.
pins() {
  echo package >"$CASE/src/launcher/Package.swift"
  echo "$1" >"$CASE/src/launcher/Package.resolved"
}

# store ARG...: swift-store.sh over the case, its answer in OUT, its stderr in
# ERR and its status in RC. ERRORS names the file its stderr goes to, which two
# calls at once must not share.
store() {
  local errors="${ERRORS:-$CASE/err}"
  OUT="$(STUB_DIR="$CASE/stubs" PATH="$CASE/stubs:$PATH" ZETTEL_SWIFT_STORE="$STORE" \
    ZETTEL_SWIFT_STORE_PACKAGE="$CASE/src/launcher" bash "$BIN/swift-store.sh" "$@" 2>"$errors")"
  RC=$?
  ERR="$(cat "$errors")"
}

builds() { grep -c '^swift build' "$CASE/transcript"; }
# leftovers: the case's scratch directories still in the store.
leftovers() { find "$STORE" -maxdepth 1 -name '.scratch.*' | wc -l | tr -d ' '; }

# expect WHAT CONDITION...: pass WHAT when the test CONDITION holds.
expect() {
  local what="$1"
  shift
  if test "$@"; then pass "$what"; else fail "$what" "wanted: $*" "status $RC, answer: $OUT" "$ERR" "$(cat "$CASE/transcript")"; fi
}
# expect_refusal WHAT TEXT: the last call failed, answering nothing and saying
# TEXT, and published nothing.
expect_refusal() {
  if [ "$RC" -ne 0 ] && [ -z "$OUT" ] && [[ $ERR == *"$2"* ]] && [ -z "$(find "$STORE" -maxdepth 1 -name '*-*' -type d 2>/dev/null)" ]; then
    pass "$1"
  else
    fail "$1" "status $RC, answer: $OUT" "$ERR" "$(ls -A "$STORE" 2>&1)"
  fi
}

# --- an entry is built once ---
new_case once
store plugin
first="$OUT"
expect "the plugin is built where the store has none" "$RC $(cat "$OUT") $(builds)" = "0 plugin v1 1"
expect "a build's scratch is gone after it" "$(leftovers)" = 0
if [[ $ERR == *"building plugin-"* ]] && [[ $ERR == *"published plugin-"* ]]; then
  pass "a build is announced on stderr, never in the answer"
else fail "a build is announced on stderr, never in the answer" "$ERR"; fi
store plugin
expect "a plugin the store has is not built again" "$RC $OUT $(builds)" = "0 $first 1"
if ran "swift build --package-path $CASE/src/launcher --scratch-path $STORE/.scratch." && ran "/build -c release --product protoc-gen-swift"; then
  pass "a build is the plugin's alone, for release, in scratch of its own"
else fail "a build is the plugin's alone, for release, in scratch of its own" "$(cat "$CASE/transcript")"; fi
expect "an entry is its plugin and what it was built from" "$(ls "${OUT%/*}" | tr '\n' ' ')" = "built-from protoc-gen-swift "
expect "no file of an entry can be written" -z "$(find "${OUT%/*}" -type f -perm -200)"
expect "an entry says what it was built from" "$(grep -Ec '^(swift swift 6$|sdk 25C57$|Package\.swift |Package\.resolved |swift-store\.sh )' "${OUT%/*}/built-from")" = 5

# --- the key holds what an entry is built from ---
new_case key
store plugin
first="$OUT"
pins v2
store plugin
expect "changed pins are another entry" "$(cat "$OUT") $(builds)" = "plugin v2 2"
pins v1
store plugin
expect "pins put back answer the entry built from them" "$OUT $(builds)" = "$first 2"
SWIFT_VERSION="swift 7" store plugin
expect "another Swift version is another entry" "$([ "$OUT" != "$first" ] && builds)" = 3
SDK_BUILD=26A1 store plugin
expect "another SDK is another entry" "$([ "$OUT" != "$first" ] && builds)" = 4
asked="$(grep -c '^xcrun' "$CASE/transcript")"
SYSTEM=Linux store plugin
expect "off macOS the SDK is no part of the key, and is not asked for" \
  "$RC $(builds) $(grep -c '^xcrun' "$CASE/transcript") $(sed -n 's/^sdk //p' "${OUT%/*}/built-from")" = "0 5 $asked no sdk"
SDKROOT=/another/sdk SWIFT_DOES='echo "SDKROOT ${SDKROOT-unset}" >>"$STUB_DIR/../transcript"; exit 1' SWIFT_VERSION="swift 8" store plugin
if ran "SDKROOT unset"; then pass "a build never uses an SDK the caller's shell names"; else fail "a build never uses an SDK the caller's shell names" "$(cat "$CASE/transcript")"; fi
SWIFT_BUILD_FLAGS=--disable-sandbox store plugin
expect "the build's flags are in no key" "$OUT $(builds)" = "$first 6"

# --- flags ---
new_case flags
SWIFT_BUILD_FLAGS=--disable-sandbox store plugin
if ran "swift build --disable-sandbox --package-path $CASE/src/launcher"; then
  pass "a build is given SWIFT_BUILD_FLAGS"
else fail "a build is given SWIFT_BUILD_FLAGS" "$(cat "$CASE/transcript")"; fi

# --- two at once ---
# The first call says when its build has begun and then waits to be told to go
# on; the second says when it has asked for the SDK, so it is under way before
# the first goes on. Each says so too when it ends, and this shell holds both
# pipes open, so no call that ends early leaves another waiting.
new_case together
mkfifo "$CASE/says" "$CASE/go"
exec 5<>"$CASE/says" 6<>"$CASE/go"
(ERRORS="$CASE/one.err" SWIFT_DOES="echo building >'$CASE/says'; read -r _ <'$CASE/go'" store plugin; echo "$RC $OUT" >"$CASE/one"; echo ended >&5) &
one=$!
read -r first <&5
(ERRORS="$CASE/two.err" XCRUN_DOES="echo asking >'$CASE/says'" store plugin; echo "$RC $OUT" >"$CASE/two"; echo ended >&5) &
two=$!
read -r second <&5
echo >&6
wait "$one" "$two"
exec 5>&- 6>&-
RC="" OUT="" ERR="$(cat "$CASE/one.err" "$CASE/two.err")"
expect "a second call starts while the first builds" "$first $second" = "building asking"
expect "two calls at once answer one entry, built once" "$(cat "$CASE/one") $(builds)" = "$(cat "$CASE/two") 1"

# What a call that waited for the same entry's build finds is a build that has
# nothing left to do.
new_case waited
store plugin
STUB_DIR="$CASE/stubs" PATH="$CASE/stubs:$PATH" ZETTEL_SWIFT_STORE="$STORE" ZETTEL_SWIFT_STORE_PACKAGE="$CASE/src/launcher" \
  bash "$BIN/swift-store.sh" __build "$(basename "${OUT%/*}" | sed 's/^plugin-//')"
RC=$?
expect "a build of an entry that is there builds nothing" "$RC $(builds)" = "0 1"

# --- what fails publishes nothing ---
new_case failing
SWIFT_DOES="exit 3" store plugin
expect_refusal "a build that fails is a refusal" "failed (3); nothing was published"
expect "a failed build leaves no scratch" "$(leftovers)" = 0
store plugin
expect "an entry whose build failed is built when asked again" "$RC $(cat "$OUT")" = "0 plugin v1"

new_case moved
SWIFT_DOES='echo v2 >"$package/Package.resolved"' store plugin
expect_refusal "pins that change while the entry builds are a refusal" "changed while it was built; nothing was published"

new_case hung
mkfifo "$CASE/never"
ZETTEL_SWIFT_STORE_BUILD_SECS=0.2 SWIFT_DOES="read -r _ <'$CASE/never'" store plugin
expect_refusal "a build past its bound is killed and refused, naming the bound" "ran past its 0.2s bound"

new_case no-product
write_stub swift 'if [ "$1" = --version ]; then echo swift 6; fi'
store plugin
expect_refusal "a build that makes no plugin is a refusal" "made no protoc-gen-swift; nothing was published"

new_case no-pins
rm "$CASE/src/launcher/Package.resolved"
store plugin
expect_refusal "a missing pin is a refusal naming it" "cannot read $CASE/src/launcher/Package.resolved"
expect "a missing pin builds nothing" "$(builds)" = 0

new_case no-swift
VERSION_DOES='echo "the license is not accepted" >&2; exit 69' store plugin
expect_refusal "a swift that fails is a refusal with its status" "swift --version failed (69)"
expect "a refusal carries what the failing command said" "$(grep -c 'the license is not accepted' "$CASE/err")" = 1
SWIFT_VERSION="" store plugin
expect_refusal "a swift that names no version is a refusal" "swift --version answered nothing"
expect "a Swift that cannot be named builds nothing" "$(builds)" = 0

new_case no-sdk
SDK_BUILD="" store plugin
expect_refusal "an SDK xcrun cannot name is a refusal" "xcrun --sdk macosx --show-sdk-build-version answered nothing"

new_case slow-tool
mkfifo "$CASE/never"
ZETTEL_SWIFT_STORE_PROBE_SECS=0.2 VERSION_DOES="read -r _ <'$CASE/never'" store plugin
expect_refusal "a toolchain that does not answer is killed and refused, naming the bound" "swift --version ran past its 0.2s bound"

new_case no-home
OUT="$(STUB_DIR="$CASE/stubs" PATH="$CASE/stubs:$PATH" ZETTEL_HOME=relative ZETTEL_SWIFT_STORE_PACKAGE="$CASE/src/launcher" \
  bash "$BIN/swift-store.sh" plugin 2>"$CASE/err")"
RC=$? ERR="$(cat "$CASE/err")"
expect_refusal "a home that is no absolute path is a refusal" "ZETTEL_HOME is 'relative'"

# --- the locks ---
# held_during COMMAND...: COMMAND run while another process holds the case's
# build lock. That process's own end closes the pipe the first read waits on.
held_during() {
  mkdir -p "$STORE"
  mkfifo "$CASE/held" "$CASE/release"
  perl -e 'use Fcntl ":flock"; open(my $h, ">", $ARGV[1]) or die; open(my $l, ">>", $ARGV[0]) or die; flock($l, LOCK_EX) or die;
    syswrite($h, "held\n"); close $h; open(my $r, "<", $ARGV[2]) or die; <$r>' \
    "$STORE/.build.lock" "$CASE/held" "$CASE/release" &
  read -r HELD <"$CASE/held"
  "$@"
  [ "$HELD" != held ] || echo >"$CASE/release"
  wait
}
new_case locked
ZETTEL_SWIFT_STORE_WAIT_SECS=0 held_during store plugin
expect_refusal "a build lock another holds is a refusal naming the lock" "could not take $STORE/.build.lock to build plugin-"
new_case locked-a-while
ZETTEL_SWIFT_STORE_WAIT_SECS=0.2 held_during store plugin
expect_refusal "a build lock held past the wait's bound is a refusal naming the bound" "it was still held after its 0.2s bound"
expect "a call that never had the lock builds nothing" "$HELD $(builds)" = "held 0"

# The build's own swift holds the lock, so a call that is killed frees it only
# once that swift is gone.
new_case kept
cat >"$CASE/holder.pl" <<'PERL'
use strict; use Fcntl qw(:flock);
my ($dev, $ino) = stat $ARGV[0] or die "$ARGV[0]: $!\n";
my $has = 0;
for my $fd (3 .. 255) {
    open(my $open, "<&=", $fd) or next;
    my ($d, $i) = stat $open or next;
    $has = 1 if $d == $dev && $i == $ino;
}
open(my $other, ">>", $ARGV[0]) or die "$ARGV[0]: $!\n";
print $has ? "inherited" : "not inherited", flock($other, LOCK_EX | LOCK_NB) ? ", free\n" : ", taken\n";
PERL
SWIFT_DOES='perl "$STUB_DIR/../holder.pl" "$(dirname "$(dirname "$scratch")")/.build.lock" >"$STUB_DIR/../lock"' store plugin
expect "the swift a build runs holds the build lock itself" "$(cat "$CASE/lock")" = "inherited, taken"

new_case no-store-lock
store plugin
rm -f "$STORE/.store.lock"
mkdir "$STORE/.store.lock"
store plugin
expect "an entry whose lock cannot be opened is a refusal naming the lock, not a build" \
  "$RC $OUT $(builds) $(grep -c "cannot open the lock $STORE/.store.lock" "$CASE/err") $(grep -c 'not there' "$CASE/err")" = "1  1 1 0"

new_case no-publication
SWIFT_DOES='mkdir "$(dirname "$(dirname "$scratch")")/.store.lock"' store plugin
expect_refusal "a build whose publication cannot be locked is a refusal naming the lock" "cannot open the lock $STORE/.store.lock to publish plugin-"
expect "a build that is not published leaves no scratch" "$(leftovers)" = 0

new_case stuck-scratch
mkdir -p "$STORE/.scratch.killed/part"
: >"$STORE/.scratch.killed/part/file"
chmod a-w "$STORE/.scratch.killed/part"
store plugin
expect_refusal "a killed build's scratch that cannot be removed is a refusal" "scratch in $STORE cannot be removed; nothing was built"
expect "a call that cannot clear the store builds nothing" "$(builds)" = 0
chmod u+w "$STORE/.scratch.killed/part"

new_case gone
write_stub touch 'case "$*" in "-c "*) rm -rf "$2" ;; esac; exec /usr/bin/touch "$@"'
store plugin
expect_refusal "an entry that goes missing after its build is a refusal" "is not there after its build"

# --- a publication never lands on or in what is there ---
new_case taken
mkdir -p "$STORE/plugin-k/kept" "$CASE/made/entry" "$CASE/made/old"
OUT="$(bash "$BIN/swift-store.sh" __publish "$CASE/made" "$STORE/plugin-k" 2>"$CASE/err")"
RC=$? ERR="$(cat "$CASE/err")"
expect "a publication over an entry that is there is refused, and leaves it as it was" \
  "$([ "$RC" -ne 0 ] && grep -c 'cannot rename' "$CASE/err") $(ls "$STORE/plugin-k")" = "1 kept"

new_case hollow
store plugin
rm -f "$OUT"
store plugin
if [ "$RC" -ne 0 ] && [ -z "$OUT" ] && [[ $ERR == *"holds no protoc-gen-swift"* ]]; then
  pass "an entry without its product is a refusal, never an answer"
else fail "an entry without its product is a refusal, never an answer" "status $RC, answer: $OUT" "$ERR"; fi

new_case usage
store
expect "a call naming nothing is refused with the usage" "$RC ${ERR%% *}" = "2 usage:"

# --- nothing grows without end ---
# aged ENTRY DAYS: ENTRY's last use was DAYS days ago.
aged() { perl -e 'my $t = time - $ARGV[1] * 86400; utime($t, $t, $ARGV[0]) or die "$!\n"' "$1" "$2"; }
new_case prune
store plugin
old="${OUT%/*}"
pins v2
store plugin
kept="${OUT%/*}"
aged "$old" 6
aged "$kept" 4
mkdir "$STORE/.scratch.killed"
pins v3
store plugin
expect "publishing removes an entry unused for more than five days" ! -e "$old"
expect "publishing keeps an entry used within five days" -d "$kept"
expect "a build removes the scratch a killed one left" "$(leftovers)" = 0
aged "$kept" 6
pins v2
store plugin
pins v4
store plugin
expect "an old entry that is used again is kept" -d "$kept"

# --- where the store is ---
new_case home
OUT="$(STUB_DIR="$CASE/stubs" PATH="$CASE/stubs:$PATH" ZETTEL_HOME="$CASE/a home" ZETTEL_SWIFT_STORE_PACKAGE="$CASE/src/launcher" \
  bash "$BIN/swift-store.sh" plugin 2>"$CASE/err")"
RC=$?
expect "the store is under Zettel's home" "${OUT%/plugin-*}" = "$CASE/a home/swift-store"

# --- the package it builds, unnamed ---
# A copy of the script in a made-up checkout, whose own src/launcher it takes.
new_case default
mkdir -p "$CASE/tools/build" "$CASE/tools/lib"
cp "$BIN/swift-store.sh" "$CASE/tools/build/"
cp "$BIN/../lib/lib-bounded.sh" "$BIN/../lib/lib-home.sh" "$CASE/tools/lib/"
ERR="" RC=0
OUT="$(STUB_DIR="$CASE/stubs" PATH="$CASE/stubs:$PATH" ZETTEL_SWIFT_STORE="$STORE" \
  bash "$CASE/tools/build/swift-store.sh" plugin 2>"$CASE/err")" || RC=$?
ERR="$(cat "$CASE/err")"
if [ "$RC" -eq 0 ] && ran "swift build --package-path $(cd "$CASE" && pwd -P)/src/launcher "; then
  pass "the package built is the checkout's own src/launcher"
else fail "the package built is the checkout's own src/launcher" "status $RC" "$ERR" "$(cat "$CASE/transcript")"; fi

harness_finish
