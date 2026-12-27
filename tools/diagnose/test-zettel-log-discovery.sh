#!/usr/bin/env bash
# Focused tests for zettel-log-discovery.sh.  All state is temporary.

# Tests run only at background priority: re-exec once through tools/test/background.sh.
[[ -n ${ZETTEL_BACKGROUND_PRIORITY:-} ]] || exec "$(dirname "${BASH_SOURCE[0]}")/../test/background.sh" bash "${BASH_SOURCE[0]}" "$@"

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd -P)"
DISCOVER="$SCRIPT_DIR/zettel-log-discovery.sh"
TMP="$(mktemp -d "${TMPDIR:-/tmp}/tmp.XXXXXXXXXX")"
trap 'rm -rf "$TMP"' EXIT

# shellcheck source=../lib/lib-harness-report.sh
. "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)/../lib/lib-harness-report.sh"

workspace="$TMP/workspace"
targets="$TMP/targets"
state="$TMP/state"
cache="$TMP/cache"
emacs_global="$TMP/emacs-global.log"
mkdir -p "$workspace/.claude/emacs" "$targets" "$state" "$cache/zettel/log"
workspace_real="$(cd "$workspace" && pwd -P)"
targets_real="$(cd "$targets" && pwd -P)"

cat >"$targets/daemon.log" <<'EOF'
{"timestamp":"2026-07-28T12:00:00Z","runtime":"daemon","pid":101,"level":"info","verbosity":"normal","operation":"daemon.test","message":"first","context":{},"workspace_dir":"/tmp/workspace","workspace_id":"ws","zettel_session_id":"agent-1"}
EOF
# The error lives in the log's warnings file, as every runtime writes it
# (src/proto/vocab/log-warnings-sink.json): a query reads it beside the log.
cat >"$targets/daemon.warn.log" <<'EOF'
{"timestamp":"2026-07-28T12:00:01Z","runtime":"daemon","pid":202,"level":"error","verbosity":"normal","operation":"daemon.test","message":"second","context":{},"workspace_dir":"/tmp/workspace","workspace_id":"ws","claude_session_id":"claude-2"}
EOF
ln -s "$targets/daemon.log" "$workspace/.claude/emacs/daemon.log"
ln -s "$targets/daemon.warn.log" "$workspace/.claude/emacs/daemon.warn.log"
printf '%s\n' '{"timestamp":"2026-07-28T12:00:02Z","runtime":"store","pid":303,"level":"info","verbosity":"normal","operation":"store.test","message":"global","context":{}}' >"$cache/zettel/log/shim-store.log"
printf '%s\n' '{"timestamp":"2026-07-28T12:00:03Z","runtime":"emacs","pid":404,"level":"info","verbosity":"normal","operation":"emacs.test","message":"global-emacs","context":{}}' >"$emacs_global"

out="$(HOME="$TMP/home" ZETTEL_STATE_DIR="$state" ZETTEL_HOME="$cache/zettel" "$DISCOVER" --workspace "$workspace" --runtime daemon)"
case "$out" in
  *"runtime=daemon"*"canonical=$workspace_real/.claude/emacs/daemon.log"*"target=$targets_real/daemon.log"*) ;;
  *) fail "workspace resolution output: $out" ;;
esac

out="$(HOME="$TMP/home" ZETTEL_STATE_DIR="$state" ZETTEL_HOME="$cache/zettel" "$DISCOVER" --workspace "$workspace" --runtime daemon --session claude-2)"
case "$out" in
  *'"message":"second"'*) ;;
  *) fail "claude session query output: $out" ;;
esac
case "$out" in
  *'"message":"first"'*) fail "session query included wrong record: $out" ;;
esac
case "$out" in
  *'workspace runtime='*) fail "session query was not pure JSONL: $out" ;;
esac

out="$(HOME="$TMP/home" ZETTEL_STATE_DIR="$state" ZETTEL_HOME="$cache/zettel" "$DISCOVER" --workspace "$workspace" --runtime daemon --pid 101)"
case "$out" in
  *'"message":"first"'*) ;;
  *) fail "pid query output: $out" ;;
esac

out="$(HOME="$TMP/home" ZETTEL_STATE_DIR="$state" ZETTEL_HOME="$cache/zettel" "$DISCOVER" --global --runtime store --pid 303)"
case "$out" in
  *'"message":"global"'*) ;;
  *) fail "global query output: $out" ;;
esac

# A global log's warnings file is read beside it.
printf '%s\n' '{"timestamp":"2026-07-28T12:00:02.5Z","runtime":"store","pid":306,"level":"warn","verbosity":"normal","operation":"store.test","message":"global-warning","context":{}}' >"$cache/zettel/log/shim-store.warn.log"
out="$(HOME="$TMP/home" ZETTEL_STATE_DIR="$state" ZETTEL_HOME="$cache/zettel" "$DISCOVER" --global --runtime store --pid 306)"
case "$out" in
  *'"message":"global-warning"'*) ;;
  *) fail "global warnings file query output: $out" ;;
esac

out="$(HOME="$TMP/home" ZETTEL_STATE_DIR="$state" ZETTEL_EMACS_GLOBAL_LOG="$emacs_global" ZETTEL_HOME="$cache/zettel" "$DISCOVER" --global --runtime emacs --pid 404)"
case "$out" in
  *'"message":"global-emacs"'*) ;;
  *) fail "global Emacs query output: $out" ;;
esac

# The global daemon log is the state root's logs/daemon.run.log, where the
# daemon writes its run log.
mkdir -p "$state/logs"
printf '%s\n' '{"timestamp":"2026-07-28T12:00:05Z","runtime":"daemon","pid":505,"level":"info","verbosity":"normal","operation":"daemon.test","message":"global-daemon","context":{}}' >"$state/logs/daemon.run.log"
out="$(HOME="$TMP/home" ZETTEL_STATE_DIR="$state" ZETTEL_HOME="$cache/zettel" "$DISCOVER" --global --runtime daemon --pid 505)"
case "$out" in
  *'"message":"global-daemon"'*) ;;
  *) fail "global daemon query output: $out" ;;
esac

# The durable central Emacs sink is found with no override: it is the state
# root's logs/emacs.central.log, where Emacs writes it by default.
mkdir -p "$state/logs"
printf '%s\n' '{"timestamp":"2026-07-28T12:00:04Z","runtime":"emacs","pid":405,"level":"info","verbosity":"normal","operation":"emacs.test","message":"central-emacs","context":{}}' >"$state/logs/emacs.central.log"
out="$(HOME="$TMP/home" ZETTEL_STATE_DIR="$state" ZETTEL_HOME="$cache/zettel" "$DISCOVER" --global --runtime emacs --pid 405)"
case "$out" in
  *'"message":"central-emacs"'*) ;;
  *) fail "default central Emacs query output: $out" ;;
esac

if HOME="$TMP/home" ZETTEL_STATE_DIR="$state" ZETTEL_HOME="$cache/zettel" "$DISCOVER" --workspace "$workspace" --runtime shim --pid 1 >/dev/null 2>&1; then
  fail 'querying an absent selected log succeeded'
fi

# --- performance verbs ------------------------------------------------------
# A dedicated workspace so the record-mode fixtures above stay untouched.
perf="$TMP/perf-workspace"
mkdir -p "$perf/.claude/emacs"
tab=$'\t'

cat >"$targets/perf-daemon.log" <<'EOF'
{"timestamp":"2026-07-28T12:00:00.000000Z","runtime":"daemon","pid":700,"level":"info","verbosity":"normal","operation":"daemon.establish-workspace.start","message":"begin establish","context":{},"workspace_dir":"/tmp/perf","workspace_id":"ws-perf","zettel_session_id":"agent-perf","request_id":"r1"}
{"timestamp":"2026-07-28T12:00:00.250000Z","runtime":"daemon","pid":700,"level":"info","verbosity":"normal","operation":"daemon.establish-workspace.complete","message":"end establish","context":{},"workspace_dir":"/tmp/perf","workspace_id":"ws-perf","zettel_session_id":"agent-perf","request_id":"r1"}
{"timestamp":"2026-07-28T12:00:01.000000Z","runtime":"daemon","pid":700,"level":"info","verbosity":"normal","operation":"daemon.establish-workspace.start","message":"begin stranded","context":{},"workspace_dir":"/tmp/perf","workspace_id":"ws-perf","zettel_session_id":"agent-perf","request_id":"r2"}
{"timestamp":"2026-07-28T12:00:02.000000Z","runtime":"daemon","pid":700,"level":"info","verbosity":"normal","operation":"daemon.spawn.start","message":"begin spawn","context":{},"workspace_dir":"/tmp/perf","workspace_id":"ws-perf","claude_session_id":"claude-perf"}
{"timestamp":"2026-07-28T12:00:24.000000Z","runtime":"daemon","pid":700,"level":"info","verbosity":"normal","operation":"daemon.spawn.complete","message":"end spawn","context":{},"workspace_dir":"/tmp/perf","workspace_id":"ws-perf","claude_session_id":"claude-perf"}
EOF
# Same request_id and family as the stranded start, but a different runtime, so
# it may only pair when the shim runtime is actually selected.
cat >"$targets/perf-shim.log" <<'EOF'
{"timestamp":"2026-07-28T12:00:03.000000Z","runtime":"shim","pid":700,"level":"info","verbosity":"normal","operation":"daemon.establish-workspace.complete","message":"foreign end","context":{},"workspace_dir":"/tmp/perf","workspace_id":"ws-perf","zettel_session_id":"agent-perf","request_id":"r2"}
EOF
ln -s "$targets/perf-daemon.log" "$perf/.claude/emacs/daemon.log"
ln -s "$targets/perf-shim.log" "$perf/.claude/emacs/shim.log"

perf_run() {
  HOME="$TMP/home" ZETTEL_STATE_DIR="$state" ZETTEL_HOME="$cache/zettel" \
    "$DISCOVER" --workspace "$perf" --runtime daemon "$@" 2>/dev/null
}

out="$(perf_run --spans daemon.)"
expected="2026-07-28T12:00:00.000000Z${tab}2026-07-28T12:00:00.250000Z${tab}250.000${tab}daemon.establish-workspace.start${tab}r1${tab}matched"
case "$out" in
  *"$expected"*) ;;
  *) fail "matched span row missing: $out" ;;
esac

expected="2026-07-28T12:00:01.000000Z${tab}-${tab}-${tab}daemon.establish-workspace.start${tab}r2${tab}unmatched-start"
case "$out" in
  *"$expected"*) ;;
  *) fail "unmatched start was not surfaced: $out" ;;
esac

expected="2026-07-28T12:00:02.000000Z${tab}2026-07-28T12:00:24.000000Z${tab}22000.000${tab}daemon.spawn.start${tab}pid:700:daemon.spawn${tab}matched"
case "$out" in
  *"$expected"*) ;;
  *) fail "pid-adjacency span row missing: $out" ;;
esac

out="$(perf_run --latency-by operation)"
expected="daemon.spawn.start${tab}1${tab}22000.000${tab}22000.000${tab}22000.000
daemon.establish-workspace.start${tab}1${tab}250.000${tab}250.000${tab}250.000"
[ "$out" = "$expected" ] || fail "latency aggregation ordering: $out"

# Strictly greater than the threshold: the 1000ms gap at the boundary is not a
# finding, the 22000ms stall is.
out="$(perf_run --gaps 1000)"
[ "$(printf '%s\n' "$out" | wc -l | tr -d ' ')" = 1 ] || fail "gap boundary reported extra rows: $out"
case "$out" in
  "22000.000${tab}2026-07-28T12:00:02.000000Z${tab}2026-07-28T12:00:24.000000Z${tab}daemon.spawn.start${tab}daemon.spawn.complete${tab}begin spawn${tab}end spawn") ;;
  *) fail "stall gap row: $out" ;;
esac

out="$(perf_run --gaps 999)"
[ "$(printf '%s\n' "$out" | wc -l | tr -d ' ')" = 2 ] || fail "gap below boundary row count: $out"

# --runtime composition: selecting only the daemon keeps the shim completion
# out of the stream, so r2 stays unmatched.
out="$(HOME="$TMP/home" ZETTEL_STATE_DIR="$state" ZETTEL_HOME="$cache/zettel" \
  "$DISCOVER" --workspace "$perf" --spans daemon.establish-workspace 2>/dev/null)"
case "$out" in
  *"${tab}r2${tab}matched"*) ;;
  *) fail "runtime composition control did not pair across runtimes: $out" ;;
esac

# --session composition: the claude-session span drops out entirely.
out="$(perf_run --session agent-perf --spans daemon.)"
case "$out" in
  *"daemon.spawn.start"*) fail "session filter leaked another session span: $out" ;;
esac
case "$out" in
  *"${tab}r1${tab}matched"*) ;;
  *) fail "session filter dropped its own span: $out" ;;
esac

# --- counts of repeated records ---------------------------------------------
# A count is stamped a minute after what it counts, so measuring to or from it
# would report a time nothing took. Only a context with all three of a count's
# fields is one: the last record's own "repeats" is its call's.
counts="$TMP/counts-workspace"
mkdir -p "$counts/.claude/emacs"
printf '%s\n' \
  '{"timestamp":"2026-07-28T12:00:00.000000Z","runtime":"daemon","pid":700,"level":"info","verbosity":"normal","operation":"daemon.poll.start","message":"polling","context":{}}' \
  '{"timestamp":"2026-07-28T12:00:00.500000Z","runtime":"daemon","pid":700,"level":"info","verbosity":"normal","operation":"daemon.poll.complete","message":"polled","context":{}}' \
  '{"timestamp":"2026-07-28T12:01:00.000000Z","runtime":"daemon","pid":700,"level":"info","verbosity":"normal","operation":"daemon.poll.start","message":"polling","context":{"repeats":4,"first_repeat":"2026-07-28T12:00:10Z","last_repeat":"2026-07-28T12:00:50Z"}}' \
  '{"timestamp":"2026-07-28T12:01:00.100000Z","runtime":"daemon","pid":700,"level":"info","verbosity":"normal","operation":"daemon.poll.complete","message":"polled","context":{"repeats":3,"first_repeat":"2026-07-28T12:00:10Z","last_repeat":"2026-07-28T12:00:50Z"}}' \
  '{"timestamp":"2026-07-28T12:02:00.000000Z","runtime":"daemon","pid":700,"level":"info","verbosity":"normal","operation":"daemon.other","message":"other","context":{"repeats":9}}' \
  '{"timestamp":"2026-07-28T12:04:00.000000Z","runtime":"daemon","pid":700,"level":"info","verbosity":"normal","operation":"daemon.late","message":"late","context":{}}' \
  >"$targets/counts-daemon.log"
ln -s "$targets/counts-daemon.log" "$counts/.claude/emacs/daemon.log"

counts_run() {
  HOME="$TMP/home" ZETTEL_STATE_DIR="$state" ZETTEL_HOME="$cache/zettel" \
    "$DISCOVER" --workspace "$counts" --runtime daemon "$@" 2>"$TMP/counts.err"
}

# From 12:00:00.5 to 12:02:00 the log holds nothing, but polls were repeated in
# it: that is no gap. The two minutes after are one.
out="$(counts_run --gaps 1000)"
expected="120000.000${tab}2026-07-28T12:02:00.000000Z${tab}2026-07-28T12:04:00.000000Z${tab}daemon.other${tab}daemon.late${tab}other${tab}late"
[ "$out" = "$expected" ] || fail "gaps measured to or from a count, or across repeats: $out"
case "$(cat "$TMP/counts.err")" in
  *'left out 1 gap(s)'*) ;;
  *) fail "gaps did not say how many overlapped repeats: $(cat "$TMP/counts.err")" ;;
esac
case "$(cat "$TMP/counts.err")" in
  *'left out 7 repeated record(s)'*) ;;
  *) fail "gaps did not say what they left out: $(cat "$TMP/counts.err")" ;;
esac

out="$(counts_run --spans daemon.poll)"
expected="2026-07-28T12:00:00.000000Z${tab}2026-07-28T12:00:00.500000Z${tab}500.000${tab}daemon.poll.start${tab}pid:700:daemon.poll${tab}matched"
[ "$out" = "$expected" ] || fail "spans paired a count: $out"

out="$(counts_run --spans daemon.poll --latency-by operation)"
[ "$out" = "daemon.poll.start${tab}1${tab}500.000${tab}500.000${tab}500.000" ] || fail "latency aggregated a count: $out"
case "$(cat "$TMP/counts.err")" in
  *'left out 7 repeated record(s)'*) ;;
  *) fail "latency did not say what it left out: $(cat "$TMP/counts.err")" ;;
esac

# A query for records, not for the time between them, still holds the counts.
out="$(counts_run --pid 700)"
[ "$(printf '%s\n' "$out" | wc -l | tr -d ' ')" = 6 ] || fail "a record query lost a count: $out"

# When only one half of a pair repeats, the halves the log does hold must not
# pair with each other's: each case below is one family, whose spans of a known
# time are the only ones reported.
said() {
  # said TIME PHASE CONTEXT: one record of daemon.half at 12:TIME.
  printf '{"timestamp":"2026-07-28T12:%s.000000Z","runtime":"daemon","pid":700,"level":"info","verbosity":"normal","operation":"daemon.half%s","message":"half","context":{%s}}\n' "$1" "$2" "$3"
}
counted() {
  # counted TIME PHASE REPEATS FIRST LAST: a count written at 12:TIME.
  said "$1" "$2" "\"repeats\":$3,\"first_repeat\":\"2026-07-28T12:$4.000000Z\",\"last_repeat\":\"2026-07-28T12:$5.000000Z\""
}
half_pairs() {
  # half_pairs NAME LEFT_OUT EXPECTED: the spans of the records on stdin, each
  # EXPECTED row as start>end:duration:status, and how many were left out. They
  # are redirected in, not piped: a pipe would lose the verdict in a subshell.
  local name="$1" left_out="$2" expected="$3" got said_left_out
  cat >"$targets/counts-daemon.log"
  got="$(counts_run --spans daemon.half | awk -F '\t' '{ print substr($1, 15, 5) ">" substr($2, 15, 5) ":" $3 ":" $6 }' | paste -sd ' ' -)"
  [ "$got" = "$expected" ] || fail "$name: spans = $got, want $expected"
  said_left_out="$(sed -n 's/.*left out \([0-9]*\) span(s).*/\1/p' "$TMP/counts.err")"
  [ "${said_left_out:-0}" = "$left_out" ] || fail "$name: said ${said_left_out:-0} span(s) were left out, want $left_out"
}

half_pairs 'only the starts repeat' 2 '00:00>00:01:1000.000:matched 02:00>02:02:2000.000:matched' < <(
  said 00:00 .start ''
  said 00:01 .complete '"n":1'
  said 00:11 .complete '"n":2'
  said 00:21 .complete '"n":3'
  counted 01:00 .start 2 00:10 00:20
  said 02:00 .start ''
  said 02:02 .complete '"n":4'
)

half_pairs 'only the ends repeat' 2 '00:00>00:01:1000.000:matched 02:00>02:02:2000.000:matched' < <(
  said 00:00 .start '"n":1'
  said 00:01 .complete ''
  said 00:10 .start '"n":2'
  said 00:20 .start '"n":3'
  counted 01:01 .complete 2 00:11 00:21
  said 02:00 .start '"n":4'
  said 02:02 .complete ''
)

# The start of 00:10 ended at 00:11, and the end of 01:03 began at 01:02: with
# neither of those in the log, the two would make a span of 53 seconds.
half_pairs 'a start and an end of two spans' 2 '00:00>00:01:1000.000:matched' < <(
  said 00:00 .start '"n":1'
  said 00:01 .complete ''
  said 00:10 .start '"n":2'
  counted 01:01 .complete 1 00:11 00:11
  said 01:03 .complete ''
  counted 01:10 .start 1 01:02 01:02
)

# More ends repeat than there are starts, then fewer: a start of long before
# is one of theirs, and one of after is not.
half_pairs 'more ends than starts' 1 '01:10>:-:unmatched-start' < <(
  said 00:00 .start ''
  counted 01:00 .complete 3 00:10 00:30
  said 01:10 .start ''
)
half_pairs 'fewer ends than starts' 1 '>00:10:-:unmatched-end' < <(
  said 00:10 .complete '"n":1'
  counted 01:00 .start 3 00:20 00:40
  counted 01:01 .complete 1 00:21 00:21
  said 00:50 .complete '"n":2'
)

# A span around a repeat of its own family may have closed it or not.
half_pairs 'a span that overlaps a repeat' 2 '' < <(
  said 00:00 .start '"n":1'
  counted 01:10 .start 1 00:10 00:10
  said 00:11 .complete '"n":1'
  said 00:20 .complete '"n":2'
)

# Records of no phase alternate, and their repeats alternate with them.
half_pairs 'an odd number of repeats with no phase' 1 '01:10>01:20:10000.000:matched' < <(
  said 00:00 '' ''
  counted 01:00 '' 1 00:05 00:05
  said 01:10 '' ''
  said 01:20 '' '"n":1'
)
half_pairs 'an even number of repeats with no phase' 2 '01:20>:-:unmatched-start' < <(
  said 00:00 '' ''
  counted 01:00 '' 2 00:05 00:06
  said 01:10 '' ''
  said 01:20 '' '"n":1'
)

# With no count there is nothing to say.
HOME="$TMP/home" ZETTEL_STATE_DIR="$state" ZETTEL_HOME="$cache/zettel" \
  "$DISCOVER" --workspace "$perf" --runtime daemon --gaps 1000 >/dev/null 2>"$TMP/counts.err"
case "$(cat "$TMP/counts.err")" in
  *'left out'*) fail "gaps left out records that are no counts: $(cat "$TMP/counts.err")" ;;
esac

printf 'not-json\n' >>"$targets/perf-daemon.log"
if HOME="$TMP/home" ZETTEL_STATE_DIR="$state" ZETTEL_HOME="$cache/zettel" \
  "$DISCOVER" --workspace "$perf" --runtime daemon --spans daemon. >/dev/null 2>&1; then
  fail 'malformed JSONL was accepted by --spans'
fi

printf 'not-json\n' >>"$targets/daemon.log"
if HOME="$TMP/home" ZETTEL_STATE_DIR="$state" ZETTEL_HOME="$cache/zettel" "$DISCOVER" --workspace "$workspace" --runtime daemon --pid 101 >/dev/null 2>&1; then
  fail 'malformed JSONL was accepted'
fi

[ "$FAIL" -ne 0 ] || pass "zettel-log-discovery: every assertion held"
harness_finish
