package watcherstore

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/watchkeys"
)

// p1 is the p1 priority, addressable.
var p1 = watchkeys.PriorityP1

// ackBinding binds :agent-ack: to an announced workspace.
var ackBinding = SlackReactionBinding{Emoji: "agent-ack", Thread: SlackReactionAnnounced}

func TestFreshReactionSettingsMissEverything(t *testing.T) {
	// Arrange
	s, _ := testStore(t)

	// Act
	got, err := s.SlackReactionSettings(context.Background())

	// Assert
	if err != nil || got.BaselinedAt != nil || len(got.Bindings) != 0 {
		t.Fatalf("SlackReactionSettings = %+v, %v; want empty settings", got, err)
	}
	if want := []string{"a watch user", "a repository", "a binding"}; !reflect.DeepEqual(got.Missing(), want) {
		t.Fatalf("Missing = %v, want %v", got.Missing(), want)
	}
}

func TestBindingsRoundTripAndReplace(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	sub := SlackReactionBinding{Emoji: "p1-one-shot", Thread: SlackReactionSubscribed, Mode: SlackThreadModeRespond, OneShot: true, Priority: &p1}
	if _, err := s.BindSlackReaction(context.Background(), ackBinding); err != nil {
		t.Fatal(err)
	}

	// Act
	got, err := s.BindSlackReaction(context.Background(), sub)
	replaced, err2 := s.BindSlackReaction(context.Background(), SlackReactionBinding{Emoji: "agent-ack", Thread: SlackReactionAnnounced, OneShot: true})

	// Assert
	if err != nil || err2 != nil {
		t.Fatalf("BindSlackReaction: %v, %v", err, err2)
	}
	if !reflect.DeepEqual(got.Bindings, []SlackReactionBinding{ackBinding, sub}) {
		t.Fatalf("bindings = %+v", got.Bindings)
	}
	if b, ok := replaced.Binding("agent-ack"); !ok || !b.OneShot || len(replaced.Bindings) != 2 {
		t.Fatalf("after the replace: %+v", replaced.Bindings)
	}
}

func TestBindingRefusesAContradictoryBinding(t *testing.T) {
	tests := []struct {
		name string
		b    SlackReactionBinding
	}{
		{name: "announced with a mode", b: SlackReactionBinding{Emoji: "x", Thread: SlackReactionAnnounced, Mode: SlackThreadModeRespond}},
		{name: "subscribed without one", b: SlackReactionBinding{Emoji: "x", Thread: SlackReactionSubscribed}},
		{name: "no emoji", b: SlackReactionBinding{Thread: SlackReactionAnnounced}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, log := testStore(t)

			// Act
			_, err := s.BindSlackReaction(context.Background(), tt.b)

			// Assert
			if err == nil || !hasRecord(log, "error", "watcher.store.bind_slack_reaction", "refused a binding its caller should never have made") {
				t.Fatalf("BindSlackReaction = %v; want a refusal recorded: %+v", err, log.Records())
			}
			if n := scalar[int](t, s, `SELECT COUNT(*) FROM slack_reaction_bindings`); n != 0 {
				t.Fatalf("%d bindings written", n)
			}
		})
	}
}

func TestUnbinding(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	if _, err := s.BindSlackReaction(context.Background(), ackBinding); err != nil {
		t.Fatal(err)
	}

	// Act
	got, err := s.UnbindSlackReaction(context.Background(), "agent-ack")
	_, again := s.UnbindSlackReaction(context.Background(), "agent-ack")

	// Assert
	if err != nil || len(got.Bindings) != 0 {
		t.Fatalf("UnbindSlackReaction = %+v, %v", got, err)
	}
	if !errors.Is(again, ErrNotFound) {
		t.Fatalf("a second unbind = %v, want ErrNotFound", again)
	}
}

func TestChangingTheWatchUserOwesANewBaselineAndFirstSearch(t *testing.T) {
	tests := []struct {
		name string
		user string
		kept bool
	}{
		{name: "the same user keeps the baseline and where the search read to", user: "U7HH4U1J4", kept: true},
		{name: "another user owes a new baseline and first search", user: "U0000000", kept: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _ := testStore(t)
			if _, err := s.SetSlackReactionWatchUser(context.Background(), "U7HH4U1J4"); err != nil {
				t.Fatal(err)
			}
			if err := s.RecordSlackReactionBaseline(context.Background(), nil, instant); err != nil {
				t.Fatal(err)
			}
			if err := s.RecordSlackReactionSearch(context.Background(), instant); err != nil {
				t.Fatal(err)
			}

			// Act
			got, err := s.SetSlackReactionWatchUser(context.Background(), tt.user)

			// Assert
			if err != nil || got.WatchUser != tt.user || (got.BaselinedAt != nil) != tt.kept || (got.SearchedThrough != nil) != tt.kept {
				t.Fatalf("SetSlackReactionWatchUser = %+v, %v; want kept=%v", got, err, tt.kept)
			}
		})
	}
}

func TestSettingTheRepository(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	ws := testWorkspace(t, s)

	// Act
	got, err := s.SetSlackReactionRepository(context.Background(), string(ws.Repo))
	_, unknown := s.SetSlackReactionRepository(context.Background(), "repo-nobody")

	// Assert
	if err != nil || got.RepoID != string(ws.Repo) {
		t.Fatalf("SetSlackReactionRepository = %+v, %v", got, err)
	}
	if !errors.Is(unknown, ErrNotFound) {
		t.Fatalf("an unknown repository = %v, want ErrNotFound", unknown)
	}
}

func TestATriggerFiresOnceAndTheBaselineCountsAsFired(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	standing := SlackReactionTrigger{DispatchID: "aaaa", Channel: "C1", TS: "1.1", Emoji: "agent-ack"}
	fresh := SlackReactionTrigger{DispatchID: "bbbb", Channel: "C1", TS: "1.2", Emoji: "agent-ack"}
	bindAck(t, s)
	if err := s.RecordSlackReactionBaseline(context.Background(), []SlackReactionTrigger{standing}, instant); err != nil {
		t.Fatal(err)
	}

	// Act
	standingFired, err1 := s.MarkSlackReactionFired(context.Background(), standing, ackIntake(standing), instant.Add(time.Minute))
	first, err2 := s.MarkSlackReactionFired(context.Background(), fresh, ackIntake(fresh), instant.Add(time.Minute))
	second, err3 := s.MarkSlackReactionFired(context.Background(), fresh, ackIntake(fresh), instant.Add(2*time.Minute))

	// Assert
	if err1 != nil || err2 != nil || err3 != nil {
		t.Fatalf("MarkSlackReactionFired: %v, %v, %v", err1, err2, err3)
	}
	if standingFired || !first || second {
		t.Fatalf("standing %v, first %v, second %v; want only the first fresh mark new", standingFired, first, second)
	}
	got, _ := s.SlackReactionSettings(context.Background())
	if got.BaselinedAt == nil || !got.BaselinedAt.Equal(instant) {
		t.Fatalf("baselined at %v, want %v", got.BaselinedAt, instant)
	}
}

func TestRecordingASearchSetsWhereTheNextReadsOn(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	later := instant.Add(time.Minute)
	if err := s.RecordSlackReactionSearch(context.Background(), instant); err != nil {
		t.Fatal(err)
	}

	// Act
	err := s.RecordSlackReactionSearch(context.Background(), later)

	// Assert
	got, readErr := s.SlackReactionSettings(context.Background())
	if err != nil || readErr != nil || got.SearchedThrough == nil || !got.SearchedThrough.Equal(later) {
		t.Fatalf("SearchedThrough = %v (%v, %v), want %v", got.SearchedThrough, err, readErr, later)
	}
}

// bindAck binds the emoji every trigger here is of.
func bindAck(t *testing.T, s *rig) {
	t.Helper()
	if _, err := s.BindSlackReaction(context.Background(), SlackReactionBinding{Emoji: "agent-ack", Thread: SlackReactionAnnounced}); err != nil {
		t.Fatal(err)
	}
}

// ackIntake is the intake T is owed.
func ackIntake(t SlackReactionTrigger) SlackReactionIntake {
	return SlackReactionIntake{DispatchID: t.DispatchID, RepoID: "r1", Name: "slack-intake-" + t.TS, Brief: "slack-reaction-intake", Values: map[string]string{"link": "L"}}
}

func TestAFiredTriggerIsOwedItsIntakeUntilSettled(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	ctx := context.Background()
	first := SlackReactionTrigger{DispatchID: "bbbb", Channel: "C1", TS: "1.1", Emoji: "agent-ack"}
	second := SlackReactionTrigger{DispatchID: "aaaa", Channel: "C1", TS: "1.2", Emoji: "agent-ack"}
	bindAck(t, s)

	// Act
	before, err1 := s.SlackReactionFired(ctx, first.DispatchID)
	_, err2 := s.MarkSlackReactionFired(ctx, first, ackIntake(first), instant)
	_, err3 := s.MarkSlackReactionFired(ctx, second, ackIntake(second), instant.Add(time.Minute))
	owed, err4 := s.OwedSlackReactionIntakes(ctx)
	err5 := s.SettleSlackReactionIntake(ctx, first.DispatchID)
	left, err6 := s.OwedSlackReactionIntakes(ctx)
	after, err7 := s.SlackReactionFired(ctx, first.DispatchID)

	// Assert
	if err := errors.Join(err1, err2, err3, err4, err5, err6, err7); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(owed, []SlackReactionIntake{ackIntake(first), ackIntake(second)}) || !reflect.DeepEqual(left, owed[1:]) {
		t.Fatalf("owed %+v, then %+v; want both, longest owed first, then the second", owed, left)
	}
	if before || !after {
		t.Fatalf("fired %v before the mark and %v after its intake settled", before, after)
	}
}

func TestAMarkWhoseIntakeCannotBeOwedRecordsNothing(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	trigger := SlackReactionTrigger{DispatchID: "aaaa", Channel: "C1", TS: "1.1", Emoji: "agent-ack"}
	bindAck(t, s)
	corrupt(t, s, `DROP TABLE main.slack_reaction_intakes_owed`)

	// Act
	_, err := s.MarkSlackReactionFired(context.Background(), trigger, ackIntake(trigger), instant)

	// Assert
	fired, readErr := s.SlackReactionFired(context.Background(), trigger.DispatchID)
	if err == nil || readErr != nil || fired {
		t.Fatalf("mark = %v; fired %v, %v; want a failure that marks nothing", err, fired, readErr)
	}
}

func TestAnOwedIntakesFailingStretchBeginsOnce(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	ctx := context.Background()
	trigger := SlackReactionTrigger{DispatchID: "aaaa", Channel: "C1", TS: "1.1", Emoji: "agent-ack"}
	bindAck(t, s)
	if _, err := s.MarkSlackReactionFired(ctx, trigger, ackIntake(trigger), instant); err != nil {
		t.Fatal(err)
	}

	// Act
	began, err1 := s.RecordSlackReactionIntakeFailure(ctx, trigger.DispatchID, instant.Add(time.Minute))
	again, err2 := s.RecordSlackReactionIntakeFailure(ctx, trigger.DispatchID, instant.Add(2*time.Minute))

	// Assert
	owed, err3 := s.OwedSlackReactionIntakes(ctx)
	if err := errors.Join(err1, err2, err3); err != nil {
		t.Fatal(err)
	}
	if !began || again || owed[0].FailingSince == nil || !owed[0].FailingSince.Equal(instant.Add(time.Minute)) {
		t.Fatalf("began %v, again %v, owed %+v", began, again, owed)
	}
}

func TestUnbindingAnEmojiDropsTheIntakesItIsOwed(t *testing.T) {
	// Arrange: two emoji are each owed one.
	s, log := testStore(t)
	ctx := context.Background()
	bindAck(t, s)
	_, err1 := s.BindSlackReaction(ctx, SlackReactionBinding{Emoji: "+1", Thread: SlackReactionAnnounced})
	acked := SlackReactionTrigger{DispatchID: "aaaa", Channel: "C1", TS: "1.1", Emoji: "agent-ack"}
	other := SlackReactionTrigger{DispatchID: "bbbb", Channel: "C1", TS: "1.1", Emoji: "+1"}
	_, err2 := s.MarkSlackReactionFired(ctx, acked, ackIntake(acked), instant)
	_, err3 := s.MarkSlackReactionFired(ctx, other, ackIntake(other), instant)

	// Act
	_, err4 := s.UnbindSlackReaction(ctx, "agent-ack")

	// Assert: the unbound emoji's trigger still counts as fired.
	owed, err5 := s.OwedSlackReactionIntakes(ctx)
	fired, err6 := s.SlackReactionFired(ctx, acked.DispatchID)
	if err := errors.Join(err1, err2, err3, err4, err5, err6); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(owed, []SlackReactionIntake{ackIntake(other)}) || !fired {
		t.Fatalf("owed %+v, fired %v; want only the bound emoji's intake, and the trigger still fired", owed, fired)
	}
	rec, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: "info", Operation: "watcher.store.unbind_slack_reaction", Message: "an emoji was unbound while its triggers were owed intakes; they are owed no more"})
	if !ok || rec.Context["emoji"] != "agent-ack" || rec.Context["dropped"] != int64(1) {
		t.Fatalf("record = %+v, %v; want the dropped intake counted", rec, ok)
	}
}

func TestAnUnbindingThatCannotDropWhatIsOwedUnbindsNothing(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	bindAck(t, s)
	corrupt(t, s, `DROP TABLE main.slack_reaction_intakes_owed`)

	// Act
	_, err := s.UnbindSlackReaction(context.Background(), "agent-ack")

	// Assert
	got, readErr := s.SlackReactionSettings(context.Background())
	if _, bound := got.Binding("agent-ack"); err == nil || readErr != nil || !bound {
		t.Fatalf("unbind = %v; bound %v, %v; want a failure that keeps the binding", err, bound, readErr)
	}
}

func TestATriggerOfAnEmojiUnboundMeanwhileIsNotMarked(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	ctx := context.Background()
	trigger := SlackReactionTrigger{DispatchID: "aaaa", Channel: "C1", TS: "1.1", Emoji: "agent-ack"}

	// Act
	fresh, err1 := s.MarkSlackReactionFired(ctx, trigger, ackIntake(trigger), instant)

	// Assert
	fired, err2 := s.SlackReactionFired(ctx, trigger.DispatchID)
	owed, err3 := s.OwedSlackReactionIntakes(ctx)
	if err := errors.Join(err1, err2, err3); err != nil {
		t.Fatal(err)
	}
	if fresh || fired || len(owed) != 0 {
		t.Fatalf("fresh %v, fired %v, owed %+v; want nothing recorded", fresh, fired, owed)
	}
}
