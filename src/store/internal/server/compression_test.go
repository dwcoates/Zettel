package server

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/reflect/protoreflect"

	conversationv1 "zettel/proto/conversation/v1"
	storev1 "zettel/proto/store/v1"
	"zettel/proto/store/v1/storev1connect"
	storereadv1 "zettel/proto/storeread/v1"
	"zettel/proto/storeread/v1/storereadv1connect"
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

// gzipCases is one unary and one streaming procedure of a service, as far as it
// has each, since the two kinds of call name an encoding in different headers.
func gzipCases(service protoreflect.ServiceDescriptor) []gzipCase {
	var out []gzipCase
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
	return out
}

func TestNoServiceSpeaksGzip(t *testing.T) {
	served := []struct {
		service protoreflect.ServiceDescriptor
		// url mounts the service and answers where.
		url func(t *testing.T) string
		// kinds is how many kinds of call the service has.
		kinds int
	}{
		{storev1.File_store_v1_service_proto.Services().ByName("ShimStore"), func(t *testing.T) string { return newHarness(t, newFakeStore(), 0).url }, 2},
		{storereadv1.File_storeread_v1_service_proto.Services().ByName("StoreRead"), func(t *testing.T) string { return newReadHarness(t, &fakeReadStore{}).url }, 1},
	}
	for _, service := range served {
		cases := gzipCases(service.service)
		if len(cases) != service.kinds {
			t.Fatalf("%s has %d kinds of call, want %d", service.service.FullName(), len(cases), service.kinds)
		}
		for _, tt := range cases {
			t.Run(tt.name, func(t *testing.T) {
				// Arrange
				req, err := http.NewRequest(http.MethodPost, service.url(t)+tt.path, strings.NewReader("{}"))
				if err != nil {
					t.Fatalf("NewRequest: %v", err)
				}
				req.Header.Set("Content-Type", tt.contentType)
				req.Header.Set(tt.encodingHeader, "gzip")

				// Act
				resp, err := http.DefaultClient.Do(req)

				// Assert
				if err != nil {
					t.Fatalf("%s sent gzip: %v", tt.path, err)
				}
				defer resp.Body.Close() //nolint:errcheck // a body read to its end
				body, err := io.ReadAll(resp.Body)
				if err != nil {
					t.Fatalf("reading the answer: %v", err)
				}
				if !strings.Contains(string(body), "unimplemented") || !strings.Contains(string(body), `unknown compression \"gzip\"`) {
					t.Fatalf("%s sent gzip answered %s %s, want it refused as an unknown compression", tt.path, resp.Status, body)
				}
			})
		}
	}
}

// wire keeps the headers of the last call a client made, as they crossed it.
type wire struct {
	next           http.RoundTripper
	asked, replied http.Header
}

func (w *wire) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := w.next.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	w.asked, w.replied = req.Header.Clone(), resp.Header.Clone()
	return resp, nil
}

func TestAClientThatAcceptsGzipIsAnsweredPlainly(t *testing.T) {
	tests := []struct {
		name string
		// call makes one answered call through the client's transport.
		call func(t *testing.T, client *http.Client) error
		// accepts and encoding are the headers this kind of call says what it
		// accepts in, and what it is encoded as.
		accepts, encoding string
	}{
		{
			name: "a producer's unary call",
			call: func(t *testing.T, client *http.Client) error {
				h := newHarness(t, newFakeStore(), 0)
				resp, err := storev1connect.NewShimStoreClient(client, h.url).WriteBatch(context.Background(), connect.NewRequest(&storev1.WriteBatchRequest{
					WriteClass: interactiveClass(),
					Producer:   "claude-shim:test",
					Batch:      &storev1.EntryBatch{Entries: []*storev1.StoreEntry{validEntry("w1", "u1")}},
				}))
				if err == nil && resp.Msg.GetSuccess() == nil {
					return fmt.Errorf("WriteBatch = %v, want the success arm", resp.Msg.GetResult())
				}
				return err
			},
			accepts: "Accept-Encoding", encoding: "Content-Encoding",
		},
		{
			name: "a producer's stream",
			call: func(t *testing.T, client *http.Client) error {
				store := newFakeStore()
				store.bashRun = BashRunReplay{Rows: []BashRowWritten{{RunID: "run-1", Row: bashRow("run-1", true).Row, WriteSeq: 1}}, PinSeq: 1}
				h := newHarness(t, store, 0)
				stream, err := storev1connect.NewShimStoreClient(client, h.url).WatchBashRun(context.Background(), connect.NewRequest(&storev1.WatchBashRunRequest{Run: &conversationv1.AgentActivityId{Value: "run-1"}}))
				if err != nil {
					return err
				}
				defer stream.Close() //nolint:errcheck // a stream read to its end
				rows := 0
				for stream.Receive() {
					rows++
				}
				if err := stream.Err(); err != nil {
					return err
				}
				if rows != 1 {
					return fmt.Errorf("the stream served %d rows, want 1", rows)
				}
				return nil
			},
			accepts: "Connect-Accept-Encoding", encoding: "Connect-Content-Encoding",
		},
		{
			name: "the daemon's unary call",
			call: func(t *testing.T, client *http.Client) error {
				h := newReadHarness(t, &fakeReadStore{opening: &storev1.AgentSessionPage{
					Lines:    []*storev1.StoreLineAt{storeLine("p-2")},
					Boundary: &storev1.AgentSessionPage_Floor{Floor: &storev1.ReadAgentPageFloor{}},
				}})
				resp, err := storereadv1connect.NewStoreReadClient(client, h.url).ReadHistoryPage(context.Background(), connect.NewRequest(&storereadv1.ReadHistoryPageRequest{Book: book("agent-1"), Position: newest(true)}))
				if err == nil && resp.Msg.GetSuccess() == nil {
					return fmt.Errorf("ReadHistoryPage = %v, want the success arm", resp.Msg.GetResult())
				}
				return err
			},
			accepts: "Accept-Encoding", encoding: "Content-Encoding",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			headers := &wire{next: http.DefaultTransport}

			// Act
			err := tt.call(t, &http.Client{Transport: headers})

			// Assert
			if err != nil {
				t.Fatalf("the call: %v", err)
			}
			if got := headers.asked.Get(tt.accepts); got != "gzip" {
				t.Fatalf("the client accepts %q, want gzip, or this shows nothing", got)
			}
			if got := headers.replied.Get(tt.encoding); got != "" {
				t.Fatalf("the answer is encoded %q, want no encoding", got)
			}
		})
	}
}
