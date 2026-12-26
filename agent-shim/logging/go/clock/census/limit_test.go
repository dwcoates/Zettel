package census

import (
	"strings"
	"testing"
	"time"
)

func TestRefuse(t *testing.T) {
	const site = "zettel/a.wait"
	one := func(kind Kind, longest time.Duration) []Count {
		return []Count{{Kind: kind, Site: site, Fires: 1, Waited: longest, Longest: longest}}
	}
	tests := []struct {
		name    string
		counts  []Count
		excused map[string]Excuse
		// want are what the refusal says, none for a census that is let pass.
		want []string
	}{
		{name: "no census"},
		{name: "a wait of exactly the limit", counts: one(Timer, Limit), want: []string{"1s (timer) at " + site, "docs/optimization/WAITS.md"}},
		{name: "a wait just under it", counts: one(Timer, Limit-1)},
		{name: "a timeout", counts: one(Timeout, 5*time.Second), want: []string{"5s (timeout) at " + site}},
		{name: "a deadline", counts: one(Deadline, 5*time.Second), want: []string{"5s (deadline) at " + site}},
		{name: "a callback", counts: one(AfterFunc, 5*time.Second), want: []string{"5s (after_func) at " + site}},
		{name: "a ticker is no wait that ran out", counts: one(Ticker, 5*time.Second)},
		{name: "an After may have had nobody waiting", counts: one(After, 5*time.Second)},
		{name: "a long wait among many short ones", counts: []Count{{Kind: Timer, Site: site, Fires: 100, Waited: 3 * time.Second, Longest: 2 * time.Second}}, want: []string{"2s (timer) at " + site}},
		{name: "many short waits are not one long one", counts: []Count{{Kind: Timer, Site: site, Fires: 100, Waited: 3 * time.Second, Longest: 30 * time.Millisecond}}},
		{name: "every site over it is named", counts: append(one(Timer, 2*time.Second), Count{Kind: Timeout, Site: "zettel/b.stop", Fires: 1, Longest: 3 * time.Second}), want: []string{"2s (timer) at " + site, "3s (timeout) at zettel/b.stop"}},
		{name: "an excused site", counts: one(Timer, 5*time.Second), excused: map[string]Excuse{site: {}}},
		{name: "a site beside the excused one", counts: one(Timer, 5*time.Second), excused: map[string]Excuse{"zettel/b.stop": {}}, want: []string{site}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			err := refuse(tt.counts, tt.excused)

			// Assert
			if (err != nil) != (len(tt.want) > 0) {
				t.Fatalf("refuse = %v, want a refusal: %v", err, len(tt.want) > 0)
			}
			for _, part := range tt.want {
				if !strings.Contains(err.Error(), part) {
					t.Fatalf("refuse = %q, want it to say %q", err, part)
				}
			}
		})
	}
}

func TestTheRunnersRuleReadsTheExcusedList(t *testing.T) {
	// Arrange
	const site = "zettel/a.excusedForThisTest"
	counts := []Count{{Kind: Timer, Site: site, Fires: 1, Longest: Limit}}
	before := Refuse(counts)
	Excused[site] = Excuse{}
	t.Cleanup(func() { delete(Excused, site) })

	// Act
	after := Refuse(counts)

	// Assert
	if before == nil || after != nil {
		t.Fatalf("Refuse = %v before the site is excused and %v after, want a refusal and then none", before, after)
	}
}
