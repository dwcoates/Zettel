package gofault

import "strings"

// kindOf groups the operators by what they break.
func kindOf(op string) string {
	switch {
	case strings.HasPrefix(op, "SQL:"):
		return "queries"
	case strings.HasPrefix(op, "range:"), strings.HasPrefix(op, "loop:"), strings.HasSuffix(op, "= -> ="):
		return "repetition"
	case strings.HasPrefix(op, "remove"):
		return "statements"
	case op == "value -> zero", op == "call -> its argument", op == "zero a result", op == "constant -> 0", op == "0 -> 1", strings.HasPrefix(op, "literal"), strings.HasPrefix(op, "string"), strings.HasPrefix(op, `""`), op == "nil -> error", op == "flip constant":
		return "values"
	case op == "negate", op == "drop !", strings.HasPrefix(op, "&&"), strings.HasPrefix(op, "||"):
		return "conditions"
	}
	return "operators"
}

// Retired says this tool's predecessor could make the fault. Its choice is
// checked too, since tests were once proposed for removal on it.
func Retired(op string) bool {
	return kindOf(op) == "operators" || kindOf(op) == "conditions" && op != "negate" || op == "remove call" || op == "flip constant"
}
