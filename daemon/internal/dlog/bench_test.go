package dlog

import (
	"io"
	"path/filepath"
	"testing"
)

// The two costs of the daemon's record writer: a record that repeats the one
// before it, and one that differs from every other.

func BenchmarkRepeatedRecord(b *testing.B) { benchmarkRecords(b, func(int) int { return 0 }) }

func BenchmarkDistinctRecord(b *testing.B) { benchmarkRecords(b, func(i int) int { return i }) }

func benchmarkRecords(b *testing.B, vary func(int) int) {
	s, err := openSurfaces(filepath.Join(b.TempDir(), "daemon.run.log"), LevelInfo, io.Discard)
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()
	log := s.Global().With(Context{KeyWorkspaceID: "0123456789abcdef", KeyWorkspaceDir: "/tmp/bench"})
	b.ReportAllocs()
	b.ResetTimer()
	for i := range b.N {
		log.Info("daemon.bench.record", "handled {what} number {number}", Context{
			"what": "a request", "number": vary(i), "ok": true, "path": "/v1/bench/records", "peer": "daemon",
		})
	}
}
