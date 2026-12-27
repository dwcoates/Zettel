#!/usr/bin/env bash

# Shared --list/--only protocol for splittable shell harnesses. A harness calls
# test_split_init before fixture setup, then test_split_run for each named group.
#
# Each timed group run prints `TESTRUN-START <group>` as it starts, which tells
# the test runner (testrun) whose output follows, a group that never ends
# included, and `TESTRUN-ITEM <group> <seconds>` once it ends, the line testrun
# reads into the host's timing history. The clock is bash's own EPOCHREALTIME,
# so timing a group spawns no process.
#
# A group that recorded a failing case (lib-harness-report.sh's FAIL count grew
# while it ran) also prints `TESTRUN-FAILED <group>`. The groups of one unit
# share its exit status, so this line alone says which of them failed; the
# others passed.
#
# EVERY CASE IS IN EXACTLY ONE GROUP. A case is a function the harness defines
# under a name beginning with t_ or test_, and a group holds the cases its
# function calls, each at the start of its own line. A harness refuses to run
# while a case is in no group, in two, called twice alike, or defined twice, or
# while a group's own function is defined twice. The check reads the harness's
# lines, not its flow: a case called after a `return`, or under an `if`, counts
# as called.

# shellcheck source=/dev/null
. "$(dirname "${BASH_SOURCE[0]}")/lib-grep-in.sh"

test_split_init() {
    local script="$1" listed requested; shift
    listed="$(awk '$1 == "test_split_run" { print $2 }' "$script")"
    [ -n "$listed" ] || { echo "$script: no test_split_run items" >&2; exit 2; }
    # A listing never checks the cases: the runner lists every harness while it
    # plans, and one harness's misplaced case must fail that harness, not the
    # whole run.
    TEST_SPLIT_SCRIPT="$script" TEST_SPLIT_CASES=""
    [ "${1:-}" = --list ] || TEST_SPLIT_CASES="$(test_split_check_cases "$script")" || exit 2
    TEST_SPLIT_ONLY=""
    case "${1:-}" in
        --list)
            printf '%s\n' "$listed"
            exit 0
            ;;
        --only)
            [ "$#" -eq 2 ] || { echo "--only needs one comma-separated test list" >&2; exit 2; }
            [ -n "$2" ] || { echo "--only needs a nonempty test list" >&2; exit 2; }
            # EPOCHREALTIME is bash 5's; an older bash expands it to nothing,
            # which would time every group as zero. The runner, which reads the
            # times, always names its groups: refuse it rather than report a
            # lie. A whole run by hand works on any bash and prints no times.
            [ -n "${EPOCHREALTIME:-}" ] || { echo "$script: --only needs bash 5 or later (EPOCHREALTIME), running ${BASH_VERSION}" >&2; exit 2; }
            while IFS= read -r requested; do
                grep_in "$listed" -Fxq "$requested" || {
                    echo "unknown harness item: $requested" >&2
                    # WHAT THE SCRIPT LISTED, AND WHICH BYTES IT WAS READ
                    # FROM. A runner plans its chunks from an earlier --list
                    # of this same file, so an item it planned and this read
                    # does not list means the file changed between the two
                    # (seen once, 2026-10-03: build-frontend-harness#00 refused
                    # revision-staleness in 0.03s, not reproduced in 25,000
                    # runs). The listing and the content checksum say whether
                    # the script was rewritten under the run.
                    echo "$script lists: $(printf '%s\n' "$listed" | paste -sd, -); read as cksum $(cksum <"$script")" >&2
                    exit 2
                }
            done < <(printf '%s\n' "$2" | tr ',' '\n')
            TEST_SPLIT_ONLY=",$2,"
            ;;
        "") ;;
        *) echo "unknown harness argument: $1" >&2; exit 2 ;;
    esac
}

# test_split_check_cases SCRIPT: prints the cases SCRIPT defines, one a line, and
# fails, naming each one, when a case is in no group, in more than one, called
# twice with the same arguments, or defined more than once (bash keeps the last),
# or when a group's function is defined more than once. A definition is read when
# it begins its line; test_split_check_defined refuses one that does not.
test_split_check_cases() {
    awk -v script="$1" '
        function problem(text) { print script ": " text > "/dev/stderr"; bad = 1 }
        /^[ \t]*(function[ \t]+[A-Za-z_][A-Za-z0-9_]*|[A-Za-z_][A-Za-z0-9_]*[ \t]*\([ \t]*\))/ {
            name = $0
            sub(/^[ \t]*(function[ \t]+)?/, "", name); sub(/[^A-Za-z0-9_].*/, "", name)
            if (defined[name]++ == 0 && name ~ /^(t|test)_/) { cases[++n] = name; print name }
            if ($0 ~ /^[ \t]/) next
            fn = $0 ~ /\}[ \t]*$/ ? "" : name
            next
        }
        /^\}/ { fn = ""; next }
        fn != "" && $1 ~ /^(t|test)_/ {
            call = $0; sub(/[ \t]#.*/, "", call); gsub(/^[ \t]+|[ \t]+$/, "", call)
            if (alike[fn, call]++ == 1) repeated[$1] = call
            if (called[fn, $1]++ == 0) calls[fn] = calls[fn] " " $1
        }
        $1 == "test_split_run" { group[++g] = $2; runs[g] = $3 }
        END {
            for (i = 1; i <= g; i++) {
                if (defined[runs[i]] > 1 && !told[runs[i]]++) {
                    problem(runs[i] ", group " group[i] "\047s function, is defined " defined[runs[i]] " times, so only the last would run")
                }
                k = split(calls[runs[i]], names, " ")
                for (j = 1; j <= k; j++) {
                    in_groups[names[j]] = in_groups[names[j]] (count[names[j]]++ ? ", " : "") group[i]
                }
            }
            for (i = 1; i <= n; i++) {
                c = cases[i]
                if (defined[c] > 1) problem(c " is defined " defined[c] " times, so only the last would run")
                if (count[c] == 0) problem(c " is in no group, so no run would run it")
                if (count[c] > 1) problem(c " is in " count[c] " groups: " in_groups[c])
                if (c in repeated) problem("a group calls it twice alike: " repeated[c])
            }
            exit bad
        }' "$1"
}

# test_split_check_defined: refuses a case bash has defined and
# test_split_check_cases did not read (one defined after another command on its
# line, by eval, or under a name bash alone allows), which it could not have
# placed in a group. A sourced library's own test_split_* functions are no cases.
test_split_check_defined() {
    local name bad=0
    while read -r _ _ name; do
        case "$name" in
            test_split_*) continue ;;
            t_*|test_*) ;;
            *) continue ;;
        esac
        case $'\n'"$TEST_SPLIT_CASES"$'\n' in *$'\n'"$name"$'\n'*) continue ;; esac
        echo "$TEST_SPLIT_SCRIPT: $name is a case whose definition cannot be read; begin its line with it, and name it with letters, digits and underscores" >&2
        bad=1
    done < <(declare -F)
    return "$bad"
}

test_split_run() {
    local name="$1" fn="$2" start end us failed_before="${FAIL:-0}"
    shift 2
    # Once, before any group runs: by then the harness has defined its cases.
    if [ -z "${TEST_SPLIT_CHECKED:-}" ]; then
        test_split_check_defined || exit 2
        TEST_SPLIT_CHECKED=1
    fi
    case "$TEST_SPLIT_ONLY" in
        ""|*",$name,"*) ;;
        *) return 0 ;;
    esac
    if [ -z "${EPOCHREALTIME:-}" ]; then
        "$fn" "$@"
        return
    fi
    printf 'TESTRUN-START %s\n' "$name"
    # EPOCHREALTIME is seconds.microseconds with the locale's radix; dropping
    # every non-digit leaves whole microseconds.
    start="${EPOCHREALTIME//[!0-9]/}"
    "$fn" "$@"
    end="${EPOCHREALTIME//[!0-9]/}"
    us=$((10#$end - 10#$start))
    if [ "${FAIL:-0}" -ne "$failed_before" ]; then
        printf 'TESTRUN-FAILED %s\n' "$name"
    fi
    printf 'TESTRUN-ITEM %s %d.%06d\n' "$name" "$((us / 1000000))" "$((us % 1000000))"
}
