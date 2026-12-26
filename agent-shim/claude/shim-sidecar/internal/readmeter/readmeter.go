// Package readmeter counts the bytes this process reads out of the vendor's
// transcripts and task spools.
//
// THE COUNTER IS ONE PER PROCESS, not one per reader, because the reads are
// made by plain functions in four packages (the tailer, a handler, discovery,
// the rotation hold), and a total that one of them forgot to be handed would
// be wrong without saying so.
package readmeter

import (
	"io"
	"strings"

	"github.com/prometheus/client_golang/prometheus"
)

// Name is the counter's series.
const Name = "zettel_sidecar_read_bytes_total"

// The values of the counter's `file` label.
const (
	fileTranscript = "transcript"
	fileSpool      = "spool"
)

var bytesRead = prometheus.NewCounterVec(prometheus.CounterOpts{
	Name: Name,
	Help: "Bytes the sidecar read out of the vendor's transcripts and task spools, by file (transcript, spool).",
}, []string{"file"})

// Collector is the counter, for the sidecar's metrics surface.
func Collector() prometheus.Collector { return bytesRead }

// Add counts n bytes read from path.
func Add(path string, n int) {
	file := fileTranscript
	if strings.HasSuffix(path, ".output") {
		file = fileSpool
	}
	bytesRead.WithLabelValues(file).Add(float64(n))
}

// Reader counts every byte read from r as read from path.
func Reader(path string, r io.Reader) io.Reader { return &reader{path: path, r: r} }

type reader struct {
	path string
	r    io.Reader
}

func (m *reader) Read(p []byte) (int, error) {
	n, err := m.r.Read(p)
	Add(m.path, n)
	return n, err
}
