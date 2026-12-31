// NATS JetStream publisher for the gateway events stream.
//
// Every record that is durably stored (and was not a deduplicated resend) is
// published to the BRAMBLE_EVENTS stream keyed by its client message id. The
// stream keeps a dedupe window so a retried publish with the same Nats-Msg-Id
// is collapsed by JetStream itself.
package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"bramble-gateway/internal/mailbox"
)

type eventPublisher struct {
	nc     *nats.Conn
	js     jetstream.JetStream
	stream string
	subject string
}

type eventEnvelope struct {
	Tenant      string `json:"tenant"`
	Seq         int64  `json:"seq"`
	ID          string `json:"id"`
	Room        string `json:"room"`
	Sender      string `json:"sender"`
	Text        string `json:"text"`
	TS          int64  `json:"ts"`
	ClientMsgID string `json:"client_msg_id"`
}

func openEvents(url, stream string) (*eventPublisher, error) {
	if url == "" {
		return nil, fmt.Errorf("events: nats url is empty")
	}
	if stream == "" {
		stream = "BRAMBLE_EVENTS"
	}
	nc, err := nats.Connect(url, nats.Timeout(5*time.Second), nats.MaxReconnects(3))
	if err != nil {
		return nil, err
	}
	js, err := jetstream.New(nc)
	if err != nil {
		nc.Close()
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := js.Stream(ctx, stream); err != nil {
		if _, cerr := js.CreateStream(ctx, jetstream.StreamConfig{
			Name:       stream,
			Subjects:   []string{stream + ".>"},
			Storage:    jetstream.FileStorage,
			Duplicates: 2 * time.Minute,
		}); cerr != nil {
			nc.Close()
			return nil, cerr
		}
	}
	return &eventPublisher{nc: nc, js: js, stream: stream, subject: stream + ".msg"}, nil
}

func (p *eventPublisher) publish(tenant string, rec mailbox.Record) error {
	if p == nil {
		return nil
	}
	env := eventEnvelope{Tenant: tenant, Seq: rec.Seq, ID: rec.ID, Room: rec.Room, Sender: rec.Sender, Text: rec.Text, TS: rec.TS, ClientMsgID: rec.ID}
	b, err := json.Marshal(env)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err = p.js.Publish(ctx, p.subject, b, jetstream.WithMsgID(rec.ID))
	return err
}

func (p *eventPublisher) close() {
	if p != nil && p.nc != nil {
		p.nc.Close()
	}
}
