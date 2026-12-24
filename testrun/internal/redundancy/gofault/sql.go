package gofault

import (
	"regexp"
	"strings"
)

// A query is code the Go operators cannot see into: it is one constant to
// them. sqlVariants breaks its clauses instead.

var sqlShape = regexp.MustCompile(`^\s*(SELECT|INSERT|UPDATE|DELETE|WITH|CREATE|ALTER|DROP|REPLACE)\s|\s(WHERE|AND|ORDER BY|GROUP BY|LEFT JOIN|JOIN|ON CONFLICT)\s`)

// maxSQLVariants bounds one constant's faults: a schema's whole DDL in one
// string would otherwise hold thousands.
const maxSQLVariants = 60

type sqlRule struct {
	op   string
	from *regexp.Regexp
	to   string
}

// Each rule's first group, when it has one, is kept as written.
var sqlRules = []sqlRule{
	{"AND -> OR", regexp.MustCompile(`\bAND\b`), "OR"},
	{"OR -> AND", regexp.MustCompile(`(\s)OR(\s+)(?:\w)`), ""},
	{"= -> !=", regexp.MustCompile(`((?:WHERE|AND|OR|ON|WHEN|NOT|\()\s*\(?\s*[\w.]+\s*)=(\s*)`), "${1}!=${2}"},
	{"!= -> =", regexp.MustCompile(`(!=|<>)`), "="},
	{"<= -> <", regexp.MustCompile(`<=`), "<"},
	{">= -> >", regexp.MustCompile(`>=`), ">"},
	{"< -> <=", regexp.MustCompile(`(\s)<(\s)`), "${1}<=${2}"},
	{"> -> >=", regexp.MustCompile(`(\s)>(\s)`), "${1}>=${2}"},
	{"IS NOT NULL -> IS NULL", regexp.MustCompile(`\bIS NOT NULL\b`), "IS NULL"},
	{"IS NULL -> IS NOT NULL", regexp.MustCompile(`\bIS NULL\b`), "IS NOT NULL"},
	{"drop NOT EXISTS's NOT", regexp.MustCompile(`\bNOT EXISTS\b(\s*\()`), "EXISTS${1}"},
	{"NOT IN -> IN", regexp.MustCompile(`\bNOT IN\b`), "IN"},
	{"DESC -> ASC", regexp.MustCompile(`\bDESC\b`), "ASC"},
	{"ASC -> DESC", regexp.MustCompile(`\bASC\b`), "DESC"},
	{"reverse ORDER BY", regexp.MustCompile(`(\bORDER BY\s+[\w.]+)(\s*(?:$|\)|,|LIMIT))`), "${1} DESC${2}"},
	{"drop DISTINCT", regexp.MustCompile(`\bDISTINCT\b`), ""},
	{"LEFT JOIN -> JOIN", regexp.MustCompile(`\bLEFT JOIN\b`), "JOIN"},
	{"MAX -> MIN", regexp.MustCompile(`\bMAX\(`), "MIN("},
	{"MIN -> MAX", regexp.MustCompile(`\bMIN\(`), "MAX("},
	{"drop OR IGNORE", regexp.MustCompile(`\bOR IGNORE\b`), ""},
	{"keep the conflicting value", regexp.MustCompile(`=\s*excluded\.(\w+)`), "= ${1}"},
	{"drop NOT NULL", regexp.MustCompile(`(\w\s+)NOT NULL\b`), "${1}"},
	{"drop UNIQUE", regexp.MustCompile(`\bUNIQUE INDEX\b`), "INDEX"},
	{"drop ON DELETE CASCADE", regexp.MustCompile(`\bON DELETE CASCADE\b`), ""},
}

type variant struct{ op, text string }

// sqlVariants are the broken forms of query, none when it is no SQL.
func sqlVariants(query string) []variant {
	if len(query) < 12 || !sqlShape.MatchString(query) {
		return nil
	}
	var out []variant
	for _, r := range sqlRules {
		for _, loc := range r.from.FindAllStringSubmatchIndex(query, -1) {
			if len(out) == maxSQLVariants {
				return out
			}
			var mutated string
			if r.op == "OR -> AND" {
				// INSERT OR IGNORE and ON CONFLICT's OR are no conditions.
				if strings.HasPrefix(strings.TrimSpace(query[loc[4]:]), "IGNORE") || strings.HasPrefix(strings.TrimSpace(query[loc[4]:]), "REPLACE") {
					continue
				}
				mutated = query[:loc[3]] + "AND" + query[loc[4]:]
			} else {
				mutated = query[:loc[0]] + string(r.from.ExpandString(nil, r.to, query, loc)) + query[loc[1]:]
			}
			if mutated != query {
				out = append(out, variant{op: "SQL: " + r.op, text: mutated})
			}
		}
	}
	return out
}
