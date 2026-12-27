package db

import (
	"context"
	"fmt"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"zettel/shim-store/internal/logging"
)

// THE DATABASE'S OWN SERIES. The store's metrics surface serves them
// (main.go), and skills/zettel-metrics/CATALOG.md documents each one.
//
// RECORDING NEVER LOCKS AND NEVER READS. Every series a write path records is
// resolved here, when the DB is made, and kept in maps nothing writes again, so
// a recording is atomic arithmetic on a value already in hand: no lookup under
// a vector's lock, which a scrape also holds, and no I/O. The WAL frames come
// from the WAL-index reading every writer's release already makes, and the two
// series of the open blocks are read at the scrape from what they already count.

const (
	writeQueueSecondsName     = "zettel_store_write_queue_seconds"
	writeExecSecondsName      = "zettel_store_write_exec_seconds"
	rowsTotalName             = "zettel_store_rows_total"
	walFramesTotalName        = "zettel_store_wal_frames_total"
	checkpointSecondsName     = "zettel_store_checkpoint_seconds"
	checkpointFramesTotalName = "zettel_store_checkpoint_frames_total"
	fragmentsDeliveredName    = "zettel_store_fragments_delivered_total"
	openTextBytesName         = "zettel_store_open_text_bytes"
	rowWritten                = "written"
	rowAbsorbed               = "absorbed"
	rowRestamped              = "restamped"
	rowRetired                = "retired"
	rowSkipped                = "skipped"
	rowUnplaced               = "unplaced"
	checkpointCopied          = "copied"
	checkpointPinned          = "pinned"
	checkpointFailed          = "failed"
	checkpointCanceled        = "canceled"
)

// LatencyBuckets span every duration the store measures, from an uncontended
// write slot or an indexed read (tens of microseconds) to a write queued
// behind a stalled host. Above a millisecond they are zettel_rpc_seconds'.
var LatencyBuckets = []float64{0.0001, 0.00025, 0.0005, 0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}

// writeKey is one kind of write transaction: the queue it takes into the one
// writer, spelled as the timing record spells it, and its statement family.
type writeKey struct{ class, statement string }

// timedWrites is every kind of write transaction the store runs, and the one turn
// with the writer that commits nothing: a batch of streamed fragments reading a
// block back from its row (takeBackAndDeliver), in the class of its batch.
var timedWrites = []writeKey{
	{WriteInteractive.String(), StatementOpenBlock},
	{WriteBulk.String(), StatementOpenBlock},
	{WriteInteractive.String(), StatementWriteBatch},
	{WriteBulk.String(), StatementWriteBatch},
	{WriteBulk.String(), StatementLedgerSweep},
	{WriteBulk.String(), StatementHookSweep},
	{WriteBulk.String(), StatementOpenText},
	{WriteBulk.String(), StatementSchemaBuild},
}

// writeSeries is where one kind of write transaction is recorded.
type writeSeries struct{ queue, exec prometheus.Observer }

// checkpointKey is one way a checkpoint ended, by what triggered it.
type checkpointKey struct {
	trigger CheckpointTrigger
	outcome string
}

// storeMetrics is the database's collectors and their resolved series.
type storeMetrics struct {
	collectors []prometheus.Collector

	writes           map[writeKey]writeSeries
	rows             map[string]prometheus.Counter
	walFrames        prometheus.Counter
	checkpoints      map[checkpointKey]prometheus.Observer
	checkpointFrames map[CheckpointTrigger]prometheus.Counter
}

func newStoreMetrics(open *openBlocks) *storeMetrics {
	queue := prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: writeQueueSecondsName, Buckets: LatencyBuckets,
		Help: "How long each write transaction waited for the store's one writer, by write class and statement family."}, []string{"write_class", "statement"})
	exec := prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: writeExecSecondsName, Buckets: LatencyBuckets,
		Help: "How long each write transaction ran once it had the store's one writer, by write class and statement family."}, []string{"write_class", "statement"})
	rows := prometheus.NewCounterVec(prometheus.CounterOpts{Name: rowsTotalName,
		Help: "Rows the committed write batches carried, by what the store did with each."}, []string{"outcome"})
	walFrames := prometheus.NewCounter(prometheus.CounterOpts{Name: walFramesTotalName,
		Help: "Frames the store's commits appended to its write-ahead log."})
	checkpoints := prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: checkpointSecondsName, Buckets: LatencyBuckets,
		Help: "How long each checkpoint of the write-ahead log took, less its waits for the writer, by trigger and outcome."}, []string{"trigger", "outcome"})
	checkpointFrames := prometheus.NewCounterVec(prometheus.CounterOpts{Name: checkpointFramesTotalName,
		Help: "Write-ahead log frames the checkpoints copied into the database, by trigger."}, []string{"trigger"})
	delivered := prometheus.NewCounterFunc(prometheus.CounterOpts{Name: fragmentsDeliveredName,
		Help: "Streamed fragments handed to the watchers without being stored."}, func() float64 { fragments, _ := open.counts(); return float64(fragments) })
	openText := prometheus.NewGaugeFunc(prometheus.GaugeOpts{Name: openTextBytesName,
		Help: "Bytes of text the store holds in memory for the blocks still open."}, func() float64 { _, held := open.counts(); return float64(held) })

	m := &storeMetrics{
		collectors:       []prometheus.Collector{queue, exec, rows, walFrames, checkpoints, checkpointFrames, delivered, openText},
		writes:           map[writeKey]writeSeries{},
		rows:             map[string]prometheus.Counter{},
		walFrames:        walFrames,
		checkpoints:      map[checkpointKey]prometheus.Observer{},
		checkpointFrames: map[CheckpointTrigger]prometheus.Counter{},
	}
	for _, key := range timedWrites {
		m.writes[key] = writeSeries{queue: queue.WithLabelValues(key.class, key.statement), exec: exec.WithLabelValues(key.class, key.statement)}
	}
	for _, outcome := range []string{rowWritten, rowAbsorbed, rowRestamped, rowRetired, rowSkipped, rowUnplaced} {
		m.rows[outcome] = rows.WithLabelValues(outcome)
	}
	for _, trigger := range []CheckpointTrigger{TriggerGrowth, TriggerIdle} {
		m.checkpointFrames[trigger] = checkpointFrames.WithLabelValues(string(trigger))
		for _, outcome := range []string{checkpointCopied, checkpointPinned, checkpointFailed, checkpointCanceled} {
			m.checkpoints[checkpointKey{trigger, outcome}] = checkpoints.WithLabelValues(string(trigger), outcome)
		}
	}
	return m
}

// series is the resolved series KEY names. A key with none is a kind of work
// added without its series, which is a bug here and never a caller's.
func series[K comparable, V any](resolved map[K]V, key K) V {
	found, ok := resolved[key]
	if !ok {
		panic(fmt.Sprintf("shim-store db: no metric series is declared for %+v", key))
	}
	return found
}

// observeWrite records one write transaction's queue wait and execution time,
// the readings its store.db.write-timing record carries.
func (m *storeMetrics) observeWrite(class, statement string, queued, exec time.Duration) {
	s := series(m.writes, writeKey{class, statement})
	s.queue.Observe(queued.Seconds())
	s.exec.Observe(exec.Seconds())
}

// countRows records what one COMMITTED write_batch transaction did with its
// rows.
func (m *storeMetrics) countRows(result WriteResult) {
	series(m.rows, rowWritten).Add(float64(result.Written))
	series(m.rows, rowAbsorbed).Add(float64(result.Absorbed))
	series(m.rows, rowRestamped).Add(float64(result.Restamped))
	series(m.rows, rowRetired).Add(float64(result.Retired))
	series(m.rows, rowSkipped).Add(float64(len(result.Skipped)))
	series(m.rows, rowUnplaced).Add(float64(len(result.Unplaced)))
}

// observeCheckpoint records one checkpoint that had frames to copy, or failed
// before it could tell. A skip ran no checkpoint and is not one, and neither is
// a run that SQLite answered it could not make.
func (m *storeMetrics) observeCheckpoint(result CheckpointResult, err error, took time.Duration) {
	if result.Skipped || result.Collided {
		return
	}
	outcome := checkpointCopied
	switch {
	case IsContextError(err):
		outcome = checkpointCanceled
	case err != nil:
		outcome = checkpointFailed
	case result.Copied <= 0:
		outcome = checkpointPinned
	default:
		series(m.checkpointFrames, result.Trigger).Add(float64(result.Copied))
	}
	series(m.checkpoints, checkpointKey{result.Trigger, outcome}).Observe(took.Seconds())
}

// framesAppended is how many frames were committed to the log between two
// readings of its WAL-index. The frames metric counts between consecutive
// releases of the one writer, and the checkpoint job's growth trigger from its
// last checkpoint.
//
// A LOG THAT RESTARTED BEGINS AGAIN FROM ITS FIRST FRAME, so everything it
// holds is new. Nothing before the restart is missed when the release before it
// read the log, since a log restarts only as a write transaction begins; frames
// a FAILED reading left behind are lost if the log then restarts. The salt says it
// restarted; a count that fell says the same.
func framesAppended(before, after walIndex) uint32 {
	if after.salt != before.salt || after.frames < before.frames {
		return after.frames
	}
	return after.frames - before.frames
}

// Describe implements prometheus.Collector.
func (m *storeMetrics) Describe(ch chan<- *prometheus.Desc) {
	for _, c := range m.collectors {
		c.Describe(ch)
	}
}

// Collect implements prometheus.Collector.
func (m *storeMetrics) Collect(ch chan<- prometheus.Metric) {
	for _, c := range m.collectors {
		c.Collect(ch)
	}
}

// Metrics is the collector of the series the database's own work recorded.
// Collecting it reads no database.
func (d *DB) Metrics() prometheus.Collector { return d.metrics }

// PageCounts is how the database file's pages are used: how many are FREE (on
// the freelist, to be reused before the file grows) and how many hold content.
type PageCounts struct{ Free, Used int64 }

// pageCountsSQL reads both of SQLite's own counts from the file's header, in
// one statement and so in one snapshot. It costs a page whatever the size of
// the store.
const pageCountsSQL = `SELECT f.freelist_count, p.page_count - f.freelist_count FROM pragma_freelist_count f, pragma_page_count p`

// PageCounts reads the database's page counts, on the read pool.
//
// IT RECORDS NOTHING ON FAILURE, as PeerMessageEnds does not: its one caller,
// the metrics surface's scrape, owns the failure's record, once per cause.
func (d *DB) PageCounts(ctx context.Context) (PageCounts, error) {
	base := logging.Fields{Operation: "store.db.page-counts"}
	started := d.mono()
	var counts PageCounts
	if err := d.read.queryRow(ctx, []any{&counts.Free, &counts.Used}, pageCountsSQL); err != nil {
		return PageCounts{}, storagef(err, "reading the database's page counts")
	}
	d.observeQuery(StatementPageCounts, "", base, started, 1)
	d.traceStatement(ctx, StatementPageCounts, "", base, 1)
	return counts, nil
}
