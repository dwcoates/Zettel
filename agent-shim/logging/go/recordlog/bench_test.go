package recordlog

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	sharedlogging "zettel/logging"
)

// The two costs of the shared record writer: a record that repeats the one
// before it, and one that differs from every other.

func BenchmarkRepeatedRecord(b *testing.B) { benchmarkRecords(b, func(int) int { return 0 }) }

func BenchmarkDistinctRecord(b *testing.B) { benchmarkRecords(b, func(i int) int { return i }) }

func benchmarkRecords(b *testing.B, vary func(int) int) {
	file, err := sharedlogging.OpenRotatingPair(filepath.Join(b.TempDir(), "bench.log"), 1<<30, 1, func(f sharedlogging.RollFailure) { b.Error(&f) })
	if err != nil {
		b.Fatal(err)
	}
	defer file.Close()
	log := New("tests", file, os.Stderr, sharedlogging.FixedWindow(sharedlogging.LevelInfo), time.Now).
		With(Context{"socket": "/tmp/bench.sock", "runs": "/tmp/runs"})
	b.ReportAllocs()
	b.ResetTimer()
	for i := range b.N {
		log.Info("bench.record", "handled {what} number {number}", Context{
			"what": "a request", "number": vary(i), "ok": true, "path": "/v1/bench/records", "peer": "daemon",
		})
	}
}
