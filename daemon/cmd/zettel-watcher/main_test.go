package main

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"syscall"
	"testing"
	"time"

	"zettel/logging/buildreport"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/features"
	"zettel/daemon/internal/hotspotpace"
	"zettel/daemon/internal/servicemain"
	"zettel/daemon/internal/slackwatch"
	"zettel/daemon/internal/stateroot"
	"zettel/logging/clock/clocktest"
)

func TestNewNonceIsSixteenHexDigitsAndFresh(t *testing.T) {
	// Act
	first, err1 := newNonce()
	second, err2 := newNonce()

	// Assert
	if err1 != nil || err2 != nil || len(first) != 16 || first == second {
		t.Fatalf("newNonce = %q, %q (%v, %v)", first, second, err1, err2)
	}
	if _, err := hex.DecodeString(first); err != nil {
		t.Fatalf("%q is not hex: %v", first, err)
	}
}

func TestTheServiceIsTheWatchersOwn(t *testing.T) {
	// Assert: the shared steps (servicemain) name this service.
	if service.Program != "zettel-watcher" || service.Op != "watcher.service" || service.HolderSocket != holderSocketName || service.Build != buildreport.ServiceWatcher {
		t.Fatalf("service = %+v", service)
	}
}

// hotspotRig runs followHotspot over a scripted watch: each call of the watch
// is handed to opened, and answers what the test sends on end. Each wait for
// the next daemon is announced on awaiting, and answers what the test sends
// on next.
type hotspotRig struct {
	pace     *hotspotpace.Pace
	log      *dlog.TestLogger
	clk      *clocktest.Scripted
	opened   chan func(on bool)
	end      chan error
	awaiting chan struct{}
	next     chan error
	// marks is what each mark answers, nil once it is empty.
	marks  chan error
	done   chan error
	cancel context.CancelFunc
}

func newHotspotRig(t *testing.T, marks ...error) *hotspotRig {
	t.Helper()
	r := &hotspotRig{log: dlog.NewTestLogger(), clk: clocktest.New(time.Unix(0, 0)), opened: make(chan func(bool)), end: make(chan error),
		awaiting: make(chan struct{}), next: make(chan error), marks: make(chan error, len(marks)), done: make(chan error, 1)}
	for _, err := range marks {
		r.marks <- err
	}
	r.pace = hotspotpace.New(r.log)
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel = cancel
	t.Cleanup(cancel)
	watch := func(ctx context.Context, take func(bool)) error {
		r.opened <- take
		return answerOf(ctx, r.end)
	}
	mark := func() (func(context.Context) error, error) {
		select {
		case err := <-r.marks:
			return nil, err
		default:
		}
		return func(ctx context.Context) error {
			r.awaiting <- struct{}{}
			return answerOf(ctx, r.next)
		}, nil
	}
	go func() { r.done <- followHotspot(watch, mark, r.pace, r.clk, r.log)(ctx) }()
	return r
}

// answerOf is what the test sends on ANSWERS, or CTX's error once it ends.
func answerOf(ctx context.Context, answers <-chan error) error {
	select {
	case err := <-answers:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// absentErr is a host call's answer while nothing listens at the daemon's
// address.
var absentErr = fmt.Errorf("dial: %w", syscall.ECONNREFUSED)

// hotspotRecords are the follow's own records at LEVEL.
func (r *hotspotRig) hotspotRecords(level string) []dlog.Record {
	return dlog.FilterRecords(r.log.Records(), dlog.RecordQuery{Level: level, Operation: op})
}

func TestFollowHotspotMovesThePaceWithEachReading(t *testing.T) {
	// Arrange
	r := newHotspotRig(t)
	take := <-r.opened

	// Act and Assert
	for _, on := range []bool{true, false, true} {
		take(on)
		if r.pace.On() != on {
			t.Fatalf("pace on the hotspot = %v after the reading %v", r.pace.On(), on)
		}
	}
	if recs := dlog.FilterRecords(r.log.Records(), dlog.RecordQuery{Operation: op}); len(recs) != 0 {
		t.Fatalf("records = %v, want none while the reading is served", recs)
	}
}

func TestFollowHotspotAWatchThatServedEndsAtInfoAndIsReopenedAtTheNormalPace(t *testing.T) {
	// Arrange
	r := newHotspotRig(t)
	take := <-r.opened
	take(true)

	// Act
	r.end <- errors.New("the daemon restarted")
	redial := <-r.clk.Asked
	r.clk.Fire <- time.Time{}
	<-r.opened

	// Assert
	if r.pace.On() {
		t.Fatal("the pace stayed on the hotspot with no watch open")
	}
	if redial != hotspotRedial {
		t.Fatalf("redial wait = %v, want %v", redial, hotspotRedial)
	}
	infos, errs := r.hotspotRecords(dlog.LevelInfo), r.hotspotRecords(dlog.LevelError)
	if len(infos) != 1 || infos[0].Context["cause"] != "the daemon restarted" || len(errs) != 0 {
		t.Fatalf("records = %v, want one INFO naming the cause and no ERROR", r.log.Records())
	}
}

func TestFollowHotspotRecordsAnAbsentDaemonOnceAndItsReturnOnce(t *testing.T) {
	// Arrange
	r := newHotspotRig(t)

	// Act: no daemon is up through three advertisements, then one serves.
	for range 3 {
		<-r.opened
		r.end <- absentErr
		<-r.awaiting
		r.next <- nil
	}
	take := <-r.opened
	take(true)
	take(false)

	// Assert: no attempt waited on the clock, whose Asked nobody received.
	infos := r.hotspotRecords(dlog.LevelInfo)
	if len(infos) != 2 ||
		infos[0].Message != "no daemon is up; the polls keep their normal pace on the phone hotspot until one serves the hotspot reading" ||
		infos[0].Context["cause"] != absentErr.Error() ||
		infos[1].Message != "a daemon serves the hotspot reading again; the polls follow it" {
		t.Fatalf("infos = %v, want the absence once and the return once", infos)
	}
	if errs := r.hotspotRecords(dlog.LevelError); len(errs) != 0 {
		t.Fatalf("errors = %v, want none for an absent daemon", errs)
	}
}

func TestFollowHotspotAFaultIsRecordedAtErrorOncePerCause(t *testing.T) {
	// Arrange
	r := newHotspotRig(t)

	// Act: one fault twice over, then another.
	for _, cause := range []string{"refused", "refused", "garbled"} {
		<-r.opened
		r.end <- errors.New(cause)
		if redial := <-r.clk.Asked; redial != hotspotRedial {
			t.Fatalf("redial wait = %v, want %v", redial, hotspotRedial)
		}
		r.clk.Fire <- time.Time{}
	}
	<-r.opened

	// Assert
	errs, debugs := r.hotspotRecords(dlog.LevelError), r.hotspotRecords(dlog.LevelDebug)
	if len(errs) != 2 || errs[0].Context["cause"] != "refused" || errs[1].Context["cause"] != "garbled" {
		t.Fatalf("errors = %v, want each cause once", errs)
	}
	if len(debugs) != 1 || debugs[0].Context["cause"] != "refused" {
		t.Fatalf("debugs = %v, want the repeated fault", debugs)
	}
	if r.pace.On() {
		t.Fatal("the pace is on the hotspot though no reading was served")
	}
}

func TestFollowHotspotAnAbsenceAndAFaultThatAlternateAreRecordedOnceEach(t *testing.T) {
	// Arrange
	r := newHotspotRig(t)

	// Act: the wait for the next daemon fails, over and over.
	for range 3 {
		<-r.opened
		r.end <- absentErr
		<-r.awaiting
		r.next <- errors.New("unfollowable")
		<-r.clk.Asked
		r.clk.Fire <- time.Time{}
	}
	<-r.opened

	// Assert
	infos, errs := r.hotspotRecords(dlog.LevelInfo), r.hotspotRecords(dlog.LevelError)
	if len(infos) != 1 || len(errs) != 1 {
		t.Fatalf("infos = %v, errors = %v; want the absence once and the fault once", infos, errs)
	}
}

func TestFollowHotspotAResetIsAFaultOnceItRepeats(t *testing.T) {
	reset := fmt.Errorf("read: %w", syscall.ECONNRESET)
	tests := []struct {
		name string
		ends []error
		want int
	}{
		{name: "one reset is a daemon leaving", ends: []error{reset}},
		{name: "two in a row are a fault", ends: []error{reset, reset}, want: 1},
		{name: "more in a row, each on its own port, are one fault", ends: []error{onPort(1, syscall.ECONNRESET), onPort(2, syscall.ECONNRESET), onPort(3, syscall.ECONNRESET), onPort(4, syscall.ECONNRESET)}, want: 1},
		{name: "two apart are two daemons leaving", ends: []error{reset, absentErr, reset}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			r := newHotspotRig(t)

			// Act
			for _, err := range tt.ends {
				<-r.opened
				r.end <- err
				if errors.Is(err, absentErr) {
					<-r.awaiting
					r.next <- nil
					continue
				}
				<-r.clk.Asked
				r.clk.Fire <- time.Time{}
			}
			<-r.opened

			// Assert
			infos, errs := r.hotspotRecords(dlog.LevelInfo), r.hotspotRecords(dlog.LevelError)
			if len(errs) != tt.want {
				t.Fatalf("errors = %v, want %d", errs, tt.want)
			}
			if infos[0].Message != "the daemon closed the hotspot watch before it served a reading; it is asked again" || infos[0].Context["cause"] != tt.ends[0].Error() {
				t.Fatalf("infos = %v, want the first reset recorded", infos)
			}
		})
	}
}

func TestFollowHotspotAFaultIsRecordedAgainOnceTheReadingWasServed(t *testing.T) {
	// Arrange
	r := newHotspotRig(t)
	fault := errors.New("refused")

	// Act: the fault, a served watch that ends, the fault again.
	<-r.opened
	r.end <- fault
	<-r.clk.Asked
	r.clk.Fire <- time.Time{}
	take := <-r.opened
	take(false)
	r.end <- errors.New("the daemon restarted")
	<-r.clk.Asked
	r.clk.Fire <- time.Time{}
	<-r.opened
	r.end <- fault
	<-r.clk.Asked

	// Assert
	if errs := r.hotspotRecords(dlog.LevelError); len(errs) != 2 {
		t.Fatalf("errors = %v, want the fault recorded in each outage", errs)
	}
}

func TestFollowHotspotRecordsWhatKeptItFromWaitingForADaemon(t *testing.T) {
	tests := []struct {
		name string
		// marks and act bring the follow to the fault "unfollowable".
		marks []error
		act   func(r *hotspotRig)
	}{
		{name: "the advertisement could not be marked", marks: []error{errors.New("unfollowable")}, act: func(*hotspotRig) {}},
		{name: "the wait for the next one failed", act: func(r *hotspotRig) {
			<-r.opened
			r.end <- absentErr
			<-r.awaiting
			r.next <- errors.New("unfollowable")
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			r := newHotspotRig(t, tt.marks...)

			// Act
			tt.act(r)
			redial := <-r.clk.Asked
			r.clk.Fire <- time.Time{}
			<-r.opened

			// Assert
			errs := r.hotspotRecords(dlog.LevelError)
			if redial != hotspotRedial || len(errs) != 1 || errs[0].Context["cause"] != "unfollowable" {
				t.Fatalf("redial %v, errors = %v; want one ERROR naming the cause, tried again after %v", redial, errs, hotspotRedial)
			}
		})
	}
}

func TestFollowHotspotEndsWithItsContextAndRecordsNothing(t *testing.T) {
	// Arrange
	r := newHotspotRig(t)
	take := <-r.opened
	take(true)

	// Act
	r.cancel()

	// Assert
	if err := <-r.done; err != nil {
		t.Fatalf("the loop = %v, want nil", err)
	}
	if r.pace.On() {
		t.Fatal("the pace stayed on the hotspot after the watch ended")
	}
	if recs := dlog.FilterRecords(r.log.Records(), dlog.RecordQuery{Operation: op}); len(recs) != 0 {
		t.Fatalf("records = %v, want none", recs)
	}
}

func TestFollowHotspotEndsWhileItWaits(t *testing.T) {
	tests := []struct {
		name string
		// arrive ends the first watch and brings the follow to its wait.
		arrive func(r *hotspotRig)
	}{
		{name: "to reopen", arrive: func(r *hotspotRig) { r.end <- errors.New("refused"); <-r.clk.Asked }},
		{name: "for the next daemon", arrive: func(r *hotspotRig) { r.end <- absentErr; <-r.awaiting }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			r := newHotspotRig(t)
			<-r.opened
			tt.arrive(r)
			before := len(r.log.Records())

			// Act
			r.cancel()

			// Assert
			if err := <-r.done; err != nil {
				t.Fatalf("the loop = %v, want nil", err)
			}
			if recs := r.log.Records(); len(recs) != before {
				t.Fatalf("records = %v, want none for the stop", recs[before:])
			}
		})
	}
}

func TestTheSlackFeaturesOffBuildNoSlackWatcher(t *testing.T) {
	// Arrange
	log := dlog.NewTestLogger()

	// Act
	slack, err := buildSlack(features.Set{Chesscom: true}, slackwatch.Deps{Log: log})

	// Assert
	if err != nil {
		t.Fatalf("buildSlack = %v", err)
	}
	if _, off := slack.(slackwatch.Off); !off {
		t.Fatalf("slack = %T, want slackwatch.Off", slack)
	}
	logged := false
	for _, r := range log.Records() {
		logged = logged || (r.Operation == opSlack && r.Context["branch"] == "off")
	}
	if !logged {
		t.Fatalf("records = %v, want the off branch logged", log.Records())
	}
}

func TestAwaitDaemonStateEndsOnATerminationSignal(t *testing.T) {
	// Arrange: a state root no daemon has run in, and a signal already sent.
	layout, err := stateroot.Root(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	sigc := make(chan os.Signal, 1)
	sigc <- syscall.SIGTERM

	// Act
	err = awaitDaemonState(context.Background(), layout, sigc, dlog.NewTestLogger())

	// Assert
	if !errors.Is(err, servicemain.ErrStopped) {
		t.Fatalf("awaitDaemonState = %v, want servicemain.ErrStopped", err)
	}
}
