package viewapi

// PeerDeliveryEnds is each end of a delivery as the store answered it: the main
// agent id of the session holding that end's record, "" when no recorded
// session holds it.
type PeerDeliveryEnds struct {
	Sender    string
	Recipient string
}
