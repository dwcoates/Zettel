package goprune

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// rowCases are bodies of TestA with rows a and b_c, and what each is without
// b_c. want is "" where nothing tells b_c's place.
var rowCases = []struct {
	name, body, want string
	// lines are what b_c takes.
	lines int
}{
	{"fields in order", "\tfor _, tc := range []row{\n\t\t{\"a\", 1},\n\t\t{\"b c\",\n\t\t\t2}, // why\n\t} {\n\t\trun(t, tc)\n\t}\n",
		"\tfor _, tc := range []row{\n\t\t{\"a\", 1},\n\t} {\n\t\trun(t, tc)\n\t}\n", 2},
	{"fields by name, the name not first", "\tuse([]row{\n\t\t{of: \"b c\", name: \"a\"},\n\t\t// b c\n\t\t// is odd.\n\t\t{of: \"a\", name: \"b c\"},\n\t})\n",
		"\tuse([]row{\n\t\t{of: \"b c\", name: \"a\"},\n\t})\n", 3},
	{"braces that touch", "\tuse([]row{{\n\t\tname: \"b c\",\n\t}, {\n\t\tname: \"a\",\n\t}})\n", "\tuse([]row{{\n\t\tname: \"a\",\n\t}})\n", 2},
	{"braces that touch, the last", "\tuse([]*row{{\n\t\tname: \"a\",\n\t}, {\n\t\tname: \"b c\",\n\t}})\n", "\tuse([]*row{{\n\t\tname: \"a\",\n\t}})\n", 2},
	{"on a line with others", "\tuse([]string{\"a\", \"b c\", \"d\"})\n", "\tuse([]string{\"a\", \"d\"})\n", 0},
	{"the key of a map", "\tuse(map[string]row{\n\t\t\"a\":   {\"b c\"},\n\t\t\"b c\": {\"a\"},\n\t})\n", "\tuse(map[string]row{\n\t\t\"a\": {\"b c\"},\n\t})\n", 1},
	{"behind a pointer", "\tuse([]*row{\n\t\t&row{\"a\"},\n\t\t&row{\"b c\"},\n\t})\n", "\tuse([]*row{\n\t\t&row{\"a\"},\n\t})\n", 1},
	{"a row's own list is no table", "\tuse([]row{\n\t\t{\"a\", []string{\"b c\"}},\n\t\t{\"b c\", nil},\n\t})\n", "\tuse([]row{\n\t\t{\"a\", []string{\"b c\"}},\n\t})\n", 1},
	{"written out", "\tt.Run(\"a\", func(t *testing.T) {\n\t\tuse(1)\n\t})\n\n\tt.Run(\"b c\", func(t *testing.T) {\n\t\tuse(2)\n\t})\n\tuse(3)\n",
		"\tt.Run(\"a\", func(t *testing.T) {\n\t\tuse(1)\n\t})\n\n\tuse(3)\n", 3},
	{"through a helper", "\tcheck(t, \"a\", 1)\n\tcheck(t, \"b c\", 2)\n", "\tcheck(t, \"a\", 1)\n", 1},
	{"in a branch", "\tswitch {\n\tcase x:\n\t\tcheck(t, \"a\", 1)\n\t\tcheck(t, \"b c\", 2)\n\t}\n", "\tswitch {\n\tcase x:\n\t\tcheck(t, \"a\", 1)\n\t}\n", 1},
	{"with the locals only it used", "\tone := make1()\n\t// two is b c's.\n\ttwo := make1(one)\n\tvar three = two\n\tboth := 1\n\tuse([]row{\n\t\t{\"a\", both},\n\t\t{\"b c\", both + three},\n\t})\n",
		"\tboth := 1\n\tuse([]row{\n\t\t{\"a\", both},\n\t})\n", 1},
	{"a local it shares a line with stays", "\tone, two := 1, 2\n\tuse([]row{\n\t\t{\"a\", one},\n\t\t{\"b c\", two},\n\t})\n", "\tone, two := 1, 2\n\tuse([]row{\n\t\t{\"a\", one},\n\t})\n", 1},
	{"a field of a local's name is no use of it", "\tone, two := 1, 2\n\twant := 3\n\tuse([]row{\n\t\t{name: \"a\", want: one},\n\t\t{name: \"b c\", want: two + want},\n\t})\n",
		"\tone, two := 1, 2\n\tuse([]row{\n\t\t{name: \"a\", want: one},\n\t})\n", 1},
	{"a comment before its comma goes with it", "\tuse([]string{\"a\", \"b c\" /* odd */, \"d\"})\n", "\tuse([]string{\"a\", \"d\"})\n", 0},
	{"a comment beside the row before it stays", "\tuse([]row{\n\t\t{\"a\"}, // a's\n\t\t{\"b c\"},\n\t})\n", "\tuse([]row{\n\t\t{\"a\"}, // a's\n\t})\n", 1},

	{name: "named twice", body: "\tuse([]row{{\"a\"}, {\"b c\"}, {\"b c\"}})\n"},
	{name: "a table and one written out", body: "\tuse([]string{\"a\", \"b c\"})\n\tcheck(t, \"b c\")\n"},
	{name: "a name made on the way", body: "\tuse([]row{{\"b\" + \" c\"}})\n"},
	{name: "another test's rows", body: "\tt.Run(\"a\", func(t *testing.T) {\n\t\tt.Run(\"b c\", nil)\n\t})\n"},
	{name: "the fields of one value", body: "\tuse(row{\"a\", \"b c\"})\n"},
}

func rowSource(body string) string {
	return "package shop\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) {\n" + body + "}\n"
}

func TestPruneTakesARow(t *testing.T) {
	for _, tc := range rowCases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			dir := pkg(t, map[string]string{"a_test.go": rowSource(tc.body)})

			// Act
			r, err := Prune(dir, []string{"TestA/b_c", "TestA/b_c"})

			// Assert
			if tc.want == "" {
				if err == nil || !strings.Contains(err.Error(), "a_test.go: no one place holds its row TestA/b_c") {
					t.Fatalf("err = %v, want one naming the row", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := string(r.Files[filepath.Join(dir, "a_test.go")]); got != rowSource(tc.want) {
				t.Errorf("it is\n%s\nwant\n%s", got, rowSource(tc.want))
			}
			if want := strings.Count(tc.body, "\n") - strings.Count(tc.want, "\n"); r.Rows != 1 || r.Tests != 0 || r.Lines != want {
				t.Errorf("%d rows, %d tests and %d lines gone, want 1, 0 and %d", r.Rows, r.Tests, r.Lines, want)
			}
		})
	}
}

func TestRows(t *testing.T) {
	for _, tc := range rowCases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			path := filepath.Join(pkg(t, map[string]string{"a_test.go": rowSource(tc.body)}), "a_test.go")

			// Act
			lines, err := Rows(path, "TestA", []string{"TestA/b_c", "TestA/made"})

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			got, can := lines["TestA/b_c"]
			if _, made := lines["TestA/made"]; made || can != (tc.want != "") || got != tc.lines {
				t.Fatalf("lines %v, want b_c's to be %d", lines, tc.lines)
			}
		})
	}
}

func TestRowsRefuses(t *testing.T) {
	// Arrange
	dir := pkg(t, map[string]string{"a_test.go": rowSource(""), "bad_test.go": "package"})

	for file, want := range map[string]string{"gone_test.go": "gone_test.go", "bad_test.go": "bad_test.go", "a_test.go": "no such test: TestB"} {
		// Act
		_, err := Rows(filepath.Join(dir, file), "TestB", nil)

		// Assert
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("rows of %s: %v, want %q", file, err, want)
		}
	}
}

// WHAT ONLY A ROW USED goes with it, and what the rest of its test uses stays.
func TestPruneTakesARowsHelpersAndImports(t *testing.T) {
	// Arrange
	dir := pkg(t, map[string]string{
		"a_test.go": "package shop\n\nimport (\n\t\"net\"\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestA(t *testing.T) {\n\tuse([]row{\n\t\t{\"a\", os.Args, one()},\n\t\t{\"b\", net.IPv4len, two()},\n\t})\n}\n",
		"b_test.go": "package shop\n\nfunc use([]row) {}\n\ntype row struct{}\n\nfunc one() {}\n\nfunc two() {}\n",
	})

	// Act
	r, err := Prune(dir, []string{"TestA/b"})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	a, b := string(r.Files[filepath.Join(dir, "a_test.go")]), string(r.Files[filepath.Join(dir, "b_test.go")])
	if strings.Contains(a, "net") || !strings.Contains(a, "\"os\"") || !slices.Equal(r.Helpers, []string{"b_test.go: two"}) || strings.Contains(b, "two") || !strings.Contains(b, "one") {
		t.Fatalf("helpers %q gone, leaving\n%s\n%s", r.Helpers, a, b)
	}
}

func TestPruneTakesRowsBesideTests(t *testing.T) {
	// Arrange
	dir := pkg(t, map[string]string{"a_test.go": rowSource("\tcheck(t, \"a\")\n\tcheck(t, \"b\")\n") + "\nfunc TestB(t *testing.T) {}\n"})

	// Act
	r, err := Prune(dir, []string{"TestB", "TestA/a"})

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if got := string(r.Files[filepath.Join(dir, "a_test.go")]); got != rowSource("\tcheck(t, \"b\")\n") || r.Tests != 1 || r.Rows != 1 {
		t.Fatalf("%d tests and %d rows gone, leaving\n%s", r.Tests, r.Rows, got)
	}
}

func TestPruneRefusesRows(t *testing.T) {
	cases := []struct {
		name string
		gone []string
		want string
	}{
		{"of a test the package does not hold", []string{"TestB/a"}, "holds no such test: TestB"},
		{"of a test that goes whole", []string{"TestA", "TestA/a"}, "TestA is to go whole, and a row of it too"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			dir := pkg(t, map[string]string{"a_test.go": rowSource("\tcheck(t, \"a\")\n")})

			// Act
			_, err := Prune(dir, tc.gone)

			// Assert
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want one saying %q", err, tc.want)
			}
		})
	}
}

func TestSubtestName(t *testing.T) {
	for in, want := range map[string]string{"a b\tc": "a_b_c", "a\x00b": `a\x00b`, "é/x": "é/x"} {
		// Act
		got := subtestName(in)

		// Assert
		if got != want {
			t.Errorf("%q is %q, want %q", in, got, want)
		}
	}
}
