package daemonpeers

import (
	"errors"
	"slices"
	"testing"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
)

// daemons is what InstanceAddress and SuccessorAddress answer.
type daemons struct {
	running   map[ids.InstanceID]string
	err       map[ids.InstanceID]error
	successor string
	// judged is every instance asked about, in order.
	judged []ids.InstanceID
}

func (d *daemons) address(instance ids.InstanceID) (string, bool, error) {
	d.judged = append(d.judged, instance)
	address, alive := d.running[instance]
	return address, alive, d.err[instance]
}

func peersOf(d *daemons, elders ...string) (*Peers, *dlog.TestLogger) {
	log := dlog.NewTestLogger()
	return New(Deps{Elders: elders, InstanceAddress: d.address, SuccessorAddress: func() string { return d.successor }, Log: log}), log
}

func TestAddressesAnswersEveryOtherLiveDaemon(t *testing.T) {
	cases := []struct {
		name    string
		elders  []string
		daemons *daemons
		want    []string
	}{
		{name: "a daemon alone", daemons: &daemons{}, want: []string{}},
		{name: "an elder that runs", elders: []string{"a"}, daemons: &daemons{running: map[ids.InstanceID]string{"a": "h:1"}}, want: []string{"h:1"}},
		{name: "an elder that ended", elders: []string{"a", "b"}, daemons: &daemons{running: map[ids.InstanceID]string{"b": "h:2"}}, want: []string{"h:2"}},
		{name: "a successor", daemons: &daemons{successor: "h:9"}, want: []string{"h:9"}},
		{name: "an elder and then the successor", elders: []string{"a"},
			daemons: &daemons{running: map[ids.InstanceID]string{"a": "h:1"}, successor: "h:9"}, want: []string{"h:1", "h:9"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			peers, _ := peersOf(tc.daemons, tc.elders...)

			// Act
			got := peers.Addresses()

			// Assert
			if !slices.Equal(got, tc.want) {
				t.Fatalf("Addresses = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestAnElderSeenGoneIsNeverJudgedAgain(t *testing.T) {
	// Arrange
	d := &daemons{}
	peers, _ := peersOf(d, "a")
	peers.Addresses()

	// Act
	peers.Addresses()

	// Assert
	if len(d.judged) != 1 {
		t.Fatalf("judged = %v, want the ended elder asked about once", d.judged)
	}
}

func TestAnElderThatCannotBeJudgedIsLeftOutOfThatAnswerAlone(t *testing.T) {
	// Arrange
	cause := errors.New("the life lock could not be read")
	d := &daemons{running: map[ids.InstanceID]string{"a": "h:1", "b": "h:2"}, err: map[ids.InstanceID]error{"a": cause}}
	peers, log := peersOf(d, "a", "b")

	// Act
	failed := peers.Addresses()
	d.err = nil
	recovered := peers.Addresses()

	// Assert
	if !slices.Equal(failed, []string{"h:2"}) || !slices.Equal(recovered, []string{"h:1", "h:2"}) {
		t.Fatalf("Addresses = %v then %v, want the elder left out once and then answered", failed, recovered)
	}
	logged := dlog.FilterRecords(log.Records(), dlog.RecordQuery{Level: "error", Operation: opPeers})
	if len(logged) != 1 || logged[0].Context["instance"] != "a" || logged[0].Context["cause"] != cause.Error() {
		t.Fatalf("records = %+v, want one ERROR naming the elder and the cause", logged)
	}
}

func TestEldersAnswersEveryInstanceThatRanAtTheBoot(t *testing.T) {
	// Arrange: neither runs any more.
	peers, _ := peersOf(&daemons{}, "a", "b")
	peers.Addresses()

	// Act
	got := peers.Elders()

	// Assert
	if !slices.Equal(got, []string{"a", "b"}) {
		t.Fatalf("Elders = %v, want both, gone or not", got)
	}
}

func TestNewRefusesAMissingDependency(t *testing.T) {
	d := &daemons{}
	complete := Deps{InstanceAddress: d.address, SuccessorAddress: func() string { return "" }, Log: dlog.NewTestLogger()}
	cases := []struct {
		name  string
		strip func(*Deps)
	}{
		{name: "the instance address lookup", strip: func(d *Deps) { d.InstanceAddress = nil }},
		{name: "the successor address source", strip: func(d *Deps) { d.SuccessorAddress = nil }},
		{name: "the logger", strip: func(d *Deps) { d.Log = nil }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			deps := complete
			tc.strip(&deps)
			defer func() {
				// Assert
				if recover() == nil {
					t.Fatal("New did not panic")
				}
			}()

			// Act
			New(deps)
		})
	}
}
