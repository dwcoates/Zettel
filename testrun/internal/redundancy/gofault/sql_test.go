package gofault

import (
	"slices"
	"testing"
)

func TestSQLVariants(t *testing.T) {
	cases := []struct {
		name, query, op, want string
	}{
		{"a condition is negated", "SELECT a FROM t WHERE b = ?", "SQL: = -> !=", "SELECT a FROM t WHERE b != ?"},
		{"an inequality is turned", "SELECT a FROM t WHERE b != 1", "SQL: != -> =", "SELECT a FROM t WHERE b = 1"},
		{"a conjunction is loosened", "SELECT a FROM t WHERE b = ? AND c = ?", "SQL: AND -> OR", "SELECT a FROM t WHERE b = ? OR c = ?"},
		{"a disjunction is tightened", "SELECT a FROM t WHERE b = ? OR c = ?", "SQL: OR -> AND", "SELECT a FROM t WHERE b = ? AND c = ?"},
		{"a boundary moves", "SELECT a FROM t WHERE b < ?", "SQL: < -> <=", "SELECT a FROM t WHERE b <= ?"},
		{"an inclusive boundary moves", "SELECT a FROM t WHERE b >= ?", "SQL: >= -> >", "SELECT a FROM t WHERE b > ?"},
		{"a null check is turned", "SELECT a FROM t WHERE b IS NULL", "SQL: IS NULL -> IS NOT NULL", "SELECT a FROM t WHERE b IS NOT NULL"},
		{"an order is reversed", "SELECT a FROM t ORDER BY b", "SQL: reverse ORDER BY", "SELECT a FROM t ORDER BY b DESC"},
		{"a named order is reversed", "SELECT a FROM t ORDER BY b DESC", "SQL: DESC -> ASC", "SELECT a FROM t ORDER BY b ASC"},
		{"an outer join becomes inner", "SELECT a FROM t LEFT JOIN u ON t.i = u.i", "SQL: LEFT JOIN -> JOIN", "SELECT a FROM t JOIN u ON t.i = u.i"},
		{"an upsert keeps the old value", "INSERT INTO t (a, b) VALUES (?, ?) ON CONFLICT (a) DO UPDATE SET b = excluded.b", "SQL: keep the conflicting value", "INSERT INTO t (a, b) VALUES (?, ?) ON CONFLICT (a) DO UPDATE SET b = b"},
		{"a column loses its constraint", "CREATE TABLE t (a TEXT NOT NULL)", "SQL: drop NOT NULL", "CREATE TABLE t (a TEXT )"},
		{"an insert stops ignoring", "INSERT OR IGNORE INTO t (a) VALUES (?)", "SQL: drop OR IGNORE", "INSERT  INTO t (a) VALUES (?)"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			got := sqlVariants(tc.query)

			// Assert
			if !slices.Contains(got, variant{op: tc.op, text: tc.want}) {
				t.Fatalf("sqlVariants(%q) = %q, want one %q giving %q", tc.query, got, tc.op, tc.want)
			}
		})
	}
}

func TestSQLVariantsLeavesWhatIsNoQueryAlone(t *testing.T) {
	for _, s := range []string{"", "SELECT", "a branch and its parent", "wait for this OR that"} {
		if got := sqlVariants(s); len(got) != 0 {
			t.Errorf("sqlVariants(%q) = %q, want none", s, got)
		}
	}
}

// INSERT OR IGNORE's OR is no condition: AND there would not parse, a fault
// every test reaching the query catches.
func TestSQLVariantsNeverTurnsInsertOrIgnore(t *testing.T) {
	for _, v := range sqlVariants("INSERT OR IGNORE INTO t (a) VALUES (?)") {
		if v.op == "SQL: OR -> AND" {
			t.Fatalf("a variant reads %q", v.text)
		}
	}
}
