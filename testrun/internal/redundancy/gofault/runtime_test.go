package gofault

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

func fixtureProgram(t *testing.T) built {
	t.Helper()
	b, err := program()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// id is the one fault of a function with an operator.
func (b built) id(t *testing.T, fn, op string) int {
	t.Helper()
	found := 0
	for _, f := range b.schema.Faults {
		if f.Func == fn && f.Op == op {
			if found != 0 {
				t.Fatalf("%s holds several %q", fn, op)
			}
			found = f.ID
		}
	}
	if found == 0 {
		t.Fatalf("%s holds no %q", fn, op)
	}
	return found
}

func read(t *testing.T, j string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(j), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

// EACH FAULT CHANGES WHAT ITS FUNCTION ANSWERS AND NOTHING ELSE.
func TestAnActiveFaultChangesItsOwnSiteAlone(t *testing.T) {
	b := fixtureProgram(t)
	original, err := b.answers(t)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct{ fn, op, before, after string }{
		{"less", "< -> <=", `false`, `true`},
		{"less", "negate <", `false`, `true`},
		{"both", "&& -> ||", `false`, `true`},
		{"either", "|| -> &&", `true`, `false`},
		{"not", "drop !", `false`, `true`},
		{"sum", "+ -> -", `5`, `-1`},
		{"join", "drop the right operand", `"ab"`, `"a"`},
		{"bits", "| <-> &", `7`, `2`},
		{"rem", "% -> *", `3`, `28`},
		{"build", `string -> ""`, `{"Name":"n","Level":3}`, `{"Name":"","Level":3}`},
		{"build", "constant -> 0", `{"Name":"n","Level":3}`, `{"Name":"n","Level":0}`},
		{"count", "literal -> 0", `7`, `0`},
		{"count", "literal + 1", `7`, `8`},
		{"none", "0 -> 1", `0`, `1`},
		{"assign", "remove =", `"after"`, `"before"`},
		{"fails", "nil -> error", `"none"`, `"zettelmut: injected failure"`},
		{"passes", "value -> zero", `"real"`, `"none"`},
		{"parsed", "zero a result", `7`, `0`},
		{"said", "level Error -> Warn", `["error lost"]`, `["warn lost"]`},
		{"said", "remove call", `["error lost"]`, `null`},
		{"query", "SQL: = -> !=", `"SELECT a FROM t WHERE b = ?"`, `"SELECT a FROM t WHERE b != ?"`},
		{"early", "remove return", `""`, `"went on"`},
		{"total", "+= -> =", `6`, `3`},
		{"total", "range: only the first", `6`, `3`},
		{"names", "range: only the first", `2`, `1`},
		{"turns", "loop: only once", `"xxx"`, `"x"`},
		{"trimmed", "call -> its argument", `"a"`, `" a"`},
		{"trimmedCall", "call -> its argument", `"a"`, `" a"`},
		{"grown", "call -> its argument", `[1,2]`, `[1]`},
	}
	for _, tc := range cases {
		t.Run(tc.fn+" "+tc.op, func(t *testing.T) {
			// Arrange
			want := map[string]any{}
			for k, v := range original {
				want[k] = v
			}
			if !reflect.DeepEqual(original[tc.fn], read(t, tc.before)) {
				t.Fatalf("with no fault %s answers %v, want %s", tc.fn, original[tc.fn], tc.before)
			}
			want[tc.fn] = read(t, tc.after)

			// Act
			got, err := b.answers(t, EnvMutant+"="+strconv.Itoa(b.id(t, tc.fn, tc.op)))

			// Assert
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("answers %v (%v), want %v", got, err, want)
			}
		})
	}
}

func TestSeveralFaultsAreActiveAtOnce(t *testing.T) {
	// Arrange
	b := fixtureProgram(t)
	ids := fmt.Sprintf("%d,%d,%d", b.id(t, "sum", "+ -> -"), b.id(t, "count", "literal + 1"), b.id(t, "query", "SQL: = -> !="))

	// Act
	got, err := b.answers(t, EnvMutant+"="+ids)

	// Assert
	if err != nil || got["sum"] != -1.0 || got["count"] != 8.0 || got["query"] != "SELECT a FROM t WHERE b != ?" || got["less"] != false {
		t.Fatalf("answers %v (%v)", got, err)
	}
}

func TestAFaultTheSchemaDoesNotHoldIsRefused(t *testing.T) {
	b := fixtureProgram(t)
	for _, v := range []string{"0", "x", "1,", strconv.Itoa(len(b.schema.Faults) + 1)} {
		if _, err := b.answers(t, EnvMutant+"="+v); err == nil || !strings.Contains(err.Error(), "does not name faults") {
			t.Errorf("%s=%q: %v, want a refusal", EnvMutant, v, err)
		}
	}
}

func TestAFaultThatAllocatesWithoutEndIsStopped(t *testing.T) {
	// Arrange: with no element ever dropped, the loop's condition stays true.
	b := fixtureProgram(t)

	// Act
	_, err := b.answers(t, EnvMutant+"="+strconv.Itoa(b.id(t, "grow", "negate <=")))

	// Assert
	if err == nil || !strings.Contains(err.Error(), "allocates without end") {
		t.Fatalf("the process ended with %v", err)
	}
}

// A TRACE SAYS WHAT RAN AND WHAT WOULD HAVE CHANGED.
func TestTrace(t *testing.T) {
	// Arrange
	b := fixtureProgram(t)
	dir := t.TempDir()

	// Act
	_, err := b.answers(t, EnvTrace+"="+dir)
	files, globErr := filepath.Glob(filepath.Join(dir, "*.trace"))

	// Assert
	if err != nil || globErr != nil || len(files) != 1 {
		t.Fatalf("traces %v (%v, %v), want one", files, err, globErr)
	}
	raw, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	n := len(b.schema.Faults)
	if len(raw) != 2*(n+1) {
		t.Fatalf("the trace holds %d bytes, want %d", len(raw), 2*(n+1))
	}
	for _, tc := range []struct {
		fn, op           string
		reached, changed byte
	}{
		{"less", "< -> <=", 1, 1},
		{"logger.Warn", "drop the right operand", 0, 0},
		{"both", "&& -> ||", 1, 1},
		{"message", "negate ==", 1, 1},
		{"agree", "&& -> ||", 1, 0},
		{"asks", "&& -> ||", 1, 1},
		{"dies", "|| -> &&", 1, 1},
		{"copied", "call -> its argument", 1, 1},
		{"kept", "call -> its argument", 1, 0},
		{"total", "range: only the first", 1, 1},
		{"turns", "loop: only once", 1, 1},
		{"grow", "loop: only once", 0, 0},
	} {
		id := b.id(t, tc.fn, tc.op)
		if raw[id] != tc.reached || raw[n+1+id] != tc.changed {
			t.Errorf("%s %q traced reached %d changed %d, want %d %d", tc.fn, tc.op, raw[id], raw[n+1+id], tc.reached, tc.changed)
		}
	}
}
