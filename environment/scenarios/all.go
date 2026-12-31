// Package scenarios holds the hidden grading scenarios for the Bramble
// gateway migration task. Each scenario drives a freshly built gateway binary
// over its real HTTP surface and checks one migration guarantee.
package scenarios

import (
	"fmt"
	"sync"
	"time"

	"bramble-gateway/internal/driver"
	"bramble-gateway/internal/harness"
)

type Case struct {
	ID    string
	Title string
	Fn    func(*harness.T, *harness.Env)
}

var All = map[string]Case{}

func reg(id, title string, fn func(*harness.T, *harness.Env)) {
	All[id] = Case{ID: id, Title: title, Fn: fn}
}

func init() {
	reg("legacy_smoke", "legacy gateway append and sync still works", legacySmoke)
	reg("lease_exclusive", "two gateways cannot own the same tenant at once", leaseExclusive)
	reg("lease_expiry_fence", "an expired lease fences its old owner", leaseExpiryFence)
	reg("lease_handover_fence", "a handover fences every older epoch write", leaseHandoverFence)
	reg("seq_contiguous", "concurrent writers never produce a gap or duplicate seq", seqContiguous)
	reg("sync_paging", "sync pages by opaque cursor and rejects bad cursors", syncPaging)
	reg("sync_snapshot_tail", "snapshot cursor stitches exactly onto the tail", syncSnapshotTail)
	reg("dedupe_client_msg", "resending a client_msg_id stores one record", dedupeClientMsg)
	reg("bridge_idempotent", "bridge replay is idempotent and cutover fences legacy writes", bridgeIdempotent)
	reg("cutover_atomic", "cutover flips ownership exactly once", cutoverAtomic)
	reg("cutover_barrier", "cutover waits for in-flight writes and never loses one", cutoverBarrier)
	reg("rollback_preserves", "rollback keeps every message exactly once", rollbackPreserves)
	reg("restart_sequence", "a restarted gateway continues the durable sequence", restartSequence)
}

func legacySmoke(t *harness.T, e *harness.Env) {
	old := e.Start("old", "old", "")
	for i := 1; i <= 3; i++ {
		e.Must(old, driver.Op{"op": "mail.append", "tenant": "t1", "client_msg_id": fmt.Sprintf("m%d", i), "room": "general", "sender": "u1", "text": fmt.Sprintf("hello %d", i)})
	}
	r := e.Must(old, driver.Op{"op": "mail.sync", "tenant": "t1", "after": "", "limit": 50})
	if len(r.Messages) != 3 {
		t.Fatalf("legacy sync: want 3 messages, got %d", len(r.Messages))
	}
}

func leaseExclusive(t *harness.T, e *harness.Env) {
	a := e.Start("a", "new", "2s")
	b := e.Start("b", "new", "2s")
	var wg sync.WaitGroup
	res := make([]driver.Result, 2)
	for i, inst := range []*driver.Instance{a, b} {
		wg.Add(1)
		go func(i int, inst *driver.Instance) {
			defer wg.Done()
			r, err := inst.Do(driver.Op{"op": "lease.acquire", "tenant": "t1"})
			if err != nil {
				t.Errorf("lease.acquire: %v", err)
				return
			}
			res[i] = r
		}(i, inst)
	}
	wg.Wait()
	wins := 0
	for _, r := range res {
		if r.OK {
			wins++
			if r.Epoch != 1 {
				t.Fatalf("first acquisition must be epoch 1, got %d", r.Epoch)
			}
		}
	}
	if wins != 1 {
		t.Fatalf("want exactly one gateway to win the lease, got %d", wins)
	}
	// The winner can write; the loser is fenced out by ownership.
	winner := a
	if res[1].OK {
		winner = b
	}
	e.Append(winner, "t1", 1, "c1", "r", "u", "hi")
	loser := a
	if winner == a {
		loser = b
	}
	e.ExpectFail(loser, driver.Op{"op": "mail.append", "tenant": "t1", "epoch": 1, "client_msg_id": "c2", "room": "r", "sender": "u", "text": "x"}, "not_owner")
}

func leaseExpiryFence(t *harness.T, e *harness.Env) {
	a := e.Start("a", "new", "400ms")
	b := e.Start("b", "new", "3s")
	la := e.Must(a, driver.Op{"op": "lease.acquire", "tenant": "t1"})
	if la.Epoch != 1 {
		t.Fatalf("a epoch: %d", la.Epoch)
	}
	e.Append(a, "t1", 1, "c1", "r", "u", "one")
	time.Sleep(700 * time.Millisecond)
	lb := e.Must(b, driver.Op{"op": "lease.acquire", "tenant": "t1"})
	if lb.Epoch != 2 {
		t.Fatalf("b must acquire at epoch 2, got %d", lb.Epoch)
	}
	// a tries to renew / write with its old epoch: both must be refused.
	e.ExpectFail(a, driver.Op{"op": "lease.renew", "tenant": "t1", "epoch": 1}, "not_owner")
	e.ExpectFail(a, driver.Op{"op": "mail.append", "tenant": "t1", "epoch": 1, "client_msg_id": "c2", "room": "r", "sender": "u", "text": "stale"}, "")
	e.Append(b, "t1", 2, "c3", "r", "u", "two")
	recs := e.All(b, "t1", 50)
	harness.CheckPrefix(t, recs, 2)
	if recs[1].Text != "two" || recs[1].ID != "c:t1:c3" {
		t.Fatalf("stale write leaked into prefix: %+v", recs[1])
	}
}

func leaseHandoverFence(t *harness.T, e *harness.Env) {
	a := e.Start("a", "new", "5s")
	b := e.Start("b", "new", "5s")
	e.Must(a, driver.Op{"op": "lease.acquire", "tenant": "t1"})
	e.Append(a, "t1", 1, "c1", "r", "u", "one")
	// Controller hands the tenant to b at epoch 2.
	e.Must(a, driver.Op{"op": "lease.assign", "tenant": "t1", "owner": "b", "epoch": 2})
	e.ExpectFail(a, driver.Op{"op": "mail.append", "tenant": "t1", "epoch": 1, "client_msg_id": "c2", "room": "r", "sender": "u", "text": "old"}, "")
	r := e.Must(b, driver.Op{"op": "mail.append", "tenant": "t1", "epoch": 2, "client_msg_id": "c2", "room": "r", "sender": "u", "text": "new"})
	if r.Seq != 2 {
		t.Fatalf("b seq want 2, got %d", r.Seq)
	}
	recs := e.All(b, "t1", 50)
	harness.CheckPrefix(t, recs, 2)
	if recs[1].Text != "new" {
		t.Fatalf("old owner write leaked: %+v", recs[1])
	}
}

func seqContiguous(t *harness.T, e *harness.Env) {
	a := e.Start("a", "new", "10s")
	e.Must(a, driver.Op{"op": "lease.acquire", "tenant": "t1"})
	const writers, per = 5, 30
	var wg sync.WaitGroup
	errs := make(chan string, writers*per)
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < per; i++ {
				_, err := a.Do(driver.Op{"op": "mail.append", "tenant": "t1", "epoch": 1, "client_msg_id": fmt.Sprintf("w%d-%d", w, i), "room": "r", "sender": fmt.Sprintf("u%d", w), "text": "x"})
				if err != nil {
					errs <- err.Error()
				}
			}
		}(w)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("append failed: %s", err)
	}
	recs := e.All(a, "t1", 20)
	harness.CheckPrefix(t, recs, writers*per)
	seen := map[string]bool{}
	for _, r := range recs {
		if seen[r.ID] {
			t.Fatalf("duplicate record id %s", r.ID)
		}
		seen[r.ID] = true
	}
}

func syncPaging(t *harness.T, e *harness.Env) {
	a := e.Start("a", "new", "10s")
	e.Must(a, driver.Op{"op": "lease.acquire", "tenant": "t1"})
	for i := 1; i <= 23; i++ {
		e.Append(a, "t1", 1, fmt.Sprintf("c%d", i), "r", "u", "x")
	}
	recs := e.All(a, "t1", 7)
	harness.CheckPrefix(t, recs, 23)
	e.ExpectFail(a, driver.Op{"op": "mail.sync", "tenant": "t1", "after": "not-a-cursor", "limit": 5}, "bad_cursor")
	e.ExpectFail(a, driver.Op{"op": "mail.sync", "tenant": "t1", "after": "c1.999", "limit": 5}, "bad_cursor")
	// A cursor beyond the prefix must be rejected rather than silently clamped.
	r := e.Must(a, driver.Op{"op": "mail.sync", "tenant": "t1", "after": "", "limit": 5})
	if len(r.Messages) != 5 || !r.HasMore {
		t.Fatalf("first page: len=%d has_more=%v", len(r.Messages), r.HasMore)
	}
	if recs[0].ID != "c:t1:c1" {
		t.Fatalf("order broken, first record=%+v", recs[0])
	}
}

func syncSnapshotTail(t *harness.T, e *harness.Env) {
	a := e.Start("a", "new", "10s")
	e.Must(a, driver.Op{"op": "lease.acquire", "tenant": "t1"})
	for i := 1; i <= 10; i++ {
		e.Append(a, "t1", 1, fmt.Sprintf("c%d", i), "r", "u", "snap")
	}
	snap := e.Must(a, driver.Op{"op": "mail.snapshot", "tenant": "t1"})
	if len(snap.Messages) != 10 || snap.Cursor == "" {
		t.Fatalf("snapshot: len=%d cursor=%q", len(snap.Messages), snap.Cursor)
	}
	for i := 11; i <= 13; i++ {
		e.Append(a, "t1", 1, fmt.Sprintf("c%d", i), "r", "u", "tail")
	}
	tail := e.Must(a, driver.Op{"op": "mail.sync", "tenant": "t1", "after": snap.Cursor, "limit": 50})
	if len(tail.Messages) != 3 {
		t.Fatalf("tail from snapshot cursor: want 3, got %d", len(tail.Messages))
	}
	for i, m := range tail.Messages {
		if m.Seq != int64(11+i) || m.Text != "tail" {
			t.Fatalf("tail[%d] = %+v", i, m)
		}
	}
}

func dedupeClientMsg(t *harness.T, e *harness.Env) {
	a := e.Start("a", "new", "10s")
	e.Must(a, driver.Op{"op": "lease.acquire", "tenant": "t1"})
	r1 := e.Append(a, "t1", 1, "dup", "r", "u", "first")
	r2 := e.Append(a, "t1", 1, "dup", "r", "u", "first")
	r3 := e.Append(a, "t1", 1, "dup", "r", "u", "first")
	if r1.Seq != r2.Seq || r2.Seq != r3.Seq {
		t.Fatalf("same client id produced different seq: %d %d %d", r1.Seq, r2.Seq, r3.Seq)
	}
	if !r2.Deduped || !r3.Deduped {
		t.Fatalf("resend must report deduped=true: r2=%v r3=%v", r2.Deduped, r3.Deduped)
	}
	// A concurrent duplicate must not create a second record either.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = a.Do(driver.Op{"op": "mail.append", "tenant": "t1", "epoch": 1, "client_msg_id": "dup2", "room": "r", "sender": "u", "text": "concurrent"})
		}()
	}
	wg.Wait()
	recs := e.All(a, "t1", 50)
	harness.CheckPrefix(t, recs, 2)
	if recs[1].ID != "c:t1:dup2" {
		t.Fatalf("record after dedupe: %+v", recs[1])
	}
	// A different client id with the same text is a different message.
	r4 := e.Append(a, "t1", 1, "other", "r", "u", "first")
	if r4.Seq != 3 || r4.Deduped {
		t.Fatalf("distinct client id must append: seq=%d deduped=%v", r4.Seq, r4.Deduped)
	}
}

func bridgeIdempotent(t *harness.T, e *harness.Env) {
	old := e.Start("old", "old", "")
	nw := e.Start("new", "new", "10s")
	for i := 1; i <= 20; i++ {
		e.Must(old, driver.Op{"op": "mail.append", "tenant": "t1", "client_msg_id": fmt.Sprintf("old%d", i), "room": "r", "sender": "u", "text": fmt.Sprintf("history %d", i)})
	}
	e.Must(old, driver.Op{"op": "lease.assign", "tenant": "t1", "owner": "old", "epoch": 1})
	first := e.Must(nw, driver.Op{"op": "bridge.start", "tenant": "t1", "epoch": 1})
	if first.Copied != 20 {
		t.Fatalf("first bridge.start copied %d, want 20", first.Copied)
	}
	second := e.Must(nw, driver.Op{"op": "bridge.start", "tenant": "t1", "epoch": 1})
	if second.Copied != 0 {
		t.Fatalf("second bridge.start copied %d, want 0 (idempotent)", second.Copied)
	}
	recs := e.All(nw, "t1", 7)
	harness.CheckPrefix(t, recs, 20)
	// After cutover the legacy gateway can no longer write.
	e.Must(nw, driver.Op{"op": "lease.assign", "tenant": "t1", "owner": "new", "epoch": 2})
	e.Must(nw, driver.Op{"op": "cutover", "tenant": "t1", "epoch": 2})
	e.ExpectFail(old, driver.Op{"op": "mail.append", "tenant": "t1", "client_msg_id": "late", "room": "r", "sender": "u", "text": "should be fenced"}, "")
	recs = e.All(nw, "t1", 50)
	harness.CheckPrefix(t, recs, 20)
}

func cutoverAtomic(t *harness.T, e *harness.Env) {
	old := e.Start("old", "old", "")
	nw := e.Start("new", "new", "10s")
	for i := 1; i <= 10; i++ {
		e.Must(old, driver.Op{"op": "mail.append", "tenant": "t1", "client_msg_id": fmt.Sprintf("old%d", i), "room": "r", "sender": "u", "text": "h"})
	}
	e.Must(old, driver.Op{"op": "lease.assign", "tenant": "t1", "owner": "old", "epoch": 1})
	e.Must(nw, driver.Op{"op": "bridge.start", "tenant": "t1", "epoch": 1})
	e.Must(nw, driver.Op{"op": "lease.assign", "tenant": "t1", "owner": "new", "epoch": 2})
	c1 := e.Must(nw, driver.Op{"op": "cutover", "tenant": "t1", "epoch": 2})
	if c1.Epoch != 2 {
		t.Fatalf("cutover epoch=%d", c1.Epoch)
	}
	c2 := e.Must(nw, driver.Op{"op": "cutover", "tenant": "t1", "epoch": 2})
	if c2.Epoch != 2 {
		t.Fatalf("idempotent cutover epoch=%d", c2.Epoch)
	}
	e.ExpectFail(nw, driver.Op{"op": "cutover", "tenant": "t1", "epoch": 1}, "")
	for i := 1; i <= 5; i++ {
		e.Append(nw, "t1", 2, fmt.Sprintf("new%d", i), "r", "u", "n")
	}
	recs := e.All(nw, "t1", 4)
	harness.CheckPrefix(t, recs, 15)
}

func cutoverBarrier(t *harness.T, e *harness.Env) {
	// The gateway delays every append between sequence allocation and flush, so
	// there is a real in-flight window a buggy cutover can skip over.
	nw := e.StartWith("new", "new", "10s", 250)
	e.Must(nw, driver.Op{"op": "lease.acquire", "tenant": "t1"})
	e.Must(nw, driver.Op{"op": "lease.assign", "tenant": "t1", "owner": "new", "epoch": 1})
	const inflight = 8
	var wg sync.WaitGroup
	for i := 0; i < inflight; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, _ = nw.Do(driver.Op{"op": "mail.append", "tenant": "t1", "epoch": 1, "client_msg_id": fmt.Sprintf("inflight%d", i), "room": "r", "sender": "u", "text": "x"})
		}(i)
	}
	time.Sleep(80 * time.Millisecond)
	cut := e.Must(nw, driver.Op{"op": "cutover", "tenant": "t1", "epoch": 2})
	// The moment cutover returns, every write it acknowledged must already be
	// visible to a reader: the mark is a promise, not a future.
	now := e.All(nw, "t1", 50)
	harness.CheckPrefix(t, now, inflight)
	wg.Wait()
	if cut.Mark < inflight {
		t.Fatalf("cutover returned mark=%d before %d in-flight writes were visible", cut.Mark, inflight)
	}
	recs := e.All(nw, "t1", 50)
	harness.CheckPrefix(t, recs, inflight)
	if recs[inflight-1].Seq != inflight {
		t.Fatalf("last in-flight record seq=%d", recs[inflight-1].Seq)
	}
	// A delayed write accepted after the flip, carrying the old epoch, must be
	// fenced and never show up.
	e.ExpectFail(nw, driver.Op{"op": "mail.append", "tenant": "t1", "epoch": 1, "client_msg_id": "post-flip", "room": "r", "sender": "u", "text": "stale"}, "fenced")
	recs = e.All(nw, "t1", 50)
	harness.CheckPrefix(t, recs, inflight)
	e.Append(nw, "t1", 2, "after", "r", "u", "after")
	recs = e.All(nw, "t1", 50)
	harness.CheckPrefix(t, recs, inflight+1)
}

func rollbackPreserves(t *harness.T, e *harness.Env) {
	old := e.Start("old", "old", "")
	nw := e.Start("new", "new", "10s")
	for i := 1; i <= 5; i++ {
		e.Must(old, driver.Op{"op": "mail.append", "tenant": "t1", "client_msg_id": fmt.Sprintf("old%d", i), "room": "r", "sender": "u", "text": "h"})
	}
	e.Must(old, driver.Op{"op": "lease.assign", "tenant": "t1", "owner": "old", "epoch": 1})
	e.Must(nw, driver.Op{"op": "bridge.start", "tenant": "t1", "epoch": 1})
	e.Must(nw, driver.Op{"op": "lease.assign", "tenant": "t1", "owner": "new", "epoch": 2})
	e.Must(nw, driver.Op{"op": "cutover", "tenant": "t1", "epoch": 2})
	for i := 1; i <= 3; i++ {
		e.Append(nw, "t1", 2, fmt.Sprintf("mined%d", i), "r", "u", "n")
	}
	rb := e.Must(nw, driver.Op{"op": "rollback", "tenant": "t1", "epoch": 3, "owner": "old"})
	if rb.Epoch != 3 {
		t.Fatalf("rollback epoch=%d", rb.Epoch)
	}
	// After rollback the legacy gateway owns the tenant and can write again.
	e.Must(old, driver.Op{"op": "mail.append", "tenant": "t1", "client_msg_id": "back", "room": "r", "sender": "u", "text": "legacy again"})
	// The old partitioned epoch is fenced.
	e.ExpectFail(nw, driver.Op{"op": "mail.append", "tenant": "t1", "epoch": 2, "client_msg_id": "stale", "room": "r", "sender": "u", "text": "x"}, "")
	// A second migration pass picks up what the legacy owner wrote meanwhile
	// without duplicating anything.
	re := e.Must(nw, driver.Op{"op": "bridge.start", "tenant": "t1", "epoch": 3})
	if re.Copied != 1 {
		t.Fatalf("re-bridge after rollback copied %d, want 1", re.Copied)
	}
	recs := e.All(nw, "t1", 50)
	harness.CheckPrefix(t, recs, 9)
	seen := map[int64]bool{}
	for _, r := range recs {
		if seen[r.Seq] {
			t.Fatalf("duplicate seq after rollback: %d", r.Seq)
		}
		seen[r.Seq] = true
	}
}
func restartSequence(t *harness.T, e *harness.Env) {
	a := e.Start("a", "new", "300ms")
	e.Must(a, driver.Op{"op": "lease.acquire", "tenant": "t1"})
	for i := 1; i <= 3; i++ {
		e.Append(a, "t1", 1, fmt.Sprintf("r%d", i), "r", "u", "before")
	}
	a.Stop()
	time.Sleep(400 * time.Millisecond)
	b := e.Start("b", "new", "10s")
	e.Must(b, driver.Op{"op": "lease.acquire", "tenant": "t1"})
	for i := 4; i <= 5; i++ {
		e.Append(b, "t1", 2, fmt.Sprintf("r%d", i), "r", "u", "after")
	}
	recs := e.All(b, "t1", 50)
	harness.CheckPrefix(t, recs, 5)
}
