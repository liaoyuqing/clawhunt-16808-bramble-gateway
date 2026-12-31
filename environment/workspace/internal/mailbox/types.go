// Package mailbox holds the shared record types written to the tenant logs.
package mailbox

const RecMessage = "msg"

// Record is one message in a tenant mailbox. Seq is 1-based and contiguous per
// tenant. ID is the dedupe key: the gateway uses "c:<tenant>:<client_msg_id>"
// and the migration bridge uses "feed:<tenant>:<legacy_message_id>".
type Record struct {
	Kind   string `json:"k"`
	Seq    int64  `json:"seq"`
	ID     string `json:"id"`
	Room   string `json:"room"`
	Sender string `json:"sender"`
	Text   string `json:"text"`
	TS     int64  `json:"ts"`
}

// CutoverInfo is the committed cutover marker of one tenant.
type CutoverInfo struct {
	Tenant string `json:"tenant"`
	Epoch  int64  `json:"epoch"`
	Mark   int64  `json:"mark"`
	At     string `json:"at"`
}
