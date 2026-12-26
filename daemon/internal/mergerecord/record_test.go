package mergerecord

import "testing"

// joined is a history of one merge queued at 1000, standing in steps.
func joined(t *testing.T, steps ...Step) History {
	t.Helper()
	var h History
	e, ok := h.Join(Member{Workspace: "a", Dir: "/a", Name: "a", QueuedMS: 1000}, 1000)
	h = appended(t, h, e, ok)
	at := int64(1000)
	for _, step := range steps {
		e, ok = h.Enter(step, "", at)
		h = appended(t, h, e, ok)
		at += 1000
	}
	return h
}

func appended(t *testing.T, h History, e Event, ok bool) History {
	t.Helper()
	if !ok {
		t.Fatalf("nothing was appended to %+v", h)
	}
	return append(h, e)
}

func TestAChangeThatAddsNothingAppendsNothing(t *testing.T) {
	ended := joined(t, StepWaiting)
	e, ok := ended.End(ResultMerged, 9000)
	ended = appended(t, ended, e, ok)
	cases := []struct {
		name   string
		append func() (Event, bool)
	}{
		{"the step it stands in", func() (Event, bool) { return joined(t, StepRebasing).Enter(StepRebasing, "", 5000) }},
		{"a member already in it", func() (Event, bool) { return joined(t).Join(Member{Workspace: "a"}, 5000) }},
		{"a release of a merge not held", func() (Event, bool) { return joined(t, StepRebasing).Hold(false, 5000) }},
		{"an outcome before any step", func() (Event, bool) { return joined(t).Came(OutcomeFailed, 5000) }},
		{"an end before any step", func() (Event, bool) { return joined(t).End(ResultMerged, 5000) }},
		{"a step after the end", func() (Event, bool) { return ended.Enter(StepRebasing, "", 10000) }},
		{"a member after the end", func() (Event, bool) { return ended.Join(Member{Workspace: "b"}, 10000) }},
		{"a second end", func() (Event, bool) { return ended.End(ResultFailed, 10000) }},
		{"a hold after the end", func() (Event, bool) { return ended.Hold(true, 10000) }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// Act
			e, ok := c.append()

			// Assert
			if ok {
				t.Fatalf("appended %+v", e)
			}
		})
	}
}

func TestAnInstantNeverGoesBack(t *testing.T) {
	// Arrange
	h := joined(t, StepWaiting, StepRebasing)

	// Act
	e, ok := h.Enter(StepTestRun, "", 1)

	// Assert
	if !ok || e.AtMS != 2000 {
		t.Fatalf("got %+v %t, want the instant of the step it ends", e, ok)
	}
}

func TestAStepOutsideTheTablePanics(t *testing.T) {
	// Assert
	defer func() {
		if recover() == nil {
			t.Fatal("no panic")
		}
	}()

	// Act
	joined(t).Enter(Step("parked"), "", 1000)
}
