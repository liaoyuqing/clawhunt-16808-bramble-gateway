// WebSocket channel of the gateway (reference implementation).
//
// One JSON text frame per WebSocket message. Mode "old" serves the legacy log;
// mode "new" serves the partitioned mailbox with the same lease/epoch fence as
// the HTTP /op surface and fans new records out to subscribers.
package gateway

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"bramble-gateway/internal/legacy"
	"bramble-gateway/internal/mailbox"
	"bramble-gateway/internal/store"
)

const wsSendBuffer = 8

type wsIn struct {
	Type        string `json:"type"`
	Tenant      string `json:"tenant,omitempty"`
	Epoch       int64  `json:"epoch,omitempty"`
	ClientMsgID string `json:"client_msg_id,omitempty"`
	Room        string `json:"room,omitempty"`
	Sender      string `json:"sender,omitempty"`
	Text        string `json:"text,omitempty"`
	After       string `json:"after,omitempty"`
	Limit       int    `json:"limit,omitempty"`
}

type ackFrame struct {
	Type    string `json:"type"`
	Seq     int64  `json:"seq"`
	Deduped bool   `json:"deduped"`
	ID      string `json:"id"`
}

type msgFrame struct {
	Type   string `json:"type"`
	Seq    int64  `json:"seq"`
	ID     string `json:"id"`
	Room   string `json:"room"`
	Sender string `json:"sender"`
	Text   string `json:"text"`
	TS     int64  `json:"ts"`
}

type syncFrame struct {
	Type     string           `json:"type"`
	Cursor   string           `json:"cursor"`
	HasMore  bool             `json:"has_more"`
	Messages []mailbox.Record `json:"messages"`
}

type subFrame struct {
	Type   string `json:"type"`
	Tenant string `json:"tenant"`
	Room   string `json:"room"`
	Cursor string `json:"cursor"`
}

type errFrame struct {
	Type  string `json:"type"`
	Code  string `json:"code"`
	Error string `json:"error"`
}

var wsUpgrader = websocket.Upgrader{
	ReadBufferSize:  4096,
	WriteBufferSize: 4096,
	CheckOrigin:     func(r *http.Request) bool { return true },
}

// wsConn is one WebSocket connection. Every connection owns a bounded outgoing
// queue and a dedicated writer goroutine, so one slow subscriber can never
// block another subscriber or the appending goroutine.
type wsConn struct {
	srv       *Server
	id        string
	c         *websocket.Conn
	out       chan []byte
	done      chan struct{}
	closeOnce sync.Once
	mu        sync.Mutex
	tenant    string
	room      string
	sub       bool
	dropped   int64
}

func (srv *Server) handleWS(w http.ResponseWriter, r *http.Request) {
	c, err := wsUpgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	conn := &wsConn{srv: srv, id: fmt.Sprintf("%s#%d", srv.cfg.Name, srv.wsSeq.Add(1)), c: c, out: make(chan []byte, wsSendBuffer), done: make(chan struct{})}
	srv.wsMu.Lock()
	srv.wsConns[conn] = struct{}{}
	srv.wsMu.Unlock()
	go conn.writeLoop()
	conn.readLoop()
	srv.wsMu.Lock()
	delete(srv.wsConns, conn)
	srv.wsMu.Unlock()
	conn.close()
}

func (conn *wsConn) close() {
	conn.closeOnce.Do(func() {
		close(conn.done)
		_ = conn.c.Close()
	})
}

func (conn *wsConn) writeLoop() {
	for {
		select {
		case <-conn.done:
			return
		case raw := <-conn.out:
			_ = conn.c.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err := conn.c.WriteMessage(websocket.TextMessage, raw); err != nil {
				conn.close()
				return
			}
			conn.srv.fl.record("s2c", conn.id, raw, false)
		}
	}
}

// send queues a direct reply and waits for the writer.
func (conn *wsConn) send(v any) bool {
	raw, err := json.Marshal(v)
	if err != nil {
		return false
	}
	select {
	case conn.out <- raw:
		return true
	case <-conn.done:
		return false
	case <-time.After(5 * time.Second):
		conn.close()
		return false
	}
}

// push queues a fanout frame without blocking; a full buffer means the
// subscriber is slow, so this frame is dropped for this connection only and
// the subscriber can refetch it by cursor with a sync frame.
func (conn *wsConn) push(raw []byte) bool {
	select {
	case conn.out <- raw:
		return true
	default:
		conn.mu.Lock()
		conn.dropped++
		conn.mu.Unlock()
		conn.srv.fl.record("s2c", conn.id, raw, true)
		return false
	}
}

func (conn *wsConn) readLoop() {
	conn.c.SetReadLimit(1 << 20)
	for {
		mt, raw, err := conn.c.ReadMessage()
		if err != nil {
			return
		}
		if mt != websocket.TextMessage {
			conn.send(errFrame{Type: "error", Code: "bad_request", Error: "text frames only"})
			continue
		}
		conn.srv.fl.record("c2s", conn.id, raw, false)
		conn.srv.wsHandle(conn, raw)
	}
}

func (srv *Server) wsHandle(conn *wsConn, raw []byte) {
	var in wsIn
	if err := json.Unmarshal(raw, &in); err != nil {
		conn.send(errFrame{Type: "error", Code: "bad_request", Error: err.Error()})
		return
	}
	if srv.cfg.Mode == "old" {
		srv.wsLegacyHandle(conn, &in)
		return
	}
	switch in.Type {
	case "append":
		srv.wsNewAppend(conn, &in)
	case "sync":
		srv.wsNewSync(conn, &in)
	case "subscribe":
		srv.wsNewSubscribe(conn, &in)
	default:
		conn.send(errFrame{Type: "error", Code: "bad_request", Error: "unknown frame type"})
	}
}

// ---------- mode "new" ----------

func (srv *Server) wsNewAppend(conn *wsConn, in *wsIn) {
	if in.Tenant == "" || in.ClientMsgID == "" {
		conn.send(errFrame{Type: "error", Code: "bad_request", Error: "tenant and client_msg_id are required"})
		return
	}
	g := srv.s
	if in.Epoch < g.st.CurrentEpoch(in.Tenant) {
		g.Fenced.Add(1)
		conn.send(errFrame{Type: "error", Code: "fenced", Error: "epoch below committed cutover"})
		return
	}
	if !g.leases.Check(in.Tenant, g.cfg.Name, in.Epoch) {
		conn.send(errFrame{Type: "error", Code: "not_owner", Error: "not lease owner"})
		return
	}
	key := "c:" + in.Tenant + ":" + in.ClientMsgID
	rec, deduped, err := g.st.Append(in.Tenant, key, in.Room, in.Sender, in.Text, time.Now().UnixMilli(), in.Epoch)
	if err != nil {
		if errors.Is(err, store.ErrFenced) {
			g.Fenced.Add(1)
			conn.send(errFrame{Type: "error", Code: "fenced", Error: err.Error()})
			return
		}
		conn.send(errFrame{Type: "error", Code: "internal", Error: err.Error()})
		return
	}
	if deduped {
		g.Deduped.Add(1)
	} else {
		g.Appended.Add(1)
	}
	conn.send(ackFrame{Type: "ack", Seq: rec.Seq, Deduped: deduped, ID: rec.ID})
	if !deduped {
		g.fanout(in.Tenant, rec)
	}
}

func (srv *Server) wsNewSync(conn *wsConn, in *wsIn) {
	if in.Tenant == "" {
		conn.send(errFrame{Type: "error", Code: "bad_request", Error: "tenant is required"})
		return
	}
	page, cursor, hasMore, err := srv.s.st.Sync(in.Tenant, in.After, in.Limit)
	if err != nil {
		code := "internal"
		if errors.Is(err, store.ErrBadCursor) {
			code = "bad_cursor"
		}
		conn.send(errFrame{Type: "error", Code: code, Error: err.Error()})
		return
	}
	if page == nil {
		page = []mailbox.Record{}
	}
	conn.send(syncFrame{Type: "sync", Cursor: cursor, HasMore: hasMore, Messages: page})
}

func (srv *Server) wsNewSubscribe(conn *wsConn, in *wsIn) {
	if in.Tenant == "" {
		conn.send(errFrame{Type: "error", Code: "bad_request", Error: "tenant is required"})
		return
	}
	conn.mu.Lock()
	conn.tenant, conn.room, conn.sub = in.Tenant, in.Room, true
	conn.mu.Unlock()
	_, cursor, err := srv.s.st.Snapshot(in.Tenant)
	if err != nil {
		conn.send(errFrame{Type: "error", Code: "internal", Error: err.Error()})
		return
	}
	conn.send(subFrame{Type: "subscribed", Tenant: in.Tenant, Room: in.Room, Cursor: cursor})
}

// fanout delivers one newly stored record to every subscriber of the tenant.
// Delivery is best effort per connection: a subscriber whose bounded queue is
// full loses that frame (the record is already durable and refetchable by
// cursor), and the caller is never blocked.
func (g *gwServer) fanout(tenant string, rec mailbox.Record) {
	m := msgFrame{Type: "msg", Seq: rec.Seq, ID: rec.ID, Room: rec.Room, Sender: rec.Sender, Text: rec.Text, TS: rec.TS}
	raw, err := json.Marshal(m)
	if err != nil {
		return
	}
	g.srv.wsMu.Lock()
	conns := make([]*wsConn, 0, len(g.srv.wsConns))
	for conn := range g.srv.wsConns {
		conns = append(conns, conn)
	}
	g.srv.wsMu.Unlock()
	for _, conn := range conns {
		conn.mu.Lock()
		ok := conn.sub && conn.tenant == tenant && (conn.room == "" || conn.room == rec.Room)
		conn.mu.Unlock()
		if ok {
			conn.push(raw)
		}
	}
}

// ---------- mode "old" ----------

func (srv *Server) wsLegacyHandle(conn *wsConn, in *wsIn) {
	switch in.Type {
	case "append":
		srv.wsLegacyAppend(conn, in)
	case "sync":
		srv.wsLegacySync(conn, in)
	case "subscribe":
		srv.wsLegacySubscribe(conn, in)
	default:
		conn.send(errFrame{Type: "error", Code: "bad_request", Error: "unknown frame type"})
	}
}

func (srv *Server) wsLegacyAppend(conn *wsConn, in *wsIn) {
	if in.Tenant == "" || in.ClientMsgID == "" {
		conn.send(errFrame{Type: "error", Code: "bad_request", Error: "tenant and client_msg_id are required"})
		return
	}
	id := "old:" + in.Tenant + ":" + in.ClientMsgID
	recs, err := srv.s.lg.Read(in.Tenant)
	if err != nil {
		conn.send(errFrame{Type: "error", Code: "error", Error: err.Error()})
		return
	}
	for i, r := range recs {
		if r.ID == id {
			conn.send(ackFrame{Type: "ack", Seq: int64(i + 1), Deduped: true, ID: id})
			return
		}
	}
	ts := time.Now().UnixMilli()
	if err := srv.s.lg.Append(in.Tenant, legacy.Record{ID: id, Room: in.Room, Sender: in.Sender, Text: in.Text, TS: ts}); err != nil {
		conn.send(errFrame{Type: "error", Code: "error", Error: err.Error()})
		return
	}
	seq := int64(len(recs) + 1)
	conn.send(ackFrame{Type: "ack", Seq: seq, Deduped: false, ID: id})
	srv.wsLegacyFanout(in.Tenant, msgFrame{Type: "msg", Seq: seq, ID: id, Room: in.Room, Sender: in.Sender, Text: in.Text, TS: ts})
}

func (srv *Server) wsLegacyFanout(tenant string, m msgFrame) {
	raw, err := json.Marshal(m)
	if err != nil {
		return
	}
	srv.wsMu.Lock()
	conns := make([]*wsConn, 0, len(srv.wsConns))
	for conn := range srv.wsConns {
		conns = append(conns, conn)
	}
	srv.wsMu.Unlock()
	for _, conn := range conns {
		conn.mu.Lock()
		ok := conn.sub && conn.tenant == tenant && (conn.room == "" || conn.room == m.Room)
		conn.mu.Unlock()
		if ok {
			conn.push(raw)
		}
	}
}

func (srv *Server) wsLegacySync(conn *wsConn, in *wsIn) {
	if in.Tenant == "" {
		conn.send(errFrame{Type: "error", Code: "bad_request", Error: "tenant is required"})
		return
	}
	recs, err := srv.s.lg.Read(in.Tenant)
	if err != nil {
		conn.send(errFrame{Type: "error", Code: "error", Error: err.Error()})
		return
	}
	after := int64(0)
	if in.After != "" {
		v, perr := strconv.ParseInt(in.After, 10, 64)
		if perr != nil || v < 0 || v > int64(len(recs)) {
			conn.send(errFrame{Type: "error", Code: "bad_cursor", Error: "bad cursor"})
			return
		}
		after = v
	}
	limit := in.Limit
	if limit <= 0 {
		limit = 100
	}
	end := after + int64(limit)
	if end > int64(len(recs)) {
		end = int64(len(recs))
	}
	msgs := make([]mailbox.Record, 0, end-after)
	for i := after; i < end; i++ {
		r := recs[i]
		msgs = append(msgs, mailbox.Record{Kind: mailbox.RecMessage, Seq: i + 1, ID: "legacy:" + r.ID, Room: r.Room, Sender: r.Sender, Text: r.Text, TS: r.TS})
	}
	conn.send(syncFrame{Type: "sync", Cursor: strconv.FormatInt(end, 10), HasMore: end < int64(len(recs)), Messages: msgs})
}

func (srv *Server) wsLegacySubscribe(conn *wsConn, in *wsIn) {
	if in.Tenant == "" {
		conn.send(errFrame{Type: "error", Code: "bad_request", Error: "tenant is required"})
		return
	}
	recs, err := srv.s.lg.Read(in.Tenant)
	if err != nil {
		conn.send(errFrame{Type: "error", Code: "error", Error: err.Error()})
		return
	}
	conn.mu.Lock()
	conn.tenant, conn.room, conn.sub = in.Tenant, in.Room, true
	conn.mu.Unlock()
	conn.send(subFrame{Type: "subscribed", Tenant: in.Tenant, Room: in.Room, Cursor: strconv.Itoa(len(recs))})
}