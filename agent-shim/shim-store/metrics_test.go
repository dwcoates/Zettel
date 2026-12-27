package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"zettel/logging/metrics"
	"zettel/logging/repeats/repeatstest"
	"zettel/shim-store/internal/db"
	"zettel/shim-store/internal/logging"
	"zettel/shim-store/internal/metricstest"
	"zettel/shim-store/internal/server"
	"zettel/shim-store/internal/testclose"

	"github.com/prometheus/client_golang/prometheus"
)

func TestOpenMetricsSurface(t *testing.T) {
	tests := []struct {
		name      string
		root      func(t *testing.T) string
		wantLevel string
		wantText  string
		wantErr   bool
		wantOpen  bool
	}{
		{name: "off without a root", root: func(*testing.T) string { return "" }, wantLevel: "debug", wantText: "the metrics surface is off"},
		{name: "listening and advertised", root: func(t *testing.T) string { return t.TempDir() }, wantLevel: "info", wantText: "the metrics surface is listening", wantOpen: true},
		{
			name: "a root that cannot hold targets is a boot error",
			root: func(t *testing.T) string {
				root := filepath.Join(t.TempDir(), "root")
				if err := os.WriteFile(root, nil, 0o644); err != nil {
					t.Fatal(err)
				}
				return root
			},
			wantLevel: "error", wantText: "the metrics surface could not open", wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			log, durable := storePprofLogger()
			root := tt.root(t)

			// Act
			surface, err := openMetricsSurface(root, filepath.Join(t.TempDir(), "events.db"), log)
			t.Cleanup(func() { closeMetricsSurface(surface, log) })

			// Assert
			if tt.wantErr != (err != nil) {
				t.Fatalf("err = %v, want error = %v", err, tt.wantErr)
			}
			if tt.wantOpen != (surface != nil) {
				t.Fatalf("surface open = %v, want %v", surface != nil, tt.wantOpen)
			}
			if tt.wantOpen {
				if _, statErr := os.Stat(metrics.TargetPath(root, metrics.ProgramStore)); statErr != nil {
					t.Fatalf("no store target advertised: %v", statErr)
				}
			}
			var found bool
			for _, r := range decodeStoreRecords(t, durable) {
				if r.Operation == "store.metrics" && r.Level == tt.wantLevel && strings.Contains(r.Message, tt.wantText) {
					found = true
				}
			}
			if !found {
				t.Fatalf("records = %+v, want a store.metrics %s record containing %q", decodeStoreRecords(t, durable), tt.wantLevel, tt.wantText)
			}
		})
	}
}

func TestTheStoreSurfaceServesItsDatabaseSize(t *testing.T) {
	// Arrange
	log, _ := storePprofLogger()
	dbPath := filepath.Join(t.TempDir(), "events.db")
	if err := os.WriteFile(dbPath, make([]byte, 2048), 0o644); err != nil {
		t.Fatal(err)
	}
	surface, err := openMetricsSurface(t.TempDir(), dbPath, log)
	if err != nil {
		t.Fatalf("openMetricsSurface: %v", err)
	}
	t.Cleanup(func() { closeMetricsSurface(surface, log) })

	// Act
	resp, err := http.Get("http://" + surface.Addr() + metrics.Path)
	if err != nil {
		t.Fatalf("scrape: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)

	// Assert
	if !strings.Contains(string(body), `zettel_db_bytes{db="events",file="db"} 2048`) {
		t.Fatalf("scrape lacks the database size:\n%s", body)
	}
}

// fakeEnds answers each PeerMessageEnds call from its script in turn, the
// last answer standing once the script runs out. A nil answer with a nil
// error waits for the call's deadline and fails with it.
type fakeEnds struct {
	mu      sync.Mutex
	answers []endsAnswer
	// deadlines records whether each call's context carried a deadline, and
	// remaining how long each bounded call had left of it when it began.
	deadlines []bool
	remaining []time.Duration
}

type endsAnswer struct {
	ends map[string]int64
	err  error
}

func (f *fakeEnds) PeerMessageEnds(ctx context.Context) (map[string]int64, error) {
	f.mu.Lock()
	deadline, bounded := ctx.Deadline()
	f.deadlines = append(f.deadlines, bounded)
	if bounded {
		f.remaining = append(f.remaining, time.Until(deadline))
	}
	answer := f.answers[0]
	if len(f.answers) > 1 {
		f.answers = f.answers[1:]
	}
	f.mu.Unlock()
	if answer.ends == nil && answer.err == nil {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return answer.ends, answer.err
}

// gatherPeerMessages scrapes the collector once and answers its series by end.
func gatherPeerMessages(t *testing.T, c prometheus.Collector) map[string]float64 {
	t.Helper()
	return servedByLabel(t, c, peerMessagesName+`{end=`)
}

// servedByLabel scrapes the collector once and answers the gauges whose key
// starts with prefix, by the label value that ends the key.
func servedByLabel(t *testing.T, c prometheus.Collector, prefix string) map[string]float64 {
	t.Helper()
	got := map[string]float64{}
	for key, sample := range metricstest.Gather(t, c) {
		if rest, ok := strings.CutPrefix(key, prefix); ok {
			got[strings.Trim(rest, `"}`)] = sample.Value
		}
	}
	return got
}

// peerMessageRecords answers the store.metrics.peer-messages records at LEVEL.
func peerMessageRecords(t *testing.T, durable *bytes.Buffer, level string) []storeLogRecord {
	t.Helper()
	var out []storeLogRecord
	for _, r := range decodeStoreRecords(t, durable) {
		if r.Operation == "store.metrics.peer-messages" && r.Level == level {
			out = append(out, r)
		}
	}
	return out
}

func TestThePeerMessageCountIsServedByEnd(t *testing.T) {
	// Arrange
	log, _ := storePprofLogger()
	ends := &fakeEnds{answers: []endsAnswer{{ends: map[string]int64{"sender": 3, "recipient": 2}}}}

	// Act
	got := gatherPeerMessages(t, newPeerMessages(ends, log, peerMessagesTimeout))

	// Assert
	if want := map[string]float64{"sender": 3, "recipient": 2}; !reflect.DeepEqual(got, want) {
		t.Fatalf("series = %v, want %v", got, want)
	}
	if len(ends.deadlines) != 1 || !ends.deadlines[0] {
		t.Fatalf("deadlines = %v, want the one count bounded", ends.deadlines)
	}
}

func TestThePeerMessageBoundIsTwoToThreeTimesItsMeasurement(t *testing.T) {
	// Arrange
	ratio := float64(peerMessagesTimeout) / float64(peerMessagesMeasured)

	// Assert
	if ratio < 2 || ratio > 3 {
		t.Fatalf("peerMessagesTimeout = %v is %.2f times peerMessagesMeasured = %v, want 2 to 3 times", peerMessagesTimeout, ratio, peerMessagesMeasured)
	}
}

func TestAScrapeGivesTheCountItsMeasuredWorstCase(t *testing.T) {
	// Arrange
	log, _ := storePprofLogger()
	ends := &fakeEnds{answers: []endsAnswer{{ends: map[string]int64{"sender": 1, "recipient": 1}}}}

	// Act
	gatherPeerMessages(t, newPeerMessages(ends, log, peerMessagesTimeout))

	// Assert
	if len(ends.remaining) != 1 || ends.remaining[0] < peerMessagesMeasured {
		t.Fatalf("remaining = %v, want the one count given at least the measured %v", ends.remaining, peerMessagesMeasured)
	}
}

func TestAFailedPeerMessageCountOmitsOnlyItsSeriesAndIsRecorded(t *testing.T) {
	tests := []struct {
		name   string
		answer endsAnswer
		cause  string
	}{
		{name: "a storage failure", answer: endsAnswer{err: errors.New("disk I/O error")}, cause: "disk I/O error"},
		{name: "a count past its bound", answer: endsAnswer{}, cause: context.DeadlineExceeded.Error()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			log, durable := storePprofLogger()
			c := newPeerMessages(&fakeEnds{answers: []endsAnswer{tt.answer}}, log, time.Millisecond)

			// Act
			got := gatherPeerMessages(t, c)

			// Assert
			if len(got) != 0 {
				t.Fatalf("series = %v, want none while the count fails", got)
			}
			records := peerMessageRecords(t, durable, "error")
			if len(records) != 1 || !strings.Contains(records[0].Message, "cause="+tt.cause) || !strings.Contains(records[0].Message, "timeout_ms=1 ") ||
				!strings.Contains(records[0].Message, fmt.Sprintf("expected_ms=%d ", peerMessagesMeasured.Milliseconds())) {
				t.Fatalf("records = %+v, want one error naming the cause %q, the bound and its expected time", records, tt.cause)
			}
		})
	}
}

func TestAPeerMessageCountFailureIsRecordedOncePerCause(t *testing.T) {
	// Arrange: the same failure twice, then another.
	log, durable := storePprofLogger()
	first := endsAnswer{err: errors.New("disk I/O error")}
	c := newPeerMessages(&fakeEnds{answers: []endsAnswer{first, first, {err: errors.New("database is locked")}}}, log, peerMessagesTimeout)

	// Act
	for range 3 {
		gatherPeerMessages(t, c)
	}

	// Assert
	records := peerMessageRecords(t, durable, "error")
	if len(records) != 2 || !strings.Contains(records[0].Message, "disk I/O error") || !strings.Contains(records[1].Message, "database is locked") {
		t.Fatalf("records = %+v, want one per cause", records)
	}
}

func TestAPeerMessageCountThatAnswersAgainIsServedAndRecorded(t *testing.T) {
	// Arrange
	log, durable := storePprofLogger()
	fail := endsAnswer{err: errors.New("disk I/O error")}
	c := newPeerMessages(&fakeEnds{answers: []endsAnswer{fail, {ends: map[string]int64{"sender": 1, "recipient": 0}}, fail}}, log, peerMessagesTimeout)
	gatherPeerMessages(t, c)

	// Act
	got := gatherPeerMessages(t, c)
	gatherPeerMessages(t, c)

	// Assert
	if want := map[string]float64{"sender": 1, "recipient": 0}; !reflect.DeepEqual(got, want) {
		t.Fatalf("series = %v, want %v once the count answers", got, want)
	}
	if recovered := peerMessageRecords(t, durable, "info"); len(recovered) != 1 {
		t.Fatalf("info records = %+v, want the recovery recorded once", recovered)
	}
	if failures := peerMessageRecords(t, durable, "error"); len(failures) != 2 {
		t.Fatalf("error records = %+v, want the failure after the recovery recorded again", failures)
	}
}

func TestAPeerMessageCountDuringASwapOfTheFileIsNoFailure(t *testing.T) {
	// Arrange: a failure, a swap, and the same failure again.
	log, durable := storePprofLogger()
	fail := endsAnswer{err: errors.New("disk I/O error")}
	swap := endsAnswer{err: fmt.Errorf("counting: %w: %w", db.ErrReadsStopped, context.DeadlineExceeded)}
	c := newPeerMessages(&fakeEnds{answers: []endsAnswer{fail, swap, fail}}, log, peerMessagesTimeout)
	gatherPeerMessages(t, c)

	// Act
	got := gatherPeerMessages(t, c)
	gatherPeerMessages(t, c)

	// Assert
	if len(got) != 0 {
		t.Fatalf("series = %v, want none during the swap", got)
	}
	if said := peerMessageRecords(t, durable, "info"); len(said) != 1 || !strings.Contains(said[0].Message, "the database file is being replaced") {
		t.Fatalf("info records = %+v, want the swap's one", said)
	}
	if failures := peerMessageRecords(t, durable, "error"); len(failures) != 1 {
		t.Fatalf("error records = %+v, want the one failure recorded once", failures)
	}
}

func TestRegisterPeerMessages(t *testing.T) {
	ends := &fakeEnds{answers: []endsAnswer{{ends: map[string]int64{"sender": 4, "recipient": 0}}}}
	t.Run("the off surface serves nothing", func(t *testing.T) {
		// Arrange
		log, _ := storePprofLogger()

		// Act
		err := registerPeerMessages(nil, ends, log)

		// Assert
		if err != nil {
			t.Fatalf("registerPeerMessages(nil) = %v, want nil", err)
		}
	})
	t.Run("an open surface serves the count", func(t *testing.T) {
		// Arrange
		log, _ := storePprofLogger()
		surface, err := openMetricsSurface(t.TempDir(), filepath.Join(t.TempDir(), "events.db"), log)
		if err != nil {
			t.Fatalf("openMetricsSurface: %v", err)
		}
		t.Cleanup(func() { closeMetricsSurface(surface, log) })

		// Act
		if err := registerPeerMessages(surface, ends, log); err != nil {
			t.Fatalf("registerPeerMessages: %v", err)
		}
		resp, err := http.Get("http://" + surface.Addr() + metrics.Path)
		if err != nil {
			t.Fatalf("scrape: %v", err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)

		// Assert
		if !strings.Contains(string(body), `zettel_peer_messages{end="sender"} 4`) {
			t.Fatalf("scrape lacks the peer message count:\n%s", body)
		}
	})
	t.Run("a second registration is refused and recorded", func(t *testing.T) {
		// Arrange
		log, durable := storePprofLogger()
		surface, err := openMetricsSurface(t.TempDir(), filepath.Join(t.TempDir(), "events.db"), log)
		if err != nil {
			t.Fatalf("openMetricsSurface: %v", err)
		}
		t.Cleanup(func() { closeMetricsSurface(surface, log) })
		if err := registerPeerMessages(surface, ends, log); err != nil {
			t.Fatalf("registerPeerMessages: %v", err)
		}

		// Act
		err = registerPeerMessages(surface, ends, log)

		// Assert
		if err == nil {
			t.Fatal("a second registration must be refused")
		}
		var found bool
		for _, r := range decodeStoreRecords(t, durable) {
			if r.Operation == "store.metrics" && r.Level == "error" && strings.Contains(r.Message, "could not register zettel_peer_messages") {
				found = true
			}
		}
		if !found {
			t.Fatalf("records = %+v, want the refused registration recorded at error", decodeStoreRecords(t, durable))
		}
	})
}

// scraperTimeout is src/metrics/scrape.yml's scrape_timeout. The gate's sandbox
// refuses reads outside this package, so the file cannot be read here.
const scraperTimeout = 10 * time.Second

// TestThePeerMessageCountBoundFitsTheScrape pins the count's bound against the
// scraper's own scrape_timeout: a bound sized to the scrape's measured stalls
// must still leave the scrape room to answer.
func TestThePeerMessageCountBoundFitsTheScrape(t *testing.T) {
	// Arrange
	limit := scraperTimeout / 10

	// Act
	bound := peerMessagesTimeout

	// Assert
	if bound > limit {
		t.Fatalf("peerMessagesTimeout %v exceeds a tenth of the %v scrape_timeout", bound, scraperTimeout)
	}
}

// ---- zettel_db_pages ----

// fakePages answers each PageCounts call from its script in turn. A nil answer
// waits for the call's deadline and fails with it.
type fakePages struct{ answers []*pagesAnswer }

type pagesAnswer struct {
	counts db.PageCounts
	err    error
}

func (f *fakePages) PageCounts(ctx context.Context) (db.PageCounts, error) {
	answer := f.answers[0]
	f.answers = f.answers[1:]
	if answer == nil {
		<-ctx.Done()
		return db.PageCounts{}, ctx.Err()
	}
	return answer.counts, answer.err
}

func TestTheDatabasesPagesAreServedByStateWhileTheyCanBeRead(t *testing.T) {
	const failed, recovered = "reading the database's page counts failed", "the database's page counts answer again"
	served := &pagesAnswer{counts: db.PageCounts{Free: 3, Used: 40}}
	broken := &pagesAnswer{err: errors.New("disk I/O error")}
	swapped := &pagesAnswer{err: fmt.Errorf("reading: %w: %w", db.ErrReadsStopped, context.DeadlineExceeded)}
	const replaced = "one scrape goes without " + dbPagesName + ", because the database file is being replaced"
	pages := map[string]float64{"free": 3, "used": 40}
	none := map[string]float64{}
	tests := []struct {
		name    string
		timeout time.Duration
		answers []*pagesAnswer
		// want is what each scrape serves, one per answer.
		want []map[string]float64
		// records is what each record says, in order.
		records []string
	}{
		{name: "read", timeout: dbPagesTimeout, answers: []*pagesAnswer{served}, want: []map[string]float64{pages}},
		{name: "a storage failure omits the series", timeout: dbPagesTimeout, answers: []*pagesAnswer{broken}, want: []map[string]float64{none}, records: []string{"error " + failed}},
		{name: "a read past its bound", timeout: time.Millisecond, answers: []*pagesAnswer{nil}, want: []map[string]float64{none}, records: []string{"error " + failed}},
		{name: "a swap of the file is no failure and ends none", timeout: dbPagesTimeout, answers: []*pagesAnswer{swapped, broken, swapped, broken},
			want: []map[string]float64{none, none, none, none}, records: []string{"info " + replaced, "error " + failed, "info " + replaced}},
		{name: "a swap that outlasts a scrape is a failure", timeout: dbPagesTimeout, answers: []*pagesAnswer{swapped, swapped, swapped},
			want: []map[string]float64{none, none, none}, records: []string{"info " + replaced, "error " + failed}},
		{name: "one record per cause", timeout: dbPagesTimeout, answers: []*pagesAnswer{broken, broken}, want: []map[string]float64{none, none}, records: []string{"error " + failed}},
		{name: "a recovery is recorded, and the next failure again", timeout: dbPagesTimeout, answers: []*pagesAnswer{broken, served, broken},
			want: []map[string]float64{none, pages, none}, records: []string{"error " + failed, "info " + recovered, "error " + failed}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			durable := &repeatstest.Capture{} // a record said again is a line of its own
			log := logging.New(durable, io.Discard, true)
			c := newDBPages(&fakePages{answers: tt.answers}, log, tt.timeout)

			// Act
			var got []map[string]float64
			for range tt.want {
				got = append(got, servedByLabel(t, c, dbPagesName+`{db="events",state=`))
			}

			// Assert
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("served = %v, want %v", got, tt.want)
			}
			records := decodeStoreRecords(t, bytes.NewBufferString(strings.Join(durable.Lines(), "")))
			if len(records) != len(tt.records) {
				t.Fatalf("records = %+v, want %v", records, tt.records)
			}
			for i, r := range records {
				if said := r.Level + " " + r.Message; r.Operation != "store.metrics.db-pages" || !strings.HasPrefix(said, tt.records[i]) {
					t.Fatalf("record %d = %+v, want %q", i, r, tt.records[i])
				}
			}
		})
	}
}

func TestAPageCountFailureNamesItsCauseAndBound(t *testing.T) {
	// Arrange
	log, durable := storePprofLogger()
	c := newDBPages(&fakePages{answers: []*pagesAnswer{nil}}, log, time.Millisecond)

	// Act
	servedByLabel(t, c, dbPagesName)

	// Assert
	records := decodeStoreRecords(t, durable)
	if len(records) != 1 || !strings.Contains(records[0].Message, "timeout_ms=1 cause="+context.DeadlineExceeded.Error()) {
		t.Fatalf("records = %+v, want the bound and the cause", records)
	}
}

// ---- the store's own series on its surface ----

func TestTheStoresOwnSeriesAreRegistered(t *testing.T) {
	log, durable := storePprofLogger()
	database, err := db.Open(filepath.Join(t.TempDir(), "events.db"), log)
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { testclose.OrFail(t, database) })
	srv, readSrv := server.New(database, log, 0), server.NewRead(database.ReadOnly(), log)
	registrations := []struct {
		name     string
		register func(*metrics.Server) error
		// serves is a series a scrape holds before any request; empty when none is.
		serves string
		// refusal is what a second registration's record names.
		refusal string
	}{
		{
			name:     "the database's",
			register: func(s *metrics.Server) error { return registerDatabaseMetrics(s, database, log) },
			serves:   `zettel_db_pages{db="events",state="free"}`, refusal: "could not register the database's series",
		},
		{
			name:     "both faces' requests",
			register: func(s *metrics.Server) error { return registerRequestMetrics(s, srv, readSrv, log) },
			refusal:  "could not register the producers' face's request series",
		},
	}
	for _, tt := range registrations {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			surface, err := openMetricsSurface(t.TempDir(), filepath.Join(t.TempDir(), "events.db"), log)
			if err != nil {
				t.Fatalf("openMetricsSurface: %v", err)
			}
			t.Cleanup(func() { closeMetricsSurface(surface, log) })

			// Act
			off, first, second := tt.register(nil), tt.register(surface), tt.register(surface)

			// Assert
			if off != nil || first != nil || second == nil {
				t.Fatalf("off = %v, first = %v, second = %v, want only the second registration refused", off, first, second)
			}
			if _, served := metricstest.Gather(t, surface.Registry())[tt.serves]; tt.serves != "" && !served {
				t.Fatalf("the surface serves no %s", tt.serves)
			}
			var recorded bool
			for _, r := range decodeStoreRecords(t, durable) {
				recorded = recorded || r.Operation == "store.metrics" && r.Level == "error" && strings.Contains(r.Message, tt.refusal)
			}
			if !recorded {
				t.Fatalf("records = %+v, want the refusal recorded at error as %q", decodeStoreRecords(t, durable), tt.refusal)
			}
		})
	}
}
