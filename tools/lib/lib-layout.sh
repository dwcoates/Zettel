#!/usr/bin/env bash

# lib-layout.sh — where Zettel's own files stand in its checkout.
#
# The shell's one resolver of src/proto/vocab/layout.json's contract, which the
# other runtimes' resolvers are asserted against too. .zettel/layout.json names
# each location; .zettel/installed.json, when there is one, names where the
# built artifacts are installed, which is not where the layout names them
# between a landing that moves them and the end of its deploy.
#
# Nothing here has a default: a missing or malformed file, or a missing entry,
# is said on stderr, naming the file, and returns non-zero. A caller under
# `set -e` assigns an answer on a line of its own, so a refusal ends the script.
#
# This file sources nothing. It needs jq.

ZETTEL_LAYOUT_FILE=.zettel/layout.json
ZETTEL_INSTALLED_FILE=.zettel/installed.json

# The one clean form of a path inside the checkout.
ZETTEL_LAYOUT_CLEAN='def clean:
  if type != "string" then error("the entry is not a string")
  elif . == "" or (split("/") | any(. == "" or . == "." or . == "..")) then
    error("\"\(.)\" is not a clean path relative to the repository root")
  else . end;'

# zettel_layout_read FILE FILTER [JQ-ARGUMENT...]: FILTER over FILE's one JSON
# object, its answer a clean path.
zettel_layout_read() {
    local file="$1" filter="$2" out
    shift 2
    if ! out="$(jq -er -s "$@" "$ZETTEL_LAYOUT_CLEAN"'
        if length != 1 or (.[0] | type) != "object" then error("not a JSON object") else .[0] end
        | '"$filter"' | clean' "$file" 2>&1)"; then
        echo "lib-layout: $file: $out" >&2
        return 1
    fi
    printf '%s\n' "$out"
}

# zettel_layout_path ROOT GROUP NAME: the absolute path of GROUP's NAME in
# ROOT's layout. GROUP is sources or artifacts.
zettel_layout_path() {
    local rel
    rel="$(zettel_layout_read "$1/$ZETTEL_LAYOUT_FILE" '
        if (.[$group] | type) != "object" then error("no \($group) object")
        elif (.[$group] | has($name) | not) then error("no \($name) entry")
        else .[$group][$name] end' --arg group "$2" --arg name "$3")" || return 1
    printf '%s\n' "$1/$rel"
}

# zettel_source ROOT NAME: where source NAME stands, asked at each use.
zettel_source() { zettel_layout_path "$1" sources "$2"; }

# zettel_installed ROOT ARTIFACT: where ARTIFACT (daemon, shim or webapp) is
# installed: the record's answer when there is one, else the layout's.
zettel_installed() {
    local rel record="$1/$ZETTEL_INSTALLED_FILE"
    if [ ! -e "$record" ]; then
        zettel_layout_path "$1" artifacts "$2"
        return
    fi
    rel="$(zettel_layout_read "$record" '
        if has($name) | not then error("no \($name) entry") else .[$name] end' --arg name "$2")" || return 1
    printf '%s\n' "$1/$rel"
}

# zettel_record_installed ROOT ARTIFACT...: record that each ARTIFACT now
# stands where ROOT's layout names it, as a build in place leaves it. The
# others keep their recorded places.
zettel_record_installed() {
    local root="$1" name at record="$1/$ZETTEL_INSTALLED_FILE" places=()
    shift
    for name in daemon shim webapp; do
        case " $* " in
            *" $name "*) at="$(zettel_layout_path "$root" artifacts "$name")" || return 1 ;;
            *) at="$(zettel_installed "$root" "$name")" || return 1 ;;
        esac
        places+=(--arg "$name" "${at#"$root"/}")
    done
    local scratch="$root/.zettel/.installed.json.$$"
    jq -n "${places[@]}" '{daemon: $daemon, shim: $shim, webapp: $webapp}' >"$scratch" || return 1
    mv -f "$scratch" "$record"
}
