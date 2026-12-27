package integration

import (
	"testing"

	"connectrpc.com/connect"

	"zettel/logging/storesocket"
	storereadv1 "zettel/proto/storeread/v1"
	"zettel/proto/storeread/v1/storereadv1connect"
)

// TestTheReadOnlySocketServesWhatTheProducersWrote: a line a producer wrote
// through the producers' socket is read back, rendered as a history page,
// through the read-only socket beside it, where the daemon dials.
func TestTheReadOnlySocketServesWhatTheProducersWrote(t *testing.T) {
	t.Parallel()
	// Arrange
	store := canonicalStore(t)
	ctx := callContext(t)
	book := t.Name()
	shim := streamProducer(store.client())
	shim.write(ctx, t, shim.responseEntry(book, "read-only"))
	reader := storereadv1connect.NewStoreReadClient(h2cHTTPClient(storesocket.ReadPath(store.socket)), baseURL)

	// Act
	resp, err := reader.ReadHistoryPage(ctx, connect.NewRequest(&storereadv1.ReadHistoryPageRequest{
		Book: agentID(book),
		Position: &storereadv1.ReadHistoryPageRequest_Newest{Newest: &storereadv1.ReadHistoryPageNewest{
			KnownAs: &storereadv1.ReadHistoryPageNewest_Named{Named: &storereadv1.ReadHistoryPageNewestNamed{}},
		}},
	}))

	// Assert
	if err != nil {
		t.Fatalf("ReadHistoryPage: %v", err)
	}
	page := resp.Msg.GetSuccess().GetPage()
	if len(page.GetEntries()) != 1 || page.GetEntries()[0].GetEntry().GetAgentFrame() == nil || page.GetFloor() == nil {
		t.Fatalf("page = %v, want the one seeded frame at the floor", resp.Msg)
	}
}
