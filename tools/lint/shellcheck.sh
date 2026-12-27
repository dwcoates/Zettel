#!/usr/bin/env bash
# The shell scripts' lint gate: shellcheck, at warning severity, over every
# shell script of the repository. Exits 1 when shellcheck reports anything, so a
# new warning fails the `shellcheck` suite instead of landing.
#
#   tools/lint/shellcheck.sh                check every script
#   tools/lint/shellcheck.sh --roots        print the roots it reads, relative to the
#                                    repository root; the roster's Sources for
#                                    the suite declares exactly these
#
# The suite gives each script a verdict of its own, by the protocol of the test
# runner's split harnesses:
#   tools/lint/shellcheck.sh --list         print the scripts it checks, one per line,
#                                    relative to the repository root
#   tools/lint/shellcheck.sh --only F[,F]   check these alone, and end each with the
#                                    runner's line `TESTRUN-ITEM <file> <seconds>`
# A script that fails prints `FAIL: <file>`, the harnesses' failure line.
#
# A SOURCED FILE THAT WAS NOT FOLLOWED FAILS THE SCRIPT. The runner keys each
# script on the files it sources and refuses it every other, and shellcheck
# checks less where it cannot read one, saying so only in a note. A file that is
# not to be followed says so with `# shellcheck source=/dev/null`.
#
# A script is a file named *.sh, or a file in a bin/ or a hooks directory, no
# *.md among them, whose first line is a sh or bash shebang. node_modules trees
# are not the repository's own, so the walk skips them, and it never descends
# into another checkout: .claude/worktrees, where Claude Code keeps whole copies of the
# repository, or any directory holding a .git of its own.
set -euo pipefail

REPO_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"

ROOTS=(
    bin/
    tools/
    src/emacs/
    src/proto/scripts/
    skills/
    src/tree-sitter-tldr/
    wifi-helper/
    src/services/wifi/helper/
    src/shim/claude/test/integration-support/
    .githooks/
    .claude/
)

# is_script FILE: whether FILE is a shell script this gate checks.
is_script() {
    case "$1" in
        *.sh) return 0 ;;
        # Documentation, whatever directory it is in: the suite may not read it
        # (testrun's roster.Reuse.Markdown).
        *.md) return 1 ;;
    esac
    case "$1" in
        */bin/* | */tools/* | */.githooks/*) sed -n 1p "$1" | grep -E '^#!.*[/ ](ba)?sh( |$)' >/dev/null ;;
        *) return 1 ;;
    esac
}

files() {
    local root dir file
    for root in "${ROOTS[@]}"; do
        dir="$REPO_DIR/$root"
        [ -d "$dir" ] || {
            printf 'shellcheck.sh: the root %s (%s) is not a directory\n' "$root" "$dir" >&2
            return 1
        }
        while IFS= read -r file; do
            if is_script "$file"; then
                printf '%s\n' "${file#"$REPO_DIR"/}"
            fi
        done < <(find "$dir" \( -name node_modules -o -path "$REPO_DIR/.claude/worktrees" \) -prune \
            -o -type d ! -path "$dir" -exec test -e '{}/.git' \; -prune \
            -o -type f -print)
    done | sort -u
}

# in_roots FILE: whether FILE, relative to the repository root, lies in one of
# the roots.
in_roots() {
    local root
    for root in "${ROOTS[@]}"; do
        case "$1" in *../*) return 1 ;; "$root"*) return 0 ;; esac
    done
    return 1
}

# is_another PATH FILE: whether PATH, as a finding names it, is a file of the
# repository other than FILE. One that is not told to be in the repository is no
# such file, so its finding is reported.
is_another() {
    case "$1" in /* | \"*) return 1 ;; *) [ "$1" != "$2" ] ;; esac
}

# check FILE: shellcheck's warnings about FILE, and every source it did not
# follow, printed. Fails when there are any.
#
# -a names a source that a sourced file did not have followed, which shellcheck
# leaves out otherwise. A sourced file's other findings are left to its own
# check. No settings file is read, since no key holds one.
#
# WHERE A SOURCED FILE IS LOOKED FOR is the script's own directory, then
# tools/lib/, where the libraries source each other (-P; the runner's scan looks in the same
# order: reuse.findSourced). shellcheck looks in its working directory before
# either, so it runs in /, where no name a script here sources leads: from the
# repository, ../bin/lib.sh would be a file beside the checkout.
check() {
    local script="$1" prefix="$REPO_DIR/" report line rc=0 bad=0 findings=0
    local finding='^([^:]+):[0-9]+:[0-9]+: (note|warning|error): .*\[SC([0-9]+)\]$'
    # Wherever it is on its line: one after `then` or `{` holds too. Read as bytes,
    # since a line that is no UTF-8 matches nothing otherwise.
    if LC_ALL=C grep -anE '#[[:space:]]*shellcheck[[:space:]](.*[[:space:]])?disable=[^[:space:]]*(all|109[01]|-)' "$script"; then
        printf '%s: the line above hides a source that is not followed (SC1090, SC1091); name each code it means, and give the source as # shellcheck source=\n' "$script"
        bad=1
    fi
    report="$(cd / && SHELLCHECK_OPTS='' shellcheck --norc -a -x -P SCRIPTDIR -P "$REPO_DIR/tools/lib" -S info -f gcc -- "$REPO_DIR/$script" 2>&1)" || rc=$?
    while IFS= read -r line; do
        if [ -z "$line" ]; then continue; fi
        # Bash 3.2 misreads a quoted pattern holding a "/", so it is a variable, and
        # takes a minute over a whole report of 50 KB, so it is done by line.
        line="${line//"$prefix"/}"
        if [[ "$line" =~ $finding ]]; then
            findings=$((findings + 1))
            case "${BASH_REMATCH[3]}" in
                1091) line="$line: is it there, and named so that the runner can tell (# shellcheck source=)?" ;;
                *) if [ "${BASH_REMATCH[2]}" = note ] || is_another "${BASH_REMATCH[1]}" "$script"; then continue; fi ;;
            esac
        fi
        printf '%s\n' "$line"
        bad=1
    done < <(printf '%s\n' "$report")
    # 1 is findings, whose severity the lines say. More, or 1 with no finding
    # read, is a check nothing here knows the answer of.
    if [ "$rc" -gt 1 ] || { [ "$rc" -eq 1 ] && [ "$findings" -eq 0 ]; }; then
        printf '%s: shellcheck exited %d\n' "$script" "$rc"
        bad=1
    fi
    if [ "$bad" -eq 1 ]; then printf 'FAIL: %s\n' "$script"; fi
    return "$bad"
}

require_shellcheck() {
    command -v shellcheck >/dev/null || {
        printf 'shellcheck.sh: shellcheck is not installed; the zettel-install skill installs it\n' >&2
        exit 1
    }
}

scripts=()
ITEMS=0
case "${1:-}" in
    --roots)
        printf '%s\n' "${ROOTS[@]}"
        exit 0
        ;;
    --list)
        files
        exit 0
        ;;
    --only)
        require_shellcheck
        [ "$#" -eq 2 ] && [ -n "$2" ] || {
            printf 'shellcheck.sh: --only needs one comma-separated list of scripts\n' >&2
            exit 2
        }
        # THE ROOTS ARE NOT WALKED HERE: a script's check is confined to what it
        # reads, which no walk is.
        while IFS= read -r script; do
            in_roots "$script" && [ -f "$REPO_DIR/$script" ] && is_script "$REPO_DIR/$script" || {
                printf 'shellcheck.sh: %s is no script it checks\n' "$script" >&2
                exit 2
            }
            scripts+=("$script")
        done < <(printf '%s\n' "$2" | tr , '\n')
        ITEMS=1
        ;;
    "")
        require_shellcheck
        list="$(files)"
        while IFS= read -r script; do scripts+=("$script"); done < <(printf '%s\n' "$list")
        if [ -z "${scripts[0]}" ]; then
            printf 'shellcheck.sh: found no script under %s\n' "${ROOTS[*]}" >&2
            exit 1
        fi
        ;;
    *)
        printf 'usage: %s [--roots|--list|--only FILE[,FILE]]\n' "$0" >&2
        exit 2
        ;;
esac

cd "$REPO_DIR"
status=0
for script in "${scripts[@]}"; do
    if [ "$ITEMS" -eq 1 ]; then
        TIMEFORMAT="TESTRUN-ITEM $script %3R"
        { time check "$script" || status=1; } 2>&1
    else
        check "$script" || status=1
    fi
done
if [ "$status" -eq 0 ]; then
    printf 'shellcheck.sh: %d scripts are clean\n' "${#scripts[@]}"
else
    printf 'shellcheck.sh: shellcheck reported the warnings above; fix each script\n' >&2
fi
exit "$status"
