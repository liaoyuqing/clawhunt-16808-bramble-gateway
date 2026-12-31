// WebSocket scenarios for the Bramble gateway.
//
// Every frame on the wire is a JSON text frame. The scenarios drive the real
// gateway process through /ws only for the message exchange under test; the
// /op surface is used to set up lease ownership.
package scenarios

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/gorilla/websocket"

	"bramble-gateway/internal/driver"
	"bramble-gateway/internal/harness"
)

func init() {
	reg("ws_append_sync", "websocket append, dedupe, paging and error frames (old and new mode)", wsAppendSync)
	reg("ws_subscribe_fanout", "a slow subscriber never starves fast subscribers and catches up by sync", wsSubscribeFanout)
	reg("ws_reconnect_ack_loss", "append whose ack was lost appears exactly once after reconnect", wsReconnectAckLoss)
}

type wsFrame map[string]any

func (f wsFrame) str(k string) string {
	v, _ := f[k].(string)
	return v
}

func (f wsFrame) num(k string) int64 {
	v, _ := f[k].(float64)
	return int64(v)
}

func (f wsFrame) boolean(k string) bool {
	v, _ := f[k].(bool)
	return v
}

type wsClient struct {
	t      *harness.T
	name   string
	c      *websocket.Conn
	closed bool
}

func dialWS(t *harness.T, in *driver.Instance, name string) *wsClient {
	t.Helper()
	d := websocket.Dialer{HandshakeTimeout: 5 * time.Second}
	c, _, err := d.Dial("ws://"+in.Addr+"/ws", nil)
	if err != nil {
		t.Fatalf("dial %s /ws: %v", name, err)
	}
	return &wsClient{t: t, name: name, c: c}
}

func (w *wsClient) send(v any) {
	w.t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		w.t.Fatalf("%s: encode frame: %v", w.name, err)
	}
	_ = w.c.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if err := w.c.WriteMessage(websocket.TextMessage, b); err != nil {
		w.t.Fatalf("%s: write frame: %v", w.name, err)
	}
}

func (w *wsClient) read(timeout time.Duration) wsFrame {
	w.t.Helper()
	_ = w.c.SetReadDeadline(time.Now().Add(timeout))
	_, b, err := w.c.ReadMessage()
	if err != nil {
		w.t.Fatalf("%s: read frame: %v", w.name, err)
	}
	var f wsFrame
	if err := json.Unmarshal(b, &f); err != nil {
		w.t.Fatalf("%s: decode frame %q: %v", w.name, string(b), err)
	}
	return f
}

func (w *wsClient) close() {
	if w == nil || w.closed {
		return
	}
	w.closed = true
	_ = w.c.Close()
}

func wsMustType(t *harness.T, w *wsClient, want string, timeout time.Duration) wsFrame {
	t.Helper()
	f := w.read(timeout)
	if f.str("type") != want {
		t.Fatalf("%s: want frame type %s, got %v", w.name, want, f)
	}
	return f
}

func wsSubscribe(t *harness.T, w *wsClient, tenant, room string) wsFrame {
	w.t.Helper()
	w.send(map[string]any{"type": "subscribe", "tenant": tenant, "room": room})
	f := wsMustType(t, w, "subscribed", 5*time.Second)
	if f.str("tenant") != tenant || f.str("room") != room {
		t.Fatalf("%s: subscribed frame %v", w.name, f)
	}
	return f
}

// ---------- ws_append_sync ----------

func wsAppendSync(t *harness.T, e *harness.Env) {
	// Legacy mode: the old gateway serves append and sync over /ws as well.
	old := e.Start("old", "old", "")
	w := dialWS(t, old, "ws-old")
	for i := 1; i <= 2; i++ {
		w.send(map[string]any{"type": "append", "tenant": "t1", "client_msg_id": fmt.Sprintf("legacy%d", i), "room": "r", "sender": "u", "text": fmt.Sprintf("hello %d", i)})
		a := wsMustType(t, w, "ack", 5*time.Second)
		if a.num("seq") != int64(i) || a.boolean("deduped") || a.str("id") != "old:t1:"+fmt.Sprintf("legacy%d", i) {
			t.Fatalf("legacy ack[%d] = %v", i, a)
		}
	}
	w.send(map[string]any{"type": "sync", "tenant": "t1", "after": "", "limit": 10})
	sf := wsMustType(t, w, "sync", 5*time.Second)
	msgs, _ := sf["messages"].([]any)
	if len(msgs) != 2 || sf.str("cursor") != "2" || sf.boolean("has_more") {
		t.Fatalf("legacy ws sync = %v", sf)
	}
	w.send(map[string]any{"type": "sync", "tenant": "t1", "after": "not-a-cursor", "limit": 10})
	if ef := wsMustType(t, w, "error", 5*time.Second); ef.str("code") != "bad_cursor" {
		t.Fatalf("legacy bad cursor frame = %v", ef)
	}
	w.close()

	// New mode: append/dedupe/paging/errors are all exchanged as WS frames.
	a := e.Start("a", "new", "10s")
	e.Must(a, driver.Op{"op": "lease.acquire", "tenant": "t1"})
	sub := dialWS(t, a, "ws-sub")
	wsSubscribe(t, sub, "t1", "")
	app := dialWS(t, a, "ws-append")
	const total = 8
	for i := 1; i <= total; i++ {
		app.send(map[string]any{"type": "append", "tenant": "t1", "epoch": 1, "client_msg_id": fmt.Sprintf("c%d", i), "room": "r", "sender": "u1", "text": fmt.Sprintf("m%d", i)})
		a := wsMustType(t, app, "ack", 5*time.Second)
		if a.num("seq") != int64(i) || a.boolean("deduped") || a.str("id") != "c:t1:"+fmt.Sprintf("c%d", i) {
			t.Fatalf("ack[%d] = %v", i, a)
		}
	}
	// Every appended record is fanned out to the subscriber with its fields.
	for i := 1; i <= total; i++ {
		m := wsMustType(t, sub, "msg", 5*time.Second)
		if m.num("seq") != int64(i) || m.str("id") != fmt.Sprintf("c:t1:c%d", i) || m.str("text") != fmt.Sprintf("m%d", i) || m.str("room") != "r" || m.str("sender") != "u1" || m.num("ts") <= 0 {
			t.Fatalf("fanout msg[%d] = %v", i, m)
		}
	}
	// Resending the same client_msg_id is acknowledged as deduped and does not fan out again.
	app.send(map[string]any{"type": "append", "tenant": "t1", "epoch": 1, "client_msg_id": "c3", "room": "r", "sender": "u1", "text": "m3"})
	dup := wsMustType(t, app, "ack", 5*time.Second)
	if dup.num("seq") != 3 || !dup.boolean("deduped") {
		t.Fatalf("dedupe ack = %v", dup)
	}
	app.send(map[string]any{"type": "append", "tenant": "t1", "epoch": 1, "client_msg_id": "c9", "room": "r", "sender": "u1", "text": "m9"})
	if a := wsMustType(t, app, "ack", 5*time.Second); a.num("seq") != 9 {
		t.Fatalf("ack after dedupe = %v", a)
	}
	// The subscriber must see seq 9 next: the resend produced no extra msg frame.
	if m := wsMustType(t, sub, "msg", 5*time.Second); m.num("seq") != 9 {
		t.Fatalf("subscriber got %v, want seq 9 (dedupe must not fan out)", m)
	}

	// Paging over the WS sync frame.
	app.send(map[string]any{"type": "sync", "tenant": "t1", "after": "", "limit": 3})
	p1 := wsMustType(t, app, "sync", 5*time.Second)
	if p1.str("cursor") != "c1.3" || !p1.boolean("has_more") {
		t.Fatalf("page1 = %v", p1)
	}
	wsCheckPage(t, p1, 1, 3)
	app.send(map[string]any{"type": "sync", "tenant": "t1", "after": "c1.3", "limit": 3})
	p2 := wsMustType(t, app, "sync", 5*time.Second)
	if p2.str("cursor") != "c1.6" || !p2.boolean("has_more") {
		t.Fatalf("page2 = %v", p2)
	}
	wsCheckPage(t, p2, 4, 6)
	app.send(map[string]any{"type": "sync", "tenant": "t1", "after": "c1.6", "limit": 3})
	p3 := wsMustType(t, app, "sync", 5*time.Second)
	if p3.str("cursor") != "c1.9" || p3.boolean("has_more") {
		t.Fatalf("page3 = %v", p3)
	}
	wsCheckPage(t, p3, 7, 9)

	// Bad cursors and unknown frames are answered with error frames.
	app.send(map[string]any{"type": "sync", "tenant": "t1", "after": "not-a-cursor", "limit": 3})
	if ef := wsMustType(t, app, "error", 5*time.Second); ef.str("code") != "bad_cursor" {
		t.Fatalf("bad cursor error = %v", ef)
	}
	app.send(map[string]any{"type": "sync", "tenant": "t1", "after": "c1.999", "limit": 3})
	if ef := wsMustType(t, app, "error", 5*time.Second); ef.str("code") != "bad_cursor" {
		t.Fatalf("beyond prefix error = %v", ef)
	}
	app.send(map[string]any{"type": "nonsense"})
	if ef := wsMustType(t, app, "error", 5*time.Second); ef.str("code") != "bad_request" {
		t.Fatalf("unknown frame error = %v", ef)
	}
	// A frame with a stale epoch is fenced.
	app.send(map[string]any{"type": "append", "tenant": "t1", "epoch": 0, "client_msg_id": "fenced", "room": "r", "sender": "u1", "text": "x"})
	if ef := wsMustType(t, app, "error", 5*time.Second); ef.str("code") != "fenced" && ef.str("code") != "not_owner" {
		t.Fatalf("stale epoch error = %v", ef)
	}
	sub.close()
	app.close()
	// HTTP view agrees with the WS view.
	full := e.All(a, "t1", 50)
	harness.CheckPrefix(t, full, 9)
	if full[8].ID != "c:t1:c9" {
		t.Fatalf("last record = %+v", full[8])
	}
}

func wsCheckPage(t *harness.T, f wsFrame, from, to int) {
	t.Helper()
	msgs, _ := f["messages"].([]any)
	if len(msgs) != to-from+1 {
		t.Fatalf("page: want %d messages, got %d (%v)", to-from+1, len(msgs), f)
	}
	for i, raw := range msgs {
		m, _ := raw.(map[string]any)
		seq := int64(0)
		if v, ok := m["seq"].(float64); ok {
			seq = int64(v)
		}
		if seq != int64(from+i) {
			t.Fatalf("page[%d]: want seq %d, got %v", i, from+i, m)
		}
	}
}

// ---------- ws_subscribe_fanout ----------

type wsCollector struct {
	msgs   []wsFrame
	done   chan struct{}
	failed error
}

func (c *wsCollector) collect(w *wsClient, want int) {
	defer close(c.done)
	for len(c.msgs) < want {
		_ = w.c.SetReadDeadline(time.Now().Add(20 * time.Second))
		_, b, err := w.c.ReadMessage()
		if err != nil {
			c.failed = err
			return
		}
		var f wsFrame
		if err := json.Unmarshal(b, &f); err != nil {
			c.failed = err
			return
		}
		if f.str("type") == "msg" {
			c.msgs = append(c.msgs, f)
		}
	}
}

func wsSubscribeFanout(t *harness.T, e *harness.Env) {
	a := e.Start("a", "new", "10s")
	e.Must(a, driver.Op{"op": "lease.acquire", "tenant": "t1"})

	// The slow subscriber subscribes to every room and then never reads again.
	slow := dialWS(t, a, "ws-slow")
	wsSubscribe(t, slow, "t1", "")

	rooms := []string{"r1", "r2"}
	const perRoom = 45
	total := perRoom * len(rooms)
	fastAll := dialWS(t, a, "ws-fast-all")
	wsSubscribe(t, fastAll, "t1", "")
	fastByRoom := map[string]*wsClient{}
	for _, room := range rooms {
		w := dialWS(t, a, "ws-fast-"+room)
		wsSubscribe(t, w, "t1", room)
		fastByRoom[room] = w
		// A different tenant must not receive this tenant's fanout.
	}
	other := dialWS(t, a, "ws-other-tenant")
	wsSubscribe(t, other, "t2", "")

	collectAll := &wsCollector{done: make(chan struct{})}
	go collectAll.collect(fastAll, total)
	collectRoom := map[string]*wsCollector{}
	for _, room := range rooms {
		c := &wsCollector{done: make(chan struct{})}
		collectRoom[room] = c
		go c.collect(fastByRoom[room], perRoom)
	}

	app := dialWS(t, a, "ws-append")
	big := strings.Repeat("bramble-fanout-payload-", 48)
	start := time.Now()
	seq := int64(0)
	for round := 0; round < perRoom; round++ {
		for _, room := range rooms {
			seq++
			app.send(map[string]any{"type": "append", "tenant": "t1", "epoch": 1, "client_msg_id": fmt.Sprintf("f%d", seq), "room": room, "sender": "u1", "text": big})
			ack := wsMustType(t, app, "ack", 10*time.Second)
			if ack.num("seq") != seq {
				t.Fatalf("ack seq=%d want %d", ack.num("seq"), seq)
			}
			// Small pacing so the fast readers, which are consuming continuously,
			// can keep up with the producer.
			time.Sleep(time.Millisecond)
		}
	}
	appended := time.Since(start)

	wait := func(c *wsCollector, name string, want int) []wsFrame {
		select {
		case <-c.done:
		case <-time.After(20 * time.Second):
			t.Fatalf("fast subscriber %s did not receive all %d messages (slow subscriber blocked fanout? received=%d)", name, want, len(c.msgs))
		}
		if c.failed != nil {
			t.Fatalf("fast subscriber %s read failed: %v", name, c.failed)
		}
		return c.msgs
	}
	all := wait(collectAll, "all", total)
	prev := int64(0)
	for i, m := range all {
		if m.num("seq") <= prev || m.str("text") != big {
			t.Fatalf("fast-all msg[%d] out of order or truncated: seq=%d prev=%d len=%d", i, m.num("seq"), prev, len(m.str("text")))
		}
		prev = m.num("seq")
	}
	for _, room := range rooms {
		msgs := wait(collectRoom[room], room, perRoom)
		if len(msgs) != perRoom {
			t.Fatalf("fast-%s received %d, want %d", room, len(msgs), perRoom)
		}
		for _, m := range msgs {
			if m.str("room") != room {
				t.Fatalf("fast-%s received a message for room %s: %v", room, m.str("room"), m)
			}
		}
	}
	if appended > 15*time.Second {
		t.Fatalf("fanout of %d messages with one unread subscriber took %v", total, appended)
	}
	// The other tenant's subscriber received nothing: drain with a short deadline
	// until the sync reply for t2 arrives, which proves no msg frame preceded it.
	_ = other.c.SetReadDeadline(time.Now().Add(1500 * time.Millisecond))
	if _, b, err := other.c.ReadMessage(); err == nil {
		t.Fatalf("tenant t2 received a frame from t1 fanout: %s", string(b))
	}

	// The slow subscriber catches up by cursor sync on a fresh connection: the
	// durable log holds every message exactly once, in order.
	slow.close()
	slow2 := dialWS(t, a, "ws-slow-reconnect")
	wsSubscribe(t, slow2, "t1", "")
	slow2.send(map[string]any{"type": "sync", "tenant": "t1", "after": "", "limit": 500})
	sf := wsMustType(t, slow2, "sync", 10*time.Second)
	if sf.boolean("has_more") || sf.str("cursor") != fmt.Sprintf("c1.%d", total) {
		t.Fatalf("slow catch-up sync header = cursor=%s has_more=%v", sf.str("cursor"), sf.boolean("has_more"))
	}
	wsCheckPage(t, sf, 1, total)
	full := e.All(a, "t1", 50)
	harness.CheckPrefix(t, full, total)
	slow2.close()
	fastAll.close()
	for _, w := range fastByRoom {
		w.close()
	}
	other.close()
	app.close()
}

// ---------- ws_reconnect_ack_loss ----------

func wsReconnectAckLoss(t *harness.T, e *harness.Env) {
	a := e.Start("a", "new", "10s")
	e.Must(a, driver.Op{"op": "lease.acquire", "tenant": "t1"})

	// k1: the client writes the append frame and the connection dies before the
	// ack is read.
	c1 := dialWS(t, a, "ws-c1")
	c1.send(map[string]any{"type": "append", "tenant": "t1", "epoch": 1, "client_msg_id": "k1", "room": "r", "sender": "u1", "text": "one"})
	// Let the server consume the frame before the socket goes away, then drop
	// the connection without reading the ack.
	time.Sleep(100 * time.Millisecond)
	c1.close()

	// Wait until the record is durable to be sure the ack was lost after commit.
	deadline := time.Now().Add(3 * time.Second)
	for {
		r := e.Must(a, driver.Op{"op": "mail.sync", "tenant": "t1", "after": "", "limit": 50})
		if len(r.Messages) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("k1 was not stored after the append frame was sent: %+v", r.Messages)
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Reconnect and resend the same client_msg_id: exactly one record, deduped ack.
	c2 := dialWS(t, a, "ws-c2")
	c2.send(map[string]any{"type": "append", "tenant": "t1", "epoch": 1, "client_msg_id": "k1", "room": "r", "sender": "u1", "text": "one"})
	ack := wsMustType(t, c2, "ack", 5*time.Second)
	if ack.num("seq") != 1 || !ack.boolean("deduped") || ack.str("id") != "c:t1:k1" {
		t.Fatalf("resend after ack loss: %v", ack)
	}
	// Normal appends continue the sequence without a hole.
	for i, cid := range []string{"k2", "k3"} {
		c2.send(map[string]any{"type": "append", "tenant": "t1", "epoch": 1, "client_msg_id": cid, "room": "r", "sender": "u1", "text": cid})
		a := wsMustType(t, c2, "ack", 5*time.Second)
		if a.num("seq") != int64(i+2) || a.boolean("deduped") {
			t.Fatalf("append %s ack = %v", cid, a)
		}
	}
	c2.close()

	// k4: a second ack loss, this time the client recovers with sync instead of
	// resending.
	c3 := dialWS(t, a, "ws-c3")
	c3.send(map[string]any{"type": "append", "tenant": "t1", "epoch": 1, "client_msg_id": "k4", "room": "r", "sender": "u1", "text": "four"})
	time.Sleep(100 * time.Millisecond)
	c3.close()
	deadline = time.Now().Add(3 * time.Second)
	for {
		r := e.Must(a, driver.Op{"op": "mail.sync", "tenant": "t1", "after": "", "limit": 50})
		if len(r.Messages) == 4 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("k4 was not stored after the append frame was sent: %d records", len(r.Messages))
		}
		time.Sleep(20 * time.Millisecond)
	}
	c4 := dialWS(t, a, "ws-c4")
	wsSubscribe(t, c4, "t1", "")
	c4.send(map[string]any{"type": "sync", "tenant": "t1", "after": "", "limit": 50})
	sf := wsMustType(t, c4, "sync", 5*time.Second)
	if sf.boolean("has_more") || sf.str("cursor") != "c1.4" {
		t.Fatalf("recovery sync header = %v", sf)
	}
	wsCheckPage(t, sf, 1, 4)
	// Resending k4 once more must still be deduped: no duplicate after sync.
	c4.send(map[string]any{"type": "append", "tenant": "t1", "epoch": 1, "client_msg_id": "k4", "room": "r", "sender": "u1", "text": "four"})
	if ack := wsMustType(t, c4, "ack", 5*time.Second); ack.num("seq") != 4 || !ack.boolean("deduped") {
		t.Fatalf("resend after sync recovery = %v", ack)
	}
	// Incremental sync from the first cursor returns only k4.
	c4.send(map[string]any{"type": "sync", "tenant": "t1", "after": "c1.3", "limit": 50})
	tail := wsMustType(t, c4, "sync", 5*time.Second)
	wsCheckPage(t, tail, 4, 4)
	full := e.All(a, "t1", 50)
	harness.CheckPrefix(t, full, 4)
	seen := map[string]int{}
	for _, r := range full {
		seen[r.ID]++
	}
	for _, cid := range []string{"k1", "k2", "k3", "k4"} {
		if seen["c:t1:"+cid] != 1 {
			t.Fatalf("id c:t1:%s appears %d times, want exactly once", cid, seen["c:t1:"+cid])
		}
	}
	c4.close()
}