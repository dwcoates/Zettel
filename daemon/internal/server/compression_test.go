package server

import (
	"io"
	"net/http"
	"strings"
	"testing"

	zettelv1 "zettel/proto/zettel/v1"
	"zettel/proto/zettel/v1/zettelv1connect"
)

// gzipCase is one procedure sent a request encoded as gzip.
type gzipCase struct {
	name string
	path string
	// contentType and encodingHeader are how the procedure's kind of call names
	// its codec and its encoding.
	contentType    string
	encodingHeader string
}

// gzipCases is one unary and one streaming procedure of every service the
// daemon's mux serves, as far as each has one, since the two kinds of call
// negotiate an encoding through different headers. It is derived from
// servedServices, the only services mountService mounts, so a service added
// there is held to this test the day it lands.
func gzipCases() []gzipCase {
	var out []gzipCase
	for _, service := range servedServices {
		var unary, streaming bool
		methods := service.Methods()
		for i := 0; i < methods.Len(); i++ {
			method := methods.Get(i)
			path := "/" + string(service.FullName()) + "/" + string(method.Name())
			switch {
			case method.IsStreamingClient():
			case method.IsStreamingServer() && !streaming:
				streaming = true
				out = append(out, gzipCase{string(method.FullName()), path, "application/connect+json", "Connect-Content-Encoding"})
			case !method.IsStreamingServer() && !unary:
				unary = true
				out = append(out, gzipCase{string(method.FullName()), path, "application/json", "Content-Encoding"})
			}
		}
	}
	return out
}

// TestNoServiceSpeaksGzip pins that every service on the daemon's mux leaves
// compression out: a request sent as gzip is refused as an encoding the
// handler does not know.
func TestNoServiceSpeaksGzip(t *testing.T) {
	for _, tc := range gzipCases() {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t)
			req, err := http.NewRequest(http.MethodPost, h.HTTP.URL+tc.path, strings.NewReader("{}"))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", tc.contentType)
			req.Header.Set(tc.encodingHeader, "gzip")

			// Act.
			resp, err := h.HTTP.Client().Do(req)

			// Assert.
			if err != nil {
				t.Fatalf("%s sent gzip: %v", tc.path, err)
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(body), `unknown compression \"gzip\"`) {
				t.Fatalf("%s sent gzip answered %s %s, want it refused as an unknown compression", tc.path, resp.Status, body)
			}
		})
	}
}

// TestAnAnswerIsNeverCompressed pins the answer's half: a client that accepts
// gzip is answered with the plain message.
func TestAnAnswerIsNeverCompressed(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	h.Health.daemon = &zettelv1.DaemonHealthResponse{}
	req, err := http.NewRequest(http.MethodPost, h.HTTP.URL+zettelv1connect.ZettelDaemonHealthProcedure, strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept-Encoding", "gzip")

	// Act.
	resp, err := h.HTTP.Client().Do(req)

	// Assert.
	if err != nil {
		t.Fatalf("DaemonHealth accepting gzip: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("DaemonHealth accepting gzip answered %s, want 200", resp.Status)
	}
	if got := resp.Header.Get("Content-Encoding"); got != "" {
		t.Fatalf("the answer is encoded %q, want no encoding", got)
	}
}
