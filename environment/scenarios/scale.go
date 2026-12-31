package scenarios

// Scale scenarios complement the small deterministic migration scenarios in
// all.go. They drive the same HTTP /op surface, but at the sizes named in the
// task proposal: a 300-message cutover window and an ack-loss/reconnect replay
// (plus an optional fan-out backpressure check once the subscription surface
// is present). Every scenario stays self-contained and deterministic under the
// default file backend.

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"bramble-gateway/internal/driver"
	"bramble-gateway/internal/harness"
)

func init() {
	reg("cutover_300_exactly_once", "300 writes around a cutover read back exactly once", cutover300ExactlyOnce)
	reg("ack_loss_reconnect_sync", "a lost ack replayed after reconnect syncs exactly once", ackLossReconnectSync)
	reg("fanout_backpressure", "200 subscribers, one slow reader: fanout never blocks and sync catches up", fanoutBackpressure)
}

// cutover300ExactlyOnce writes 300 unique messages around a real tenant
// cutover: 100 legacy records bridged before the flip, 100 concurrent records
// racing the flip (retried at the new epoch when fenced), and 100 sequential
// records after it. After cutover returns, sync must read back exactly 300
// records with contiguous seq 1..300 and no duplicate or missing id.
func cutover300ExactlyOnce(t *harness.T, e *harness.Env) {
	const (
		tenant  = "t1"
		legacyN = 100
		raceW   = 4
		racePer = 25
		afterN  = 100
		total   = legacyN + raceW*racePer + afterN
	)
	old := e.Start("old", "old", "")
	nw := e.StartWith("new", "new", "120s", 5)

	// Pre-cutover: 100 messages live only in the legacy gateway.
	for i := 0; i < legacyN; i++ {
		e.Must(old, driver.Op{
			"op": "mail.append", "tenant": tenant,
			"client_msg_id": fmt.Sprintf("legacy-%03d", i), "room": "r", "sender": "u",
			"text": fmt.Sprintf("history %03d", i),
		})
	}
	e.Must(old, driver.Op{"op": "lease.assign", "tenant": tenant, "owner": "old", "epoch": 1})
	first := e.Must(nw, driver.Op{"op": "bridge.start", "tenant": tenant, "epoch": 1})
	if first.Copied != legacyN {
		t.Fatalf("bridge.start copied %d, want %d", first.Copied, legacyN)
	}
	e.Must(nw, driver.Op{"op": "lease.assign", "tenant": tenant, "owner": "new", "epoch": 2})

	// Race window: 100 writes at epoch 2 while the controller flips the tenant
	// to epoch 3. A fenced write is retried with the current epoch under the
	// same client_msg_id, so each id must end up stored exactly once.
	errs := make(chan string, raceW*racePer)
	var wg sync.WaitGroup
	for w := 0; w < raceW; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < racePer; i++ {
				cid := fmt.Sprintf("cut-w%d-%02d", w, i)
				epoch := int64(2)
				ok := false
				for attempt := 0; attempt < 200; attempt++ {
					r, err := nw.Do(driver.Op{
						"op": "mail.append", "tenant": tenant, "epoch": epoch,
						"client_msg_id": cid, "room": "r", "sender": fmt.Sprintf("w%d", w),
						"text": "during cutover",
					})
					if err != nil {
						errs <- fmt.Sprintf("append %s: %v", cid, err)
						break
					}
					if r.OK {
						ok = true
						break
					}
					if r.Code == "fenced" || r.Code == "not_owner" {
						if lr, lerr := nw.Do(driver.Op{"op": "lease.get", "tenant": tenant}); lerr == nil && lr.OK && lr.Epoch > 0 {
							epoch = lr.Epoch
						}
						time.Sleep(2 * time.Millisecond)
						continue
					}
					errs <- fmt.Sprintf("append %s: code=%s error=%s", cid, r.Code, r.Error)
					break
				}
				if !ok {
					select {
					case errs <- fmt.Sprintf("append %s did not land", cid):
					default:
					}
				}
			}
		}(w)
	}
	time.Sleep(20 * time.Millisecond)
	cut := e.Must(nw, driver.Op{"op": "cutover", "tenant": tenant, "epoch": 3, "owner": "new"})
	if cut.Epoch != 3 {
		t.Fatalf("cutover epoch=%d, want 3", cut.Epoch)
	}
	if cut.Mark < legacyN || cut.Mark > total {
		t.Fatalf("cutover mark=%d out of range [%d,%d]", cut.Mark, legacyN, total)
	}
	// The moment cutover returns, every write it covered must already be
	// visible as a contiguous prefix of at least mark records.
	snap := e.Must(nw, driver.Op{"op": "mail.sync", "tenant": tenant, "after": "", "limit": total + 50})
	harness.CheckPrefix(t, snap.Messages, len(snap.Messages))
	if int64(len(snap.Messages)) < cut.Mark {
		t.Fatalf("cutover returned mark=%d but sync only sees %d prefix records", cut.Mark, len(snap.Messages))
	}
	wg.Wait()
	close(errs)
	for msg := range errs {
		t.Fatalf("race writer: %s", msg)
	}

	// Post-cutover: 100 sequential writes at the new epoch.
	for i := 0; i < afterN; i++ {
		e.Append(nw, tenant, 3, fmt.Sprintf("seq-%03d", i), "r", "u", "after cutover")
	}

	// Repeating the same cutover is idempotent and returns the same mark; a
	// stale epoch is refused.
	again := e.Must(nw, driver.Op{"op": "cutover", "tenant": tenant, "epoch": 3, "owner": "new"})
	if again.Mark != cut.Mark || again.Epoch != 3 {
		t.Fatalf("repeated cutover mark=%d epoch=%d, want mark=%d epoch=3", again.Mark, again.Epoch, cut.Mark)
	}
	e.ExpectFail(nw, driver.Op{"op": "cutover", "tenant": tenant, "epoch": 2}, "stale_epoch")

	// Paged readback with a page size that does not divide 300.
	recs := e.All(nw, tenant, 37)
	harness.CheckPrefix(t, recs, total)

	want := make(map[string]bool, total)
	for i := 0; i < legacyN; i++ {
		want["feed:"+tenant+":old:"+tenant+fmt.Sprintf(":legacy-%03d", i)] = true
	}
	for w := 0; w < raceW; w++ {
		for i := 0; i < racePer; i++ {
			want[fmt.Sprintf("c:%s:cut-w%d-%02d", tenant, w, i)] = true
		}
	}
	for i := 0; i < afterN; i++ {
		want[fmt.Sprintf("c:%s:seq-%03d", tenant, i)] = true
	}
	seen := make(map[string]bool, total)
	for _, r := range recs {
		if seen[r.ID] {
			t.Fatalf("duplicate record id %s", r.ID)
		}
		seen[r.ID] = true
	}
	for id := range want {
		if !seen[id] {
			t.Fatalf("missing record id %s after cutover readback", id)
		}
	}
	if len(seen) != len(want) {
		t.Fatalf("readback has %d unique ids, want %d", len(seen), len(want))
	}
}

// ackLossReconnectSync models a client that never received the ack for an
// accepted append: the first request landed in the store, the client keeps its
// old durable cursor, and after reconnecting it replays the same client_msg_id
// as a new independent request. Dedupe must return the original seq, sync
// from the old cursor must contain the message exactly once, page continuation
// from the new cursor must not repeat anything, and the same dedupe must hold
// after a gateway restart.
func ackLossReconnectSync(t *harness.T, e *harness.Env) {
	const tenant = "t1"
	a := e.Start("a", "new", "120s")
	e.Must(a, driver.Op{"op": "lease.acquire", "tenant": tenant})

	for i := 0; i < 5; i++ {
		e.Append(a, tenant, 1, fmt.Sprintf("hist-%d", i), "r", "u", "history")
	}
	first := e.Must(a, driver.Op{"op": "mail.sync", "tenant": tenant, "after": "", "limit": 3})
	if len(first.Messages) != 3 || first.Cursor == "" || !first.HasMore {
		t.Fatalf("initial page: len=%d cursor=%q has_more=%v", len(first.Messages), first.Cursor, first.HasMore)
	}
	saved := first.Cursor // durable client cursor after 3 acknowledged records

	// Request 1: the append lands and the server answers, but the client never
	// processes the response and keeps its old cursor.
	landA := e.Must(a, driver.Op{"op": "mail.append", "tenant": tenant, "epoch": 1, "client_msg_id": "ack-lost-A", "room": "r", "sender": "u", "text": "first lost ack"})
	landB := e.Must(a, driver.Op{"op": "mail.append", "tenant": tenant, "epoch": 1, "client_msg_id": "ack-lost-B", "room": "r", "sender": "u", "text": "second lost ack"})
	if landA.Seq != 6 || landB.Seq != 7 {
		t.Fatalf("landed seqs: A=%d B=%d, want 6 and 7", landA.Seq, landB.Seq)
	}

	// Request 2: after reconnect the client resends the same ids as independent
	// requests. Both must dedupe to the original seq.
	rA := e.Append(a, tenant, 1, "ack-lost-A", "r", "u", "first lost ack")
	if rA.Seq != landA.Seq || !rA.Deduped {
		t.Fatalf("resend A: seq=%d deduped=%v, want seq=%d deduped=true", rA.Seq, rA.Deduped, landA.Seq)
	}
	rB := e.Append(a, tenant, 1, "ack-lost-B", "r", "u", "second lost ack")
	if rB.Seq != landB.Seq || !rB.Deduped {
		t.Fatalf("resend B: seq=%d deduped=%v, want seq=%d deduped=true", rB.Seq, rB.Deduped, landB.Seq)
	}

	// Concurrent replays of the same id are all answered with the same seq and
	// append nothing.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := a.Do(driver.Op{"op": "mail.append", "tenant": tenant, "epoch": 1, "client_msg_id": "ack-lost-A", "room": "r", "sender": "u", "text": "first lost ack"})
			if err != nil {
				t.Errorf("concurrent resend A: %v", err)
				return
			}
			if !r.OK || !r.Deduped || r.Seq != landA.Seq {
				t.Errorf("concurrent resend A: ok=%v deduped=%v seq=%d code=%s", r.OK, r.Deduped, r.Seq, r.Code)
			}
		}()
	}
	wg.Wait()

	// Sync from the old cursor (c1.3) must return exactly seq 4..7.
	tail := e.Must(a, driver.Op{"op": "mail.sync", "tenant": tenant, "after": saved, "limit": 50})
	wantOrder := []struct {
		seq int64
		id  string
	}{
		{4, "c:t1:hist-3"}, {5, "c:t1:hist-4"}, {6, "c:t1:ack-lost-A"}, {7, "c:t1:ack-lost-B"},
	}
	if len(tail.Messages) != len(wantOrder) || tail.HasMore {
		t.Fatalf("resume from %s: len=%d has_more=%v want 4 records", saved, len(tail.Messages), tail.HasMore)
	}
	for i, w := range wantOrder {
		m := tail.Messages[i]
		if m.Seq != w.seq || m.ID != w.id {
			t.Fatalf("resume record %d = seq %d id %s, want seq %d id %s", i, m.Seq, m.ID, w.seq, w.id)
		}
	}
	if tail.Cursor == "" {
		t.Fatalf("resume sync returned an empty cursor")
	}

	// A new write after the resumed cursor syncs once from that cursor.
	next := e.Append(a, tenant, 1, "post-resync", "r", "u", "after resume")
	if next.Seq != 8 {
		t.Fatalf("post-resync seq=%d, want 8", next.Seq)
	}
	one := e.Must(a, driver.Op{"op": "mail.sync", "tenant": tenant, "after": tail.Cursor, "limit": 10})
	if len(one.Messages) != 1 || one.Messages[0].Seq != 8 || one.Messages[0].ID != "c:t1:post-resync" || one.HasMore {
		t.Fatalf("cursor continuation: messages=%+v has_more=%v", one.Messages, one.HasMore)
	}

	// Durable dedupe across restart and an epoch handover.
	a.Stop()
	b := e.Start("b", "new", "120s")
	e.Must(b, driver.Op{"op": "lease.assign", "tenant": tenant, "owner": "b", "epoch": 2})
	afterRestart := e.Append(b, tenant, 2, "ack-lost-A", "r", "u", "first lost ack")
	if afterRestart.Seq != landA.Seq || !afterRestart.Deduped {
		t.Fatalf("resend A after restart: seq=%d deduped=%v, want seq=%d deduped=true", afterRestart.Seq, afterRestart.Deduped, landA.Seq)
	}
	replay := e.Must(b, driver.Op{"op": "mail.sync", "tenant": tenant, "after": saved, "limit": 50})
	if len(replay.Messages) != 5 {
		t.Fatalf("resume after restart: len=%d, want 5", len(replay.Messages))
	}
	for i, m := range replay.Messages {
		if m.Seq != int64(4+i) {
			t.Fatalf("resume after restart record %d: seq=%d, want %d", i, m.Seq, 4+i)
		}
	}
	last := e.Append(b, tenant, 2, "after-restart", "r", "u", "durable")
	if last.Seq != 9 {
		t.Fatalf("after-restart seq=%d, want 9", last.Seq)
	}
	all := e.All(b, tenant, 5)
	harness.CheckPrefix(t, all, 9)
	ids := map[string]bool{}
	for _, r := range all {
		if ids[r.ID] {
			t.Fatalf("duplicate record id %s after restart resume", r.ID)
		}
		ids[r.ID] = true
	}
}

// fanoutBackpressure subscribes 200 WebSocket subscribers to one tenant. One
// of them (the slow reader) never reads during the burst; the other 199 read
// continuously. Each of the 50 appends must be acknowledged without waiting on
// the slow reader, every fast subscriber must receive all 50 frames in order,
// and the slow subscriber must recover the exact same 50 records by cursor sync
// once it comes back. A backend that blocks fanout on a full per-connection
// queue stalls the producer and fails the burst deadline.
func fanoutBackpressure(t *harness.T, e *harness.Env) {
	const (
		tenant   = "t1"
		fastN    = 199
		totalSub = fastN + 1
		msgs     = 50
		room     = "r1"
	)
	a := e.Start("a", "new", "120s")
	e.Must(a, driver.Op{"op": "lease.acquire", "tenant": tenant})

	// The slow subscriber subscribes before the burst and then never reads.
	slow := dialWS(t, a, "bp-slow")
	sub := wsSubscribe(t, slow, tenant, "")
	if sub.str("cursor") != "" && sub.str("cursor") != "c1.0" {
		t.Fatalf("slow subscriber initial cursor=%q, want empty prefix", sub.str("cursor"))
	}
	slowCursor := sub.str("cursor")

	fast := make([]*wsClient, 0, fastN)
	for i := 0; i < fastN; i++ {
		w := dialWS(t, a, fmt.Sprintf("bp-fast-%03d", i))
		wsSubscribe(t, w, tenant, "")
		fast = append(fast, w)
	}
	collectors := make([]*wsCollector, len(fast))
	for i, w := range fast {
		c := &wsCollector{done: make(chan struct{})}
		collectors[i] = c
		go c.collect(w, msgs)
	}

	app := dialWS(t, a, "bp-append")
	payload := strings.Repeat("x", 512)
	burstStart := time.Now()
	var maxAck time.Duration
	for i := 1; i <= msgs; i++ {
		seq := int64(i)
		ackStart := time.Now()
		app.send(map[string]any{
			"type": "append", "tenant": tenant, "epoch": 1,
			"client_msg_id": fmt.Sprintf("bp-%03d", i), "room": room, "sender": "u1",
			"text": payload,
		})
		ack := wsMustType(t, app, "ack", 5*time.Second)
		if ack.num("seq") != seq || ack.boolean("deduped") {
			t.Fatalf("burst ack[%d] = %v", i, ack)
		}
		if d := time.Since(ackStart); d > maxAck {
			maxAck = d
		}
		// Small pacing so fast readers in this single-host test are never
		// starved by the producer loop; the slow subscriber is still unread.
		time.Sleep(3 * time.Millisecond)
	}
	burstWall := time.Since(burstStart)
	if burstWall > 10*time.Second {
		t.Fatalf("burst of %d appends with one unread subscriber took %v (producer blocked by slow consumer?)", msgs, burstWall)
	}
	if maxAck > 3*time.Second {
		t.Fatalf("slowest append ack took %v with one unread subscriber; fanout must not block the producer", maxAck)
	}

	deadline := time.Now().Add(20 * time.Second)
	for i, c := range collectors {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			t.Fatalf("fast subscriber %03d did not receive %d messages within 20s (received=%d)", i, msgs, len(c.msgs))
		}
		select {
		case <-c.done:
		case <-time.After(remaining):
			t.Fatalf("fast subscriber %03d did not receive %d messages within 20s (received=%d)", i, msgs, len(c.msgs))
		}
		if c.failed != nil {
			t.Fatalf("fast subscriber %03d read failed: %v", i, c.failed)
		}
		if len(c.msgs) != msgs {
			t.Fatalf("fast subscriber %03d received %d messages, want %d", i, len(c.msgs), msgs)
		}
		for j, m := range c.msgs {
			if m.num("seq") != int64(j+1) || m.str("text") != payload || m.str("room") != room || m.str("sender") != "u1" {
				t.Fatalf("fast subscriber %03d msg[%d] = seq %d room %q sender %q len %d", i, j, m.num("seq"), m.str("room"), m.str("sender"), len(m.str("text")))
			}
		}
	}

	// The slow subscriber reconnects and catches up from its pre-burst cursor:
	// every one of the 50 records appears exactly once, in sequence order.
	slow.close()
	slow2 := dialWS(t, a, "bp-slow-resume")
	wsSubscribe(t, slow2, tenant, "")
	slow2.send(map[string]any{"type": "sync", "tenant": tenant, "after": slowCursor, "limit": totalSub * 10})
	sf := wsMustType(t, slow2, "sync", 10*time.Second)
	if sf.str("cursor") != fmt.Sprintf("c1.%d", msgs) || sf.boolean("has_more") {
		t.Fatalf("slow catch-up header: cursor=%q has_more=%v, want cursor=c1.%d has_more=false", sf.str("cursor"), sf.boolean("has_more"), msgs)
	}
	wsCheckPage(t, sf, 1, msgs)
	caught, _ := sf["messages"].([]any)
	if len(caught) != msgs {
		t.Fatalf("slow catch-up returned %d messages, want %d", len(caught), msgs)
	}
	for i, raw := range caught {
		m, _ := raw.(map[string]any)
		if m["text"] != payload || m["room"] != room {
			t.Fatalf("slow catch-up record %d = %v", i, m)
		}
	}

	// The durable log agrees: 50 records, contiguous seq, unique ids.
	full := e.All(a, tenant, 17)
	harness.CheckPrefix(t, full, msgs)
	seen := map[string]bool{}
	for _, r := range full {
		if seen[r.ID] {
			t.Fatalf("duplicate id after fanout catch-up: %s", r.ID)
		}
		seen[r.ID] = true
	}

	app.close()
	slow2.close()
	for _, w := range fast {
		w.close()
	}
}
