package desktopnotify

import (
	"errors"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
)

// postSettled posts one banner for ws while Emacs is unfocused and waits for
// its program to return.
func postSettled(f notifierFixture, ws ids.WorkspaceID) {
	f.notifier.Post(ws, "turn_ended", titledBy)
	f.notifier.wg.Wait()
}

// heldFixture is a notifier whose banners are handed to the platform (macOS),
// with Emacs's stream attached unfocused so banners post.
func heldFixture(t *testing.T) notifierFixture {
	t.Helper()
	f := newNotifierFixture(t, named)
	f.backend.outcome = Handed
	f.focus.Attach(false)
	return f
}

// claimTarget is the target a claim of ws answers.
func claimTarget(ws ids.WorkspaceID) Target {
	return Target{ID: ws, Dir: named.workspace.Dir}
}

// sameClaim reports whether two claims name the same banner: whether one was
// held, and its workspace. When it was made has its own cases.
func sameClaim(a, b Claim) bool { return a.Held == b.Held && a.Target == b.Target }

// claimRecorded asserts the claim's one INFO record and its context.
func claimRecorded(t *testing.T, f notifierFixture, held int, want Claim) {
	t.Helper()
	r, ok := hasRecord(f.log, "info", "a focus gain claimed the newest held banner")
	if !ok || r.Context["held"] != held || r.Context["claimed"] != want.Held || r.Context[dlog.KeyWorkspaceID] != string(want.Target.ID) {
		t.Fatalf("record = %+v (found=%v), want held=%d and the claim's outcome recorded", r, ok, held)
	}
}

func TestClaimAnswersTheNewestHeldBanner(t *testing.T) {
	cases := []struct {
		name  string
		posts []ids.WorkspaceID
		held  int
		want  Claim
	}{
		{name: "the newest of two banners", posts: []ids.WorkspaceID{"ws1", "ws2"}, held: 2,
			want: Claim{Held: true, Target: claimTarget("ws2")}},
		{name: "a workspace's later banner replaces its earlier one", posts: []ids.WorkspaceID{"ws1", "ws2", "ws1"}, held: 2,
			want: Claim{Held: true, Target: claimTarget("ws1")}},
		{name: "none when nothing is held", posts: nil, held: 0, want: Claim{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			f := heldFixture(t)
			for _, ws := range tc.posts {
				postSettled(f, ws)
			}

			// Act
			got := f.notifier.Claim()

			// Assert
			if !sameClaim(got, tc.want) {
				t.Fatalf("Claim = %+v, want %+v", got, tc.want)
			}
			claimRecorded(t, f, tc.held, tc.want)
		})
	}
}

func TestClaimLetsGoOfEveryBannerHeld(t *testing.T) {
	// Arrange
	f := heldFixture(t)
	postSettled(f, "ws1")
	postSettled(f, "ws2")
	f.notifier.Claim()

	// Act
	got := f.notifier.Claim()

	// Assert
	if got.Held {
		t.Fatalf("second Claim = %+v, want none: the first consumed every banner", got)
	}
}

func TestClaimRunsNoProgram(t *testing.T) {
	// Arrange
	f := heldFixture(t)
	postSettled(f, "ws1")
	posted := len(f.backend.banners())

	// Act
	f.notifier.Claim()

	// Assert: the claim is memory alone; the backend ran only the post.
	if got := len(f.backend.banners()); got != posted {
		t.Fatalf("the backend ran %d programs after the claim, want none", got-posted)
	}
}

func TestClaimAnswersAReadBackBannerStillShowing(t *testing.T) {
	// Arrange
	f := newNotifierFixture(t, named)
	f.focus.Attach(false)
	f.backend.outcome = Unclicked
	f.backend.block = make(chan struct{})
	f.backend.madeSignal = make(chan struct{})
	f.notifier.Post("ws1", "turn_ended", titledBy)
	<-f.backend.madeSignal

	// Act
	got := f.notifier.Claim()

	// Assert
	close(f.backend.block)
	f.notifier.wg.Wait()
	if !sameClaim(got, Claim{Held: true, Target: claimTarget("ws1")}) {
		t.Fatalf("Claim = %+v, want the showing banner's ws1", got)
	}
}

func TestADismissedReadBackBannerIsNoLongerHeld(t *testing.T) {
	// Arrange
	f := newNotifierFixture(t, named)
	f.focus.Attach(false)
	f.backend.outcome = Unclicked
	postSettled(f, "ws1")

	// Act
	got := f.notifier.Claim()

	// Assert
	if got.Held {
		t.Fatalf("Claim = %+v, want none: the banner left the desktop", got)
	}
}

func TestAHandedBannerStaysHeldAfterItsProgramExits(t *testing.T) {
	// Arrange
	f := heldFixture(t)

	// Act
	postSettled(f, "ws1")

	// Assert
	if got := f.notifier.Claim(); !sameClaim(got, Claim{Held: true, Target: claimTarget("ws1")}) {
		t.Fatalf("Claim = %+v, want ws1: the platform holds a handed banner", got)
	}
	r, ok := hasRecord(f.log, "debug", "settled the held banner")
	if !ok || r.Context["handed"] != true || r.Context["still_held"] != true {
		t.Fatalf("record = %+v (found=%v), want the handed banner recorded still held", r, ok)
	}
}

func TestAFailedBannerIsNeverHeld(t *testing.T) {
	// Arrange
	f := heldFixture(t)
	f.backend.err = errors.New("exit status 3: notifications are not authorized")
	postSettled(f, "ws1")

	// Act
	got := f.notifier.Claim()

	// Assert
	if got.Held {
		t.Fatalf("Claim = %+v, want none: no banner was made", got)
	}
}

func TestABannerAFocusSilencesIsNeverHeld(t *testing.T) {
	// Arrange
	f := heldFixture(t)
	f.backend.err = &SilencedError{Focus: "Work"}
	postSettled(f, "ws1")

	// Act
	got := f.notifier.Claim()

	// Assert
	if got.Held {
		t.Fatalf("Claim = %+v, want none: the user never saw the banner", got)
	}
}

func TestForgetLetsGoOfEveryHeldBanner(t *testing.T) {
	// Arrange
	f := heldFixture(t)
	postSettled(f, "ws1")
	postSettled(f, "ws2")

	// Act
	f.notifier.Forget("the user selected a workspace")

	// Assert
	if got := f.notifier.Claim(); got.Held {
		t.Fatalf("Claim = %+v, want none after Forget", got)
	}
	r, ok := hasRecord(f.log, "debug", "let go of every held banner")
	if !ok || r.Context["reason"] != "the user selected a workspace" || r.Context["held"] != 2 {
		t.Fatalf("record = %+v (found=%v), want the reason and count recorded", r, ok)
	}
}

func TestAClickedBannerLetsGoOfEveryHeldBannerBeforeAskingEmacs(t *testing.T) {
	// Arrange
	f := newNotifierFixture(t, named)
	f.focus.Attach(false)
	f.backend.outcome = Unclicked
	f.backend.block = make(chan struct{})
	f.backend.madeSignal = make(chan struct{})
	f.notifier.Post("ws1", "turn_ended", titledBy)
	<-f.backend.madeSignal
	f.backend.mu.Lock()
	f.backend.outcome = Clicked
	f.backend.mu.Unlock()

	// Act
	close(f.backend.block)
	f.notifier.wg.Wait()

	// Assert
	if got := f.notifier.Claim(); got.Held {
		t.Fatalf("Claim = %+v, want none: the click chose the workspace", got)
	}
	if got := f.clicks.clicked(); len(got) != 1 || got[0] != "ws1" {
		t.Fatalf("clicks = %v, want [ws1]", got)
	}
	if _, ok := hasRecord(f.log, "debug", "let go of every held banner"); !ok {
		t.Fatal("the click let go of nothing on the record")
	}
}

func TestDropLetsGoOfOnlyThatWorkspacesBanner(t *testing.T) {
	cases := []struct {
		name string
		drop ids.WorkspaceID
		want Claim
	}{
		{name: "the dropped workspace's banner is never claimed", drop: "ws2", want: Claim{Held: true, Target: claimTarget("ws1")}},
		{name: "a workspace with no banner held changes nothing", drop: "ws3", want: Claim{Held: true, Target: claimTarget("ws2")}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			f := heldFixture(t)
			postSettled(f, "ws1")
			postSettled(f, "ws2")

			// Act
			f.notifier.Drop(tc.drop, "the workspace was forgotten")

			// Assert
			if got := f.notifier.Claim(); !sameClaim(got, tc.want) {
				t.Fatalf("Claim = %+v, want %+v", got, tc.want)
			}
			r, ok := hasRecord(f.log, "debug", "let go of a workspace's held banner")
			if !ok || r.Context[dlog.KeyWorkspaceID] != string(tc.drop) || r.Context["reason"] != "the workspace was forgotten" {
				t.Fatalf("record = %+v (found=%v), want the drop recorded with its workspace and reason", r, ok)
			}
		})
	}
}

func TestAClaimNamesWhenItsBannerWasMade(t *testing.T) {
	// Arrange
	f := heldFixture(t)
	before := time.Now()
	postSettled(f, "ws1")
	after := time.Now()

	// Act
	got := f.notifier.Claim()

	// Assert
	if got.MadeAt.Before(before) || got.MadeAt.After(after) {
		t.Fatalf("MadeAt = %v, want between %v and %v", got.MadeAt, before, after)
	}
	if !got.LastChoice.IsZero() {
		t.Fatalf("LastChoice = %v, want zero: the user chose nothing", got.LastChoice)
	}
}

func TestAClaimNamesTheUsersLatestChoiceWhetherOrNotABannerIsHeld(t *testing.T) {
	cases := []struct {
		name string
		post bool
	}{
		{name: "no banner held"},
		{name: "a banner made after the choice", post: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			f := heldFixture(t)
			before := time.Now()
			f.notifier.Forget("the user selected a workspace")
			after := time.Now()
			if tc.post {
				postSettled(f, "ws1")
			}

			// Act
			got := f.notifier.Claim()

			// Assert
			if got.Held != tc.post || got.LastChoice.Before(before) || got.LastChoice.After(after) {
				t.Fatalf("Claim = %+v, want held=%v and the choice between %v and %v", got, tc.post, before, after)
			}
		})
	}
}
