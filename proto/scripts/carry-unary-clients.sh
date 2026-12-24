#!/usr/bin/env bash
#
# carry-unary-clients.sh DIR — rewrite the Connect clients protoc-gen-connect-go
# wrote under DIR so that every unary call goes through one shared client
# (proto/helpers/go/carry, which says why). `make go` runs it on what it has
# just generated.
#
# A client of a streaming rpc is left as it is. Everything else a generated file
# holds is left as it is too: only the unary clients' fields and constructors
# change, and the import they need is added.
#
# A FILE THIS CANNOT REWRITE WHOLE FAILS THE GENERATION. Each unary method must
# have exactly one field and one constructor rewritten, so a generator that
# spells them differently is an error here and never a client left out. A file
# already rewritten, one whose .proto is gone, passes unchanged.
set -euo pipefail

if [ "$#" -ne 1 ] || [ ! -d "$1" ]; then
    printf 'carry-unary-clients: usage: carry-unary-clients.sh DIR\n' >&2
    exit 2
fi

# Read twice: the first pass learns which client's fields call unary, the
# second rewrites those.
rewrite='
BEGIN { import = "\tcarry \"zettel/protohelpers/carry\"" }
function field(line) { sub(/^\t+/, "", line); sub(/[: ].*/, "", line); return line }
NR == FNR {
    if (match($0, /^func \(c \*[A-Za-z0-9_]+\)/)) client = substr($0, 10, RLENGTH - 10)
    if (match($0, /^\treturn c\.[A-Za-z0-9_]+\.CallUnary\(/)) {
        unary[client "." substr($0, 11, RLENGTH - 21)] = 1
        methods++
    }
    if ($0 ~ /^\t([a-z0-9]+ )?"zettel\/proto\//) lastImport = FNR
    if ($0 == import) carried = 1
    next
}
/^type [A-Za-z0-9_]+ struct \{/ { client = $2 }
/^\treturn &[A-Za-z0-9_]+\{/ { client = $2; sub(/^&/, "", client); sub(/\{.*/, "", client) }
/^\t[A-Za-z0-9_]+ +\*(connect|carry)\.Client\[/ && ((client "." field($0)) in unary) {
    sub(/\*connect\.Client\[/, "*carry.Client["); fields++
}
/^\t\t[A-Za-z0-9_]+: +(connect|carry)\.NewClient\[/ && ((client "." field($0)) in unary) {
    sub(/connect\.NewClient\[/, "carry.NewClient["); constructors++
}
{ print }
methods && !carried && FNR == lastImport { print import }
END {
    if (fields != methods || constructors != methods || (methods && !lastImport)) {
        printf "carry-unary-clients: %s has %d unary methods, but %d fields and %d constructors of theirs were found\n", FILENAME, methods, fields, constructors > "/dev/stderr"
        exit 1
    }
}
'
fresh="$(mktemp "${TMPDIR:-/tmp}/zettel-carry-unary.XXXXXX")"
trap 'rm -f "$fresh"' EXIT
while IFS= read -r file; do
    awk "$rewrite" "$file" "$file" > "$fresh"
    cat "$fresh" > "$file"
done < <(find "$1" -name '*.connect.go' | sort)
