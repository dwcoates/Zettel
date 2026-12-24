package procmetrics

import (
	"math"
	"testing"
)

func TestLedgerSettle(t *testing.T) {
	unsampled := Group{Process: ProcessDaemonTools, Tool: ToolUnsampled}
	tests := Group{Process: ProcessDaemonTools, Tool: ToolTests}
	git := Group{Process: ProcessDaemonTools, Tool: ToolGit}
	type owed struct {
		group   Group
		seconds float64
	}
	cases := []struct {
		name   string
		owed   []owed
		growth float64
		want   map[Group]float64
	}{
		{name: "nothing owed: all of it is unsampled", growth: 3, want: map[Group]float64{unsampled: 3}},
		{name: "no growth is nothing new"},
		{name: "time that fell is no growth", growth: -1},
		{name: "exactly what was counted is not new", owed: []owed{{tests, 4}}, growth: 4},
		{name: "less than was counted is not new", owed: []owed{{tests, 4}}, growth: 1},
		{name: "a child's last stretch is its own group's", owed: []owed{{tests, 4}}, growth: 5, want: map[Group]float64{tests: 1}},
		{name: "one group's children are owed together", owed: []owed{{tests, 4}, {tests, 10}}, growth: 16, want: map[Group]float64{tests: 2}},
		{name: "two groups share by what each was counted for", owed: []owed{{tests, 9}, {git, 3}}, growth: 16, want: map[Group]float64{tests: 3, git: 1}},
		{name: "children counted at zero share alike", owed: []owed{{tests, 0}, {git, 0}}, growth: 2, want: map[Group]float64{tests: 1, git: 1}},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			l := ledger{}
			for _, o := range tt.owed {
				l.owe(o.group, o.seconds)
			}

			// Act
			got := l.settle(tt.growth, unsampled)

			// Assert
			if len(got) != len(tt.want) {
				t.Fatalf("settle = %v, want %v", got, tt.want)
			}
			for g, want := range tt.want {
				if math.Abs(got[g]-want) > 1e-9 {
					t.Fatalf("settle = %v, want %v", got, tt.want)
				}
			}
		})
	}
}
