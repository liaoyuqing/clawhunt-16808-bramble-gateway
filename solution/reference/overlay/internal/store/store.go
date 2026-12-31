// Package store is the reference implementation of the mailbox engine.
//
// Design:
//   - Every tenant has exactly one writer: the gateway that holds the tenant's
//     lease at the current epoch. That writer is the only producer of sequence
//     numbers, so a consumer observes a contiguous prefix 1..N for every tenant.
//   - Dedupe is keyed on the record id (client_msg_id for gateway writes,
//     legacy message id for bridge writes) under the tenant lock. Re-sending
//     the same key returns the original record (same seq) and appends nothing.
//   - Append is two-phase: a sequence number is allocated and the write is
//     counted in flight, then the record is flushed. Sync only exposes the
//     contiguous visible prefix.
//   - Cutover is a single compare-and-set. It fences new writes at older
//     epochs immediately, waits until every write accepted before the flip is
//     visible, and only then publishes the epoch marker whose mark equals the
//     last sequence number covered by the flip.
package store

import (
	"bufio"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"bramble-gateway/internal/mailbox"
)

var (
	ErrFenced    = errors.New("fenced: tenant has moved to a newer epoch")
	ErrBadCursor = errors.New("bad cursor")
)

type Record = mailbox.Record

type Store struct {
	dir        string
	ref        bool
	writeDelay time.Duration

	mu      sync.Mutex
	tenants map[string]*tenant

	// pg is set when the mailbox is backed by PostgreSQL instead of local files.
	pg *pgxpool.Pool
	ns string
	// onAppend is called after a record is durably stored (used by the events
	// publisher). It is never called for a deduplicated append.
	onAppend func(tenant string, rec Record)
}

func Open(dir string, reference bool) (*Store, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	return &Store{dir: dir, ref: reference, tenants: map[string]*tenant{}}, nil
}

func (s *Store) Reference() bool { return s.ref }

// SetWriteDelay installs an artificial delay between sequence allocation and
// the durable append (used by the fence scenario to widen the cutover window).
func (s *Store) SetWriteDelay(d time.Duration) { s.writeDelay = d }

// SetOnAppend installs a hook that observes every newly stored record.
func (s *Store) SetOnAppend(fn func(tenant string, rec Record)) { s.onAppend = fn }

func (s *Store) notifyAppend(tenant string, r Record) {
	if s.onAppend != nil {
		s.onAppend(tenant, r)
	}
}

func (s *Store) logPath(tenant string) string   { return filepath.Join(s.dir, tenant, "mailbox.jsonl") }
func (s *Store) epochPath(tenant string) string { return filepath.Join(s.dir, tenant, "epoch.json") }

type tenant struct {
	id    string
	mu    sync.Mutex
	cond  *sync.Cond
	recs  []Record
	bySeq map[int64]Record
	byKey map[string]Record

	epoch        int64
	cutoverEpoch int64
	barrierEpoch int64
	inflight     int
	inflightKeys map[string]bool
	nextAlloc    int64
	file         *os.File
}

func (s *Store) tenantLocked(name string) (*tenant, error) {
	if t, ok := s.tenants[name]; ok {
		return t, nil
	}
	if err := os.MkdirAll(filepath.Join(s.dir, name), 0o755); err != nil {
		return nil, err
	}
	t := &tenant{id: name, bySeq: map[int64]Record{}, byKey: map[string]Record{}, inflightKeys: map[string]bool{}, epoch: 1}
	t.cond = sync.NewCond(&t.mu)
	f, err := os.Open(s.logPath(name))
	if err == nil {
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" {
				continue
			}
			var r Record
			if json.Unmarshal([]byte(line), &r) == nil && r.Kind == mailbox.RecMessage {
				t.recs = append(t.recs, r)
				t.bySeq[r.Seq] = r
				if _, ok := t.byKey[r.ID]; !ok {
					t.byKey[r.ID] = r
				}
				if r.Seq > t.nextAlloc {
					t.nextAlloc = r.Seq
				}
			}
		}
		f.Close()
	}
	sort.SliceStable(t.recs, func(i, j int) bool { return t.recs[i].Seq < t.recs[j].Seq })
	t.file, err = os.OpenFile(s.logPath(name), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	if raw, err := os.ReadFile(s.epochPath(name)); err == nil && len(raw) > 0 {
		var ci mailbox.CutoverInfo
		if json.Unmarshal(raw, &ci) == nil {
			t.epoch = ci.Epoch
			t.cutoverEpoch = ci.Epoch
		}
	}
	s.tenants[name] = t
	return t, nil
}

func (s *Store) CurrentEpoch(name string) int64 {
	if s.pg != nil {
		return s.pgCurrentEpoch(name)
	}
	s.mu.Lock()
	t, err := s.tenantLocked(name)
	s.mu.Unlock()
	if err != nil {
		return 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.epoch
}

func (t *tenant) prefix() []Record {
	out := make([]Record, 0, len(t.recs))
	for n := int64(1); ; n++ {
		r, ok := t.bySeq[n]
		if !ok {
			break
		}
		out = append(out, r)
	}
	return out
}

func EncodeCursor(n int64) string {
	if n <= 0 {
		return ""
	}
	b, _ := json.Marshal(n)
	return "c1." + string(b)
}

func DecodeCursor(s string) (int64, error) {
	if s == "" {
		return 0, nil
	}
	if !strings.HasPrefix(s, "c1.") {
		return 0, ErrBadCursor
	}
	var n int64
	if err := json.Unmarshal([]byte(strings.TrimPrefix(s, "c1.")), &n); err != nil || n < 0 {
		return 0, ErrBadCursor
	}
	return n, nil
}

// Append writes one message at the next sequence number for the tenant. epoch
// is the writer's lease epoch; a writer whose epoch is older than the tenant's
// committed or in-progress cutover epoch is fenced and nothing is written.
func (s *Store) Append(tenantName, key, room, sender, text string, ts int64, epoch int64) (Record, bool, error) {
	if s.pg != nil {
		return s.pgAppend(tenantName, key, room, sender, text, ts, epoch)
	}
	if !s.ref {
		return s.appendStarter(tenantName, key, room, sender, text, ts)
	}
	s.mu.Lock()
	t, err := s.tenantLocked(tenantName)
	s.mu.Unlock()
	if err != nil {
		return Record{}, false, err
	}
	t.mu.Lock()
	if t.cutoverEpoch > 0 && epoch < t.cutoverEpoch {
		t.mu.Unlock()
		return Record{}, false, ErrFenced
	}
	if t.barrierEpoch > 0 && epoch < t.barrierEpoch {
		t.mu.Unlock()
		return Record{}, false, ErrFenced
	}
	if old, ok := t.byKey[key]; ok {
		t.mu.Unlock()
		return old, true, nil
	}
	for t.inflightKeys[key] {
		t.cond.Wait()
	}
	next := t.nextAlloc + 1
	t.nextAlloc = next
	t.inflight++
	t.inflightKeys[key] = true
	t.mu.Unlock()

	// Phase two: flush the allocated record. The sequence number is already
	// reserved, so the write must land (or the tenant log would have a hole).
	if s.writeDelay > 0 {
		time.Sleep(s.writeDelay)
	}

	t.mu.Lock()
	r := Record{Kind: mailbox.RecMessage, Seq: next, ID: key, Room: room, Sender: sender, Text: text, TS: ts}
	b, _ := json.Marshal(r)
	_, werr := t.file.Write(append(b, '\n'))
	if werr == nil {
		t.recs = append(t.recs, r)
		t.bySeq[r.Seq] = r
		t.byKey[key] = r
	}
	delete(t.inflightKeys, key)
	t.inflight--
	t.cond.Broadcast()
	t.mu.Unlock()
	if werr != nil {
		return Record{}, false, werr
	}
	s.notifyAppend(tenantName, r)
	return r, false, nil
}

// Snapshot returns the accounted contiguous prefix with its cursor.
func (s *Store) Snapshot(tenantName string) ([]Record, string, error) {
	if s.pg != nil {
		return s.pgSnapshot(tenantName)
	}
	s.mu.Lock()
	t, err := s.tenantLocked(tenantName)
	s.mu.Unlock()
	if err != nil {
		return nil, "", err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if !s.ref {
		p := s.starterList(t)
		return p, EncodeCursor(int64(len(p))), nil
	}
	p := t.prefix()
	return p, EncodeCursor(int64(len(p))), nil
}

// Sync returns the messages strictly after the cursor's acknowledged prefix.
func (s *Store) Sync(tenantName, after string, limit int) ([]Record, string, bool, error) {
	if s.pg != nil {
		return s.pgSync(tenantName, after, limit)
	}
	s.mu.Lock()
	t, err := s.tenantLocked(tenantName)
	s.mu.Unlock()
	if err != nil {
		return nil, "", false, err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	afterN, err := DecodeCursor(after)
	if err != nil {
		return nil, "", false, err
	}
	if !s.ref {
		all := s.starterList(t)
		if afterN > int64(len(all)) {
			afterN = int64(len(all))
		}
		if limit <= 0 {
			limit = 100
		}
		page := all[afterN:]
		if len(page) > limit {
			page = page[:limit]
		}
		end := afterN + int64(len(page))
		return page, EncodeCursor(end), end < int64(len(all)), nil
	}
	p := t.prefix()
	if afterN > int64(len(p)) {
		return nil, "", false, ErrBadCursor
	}
	end := len(p)
	if limit > 0 && int(afterN)+limit < end {
		end = int(afterN) + limit
	}
	page := make([]Record, end-int(afterN))
	copy(page, p[afterN:end])
	return page, EncodeCursor(int64(end)), end < len(p), nil
}

// CommitCutover performs the single compare-and-set that flips the tenant.
func (s *Store) CommitCutover(tenantName string, epoch int64) (mailbox.CutoverInfo, error) {
	if s.pg != nil {
		return s.pgCommitCutover(tenantName, epoch)
	}
	s.mu.Lock()
	t, err := s.tenantLocked(tenantName)
	s.mu.Unlock()
	if err != nil {
		return mailbox.CutoverInfo{}, err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if epoch <= t.epoch {
		return mailbox.CutoverInfo{}, errors.New("cutover epoch must increase")
	}
	t.barrierEpoch = epoch
	for t.inflight > 0 {
		t.cond.Wait()
	}
	mark := t.nextAlloc
	t.epoch = epoch
	t.cutoverEpoch = epoch
	t.barrierEpoch = 0
	info := mailbox.CutoverInfo{Tenant: tenantName, Epoch: epoch, Mark: mark, At: time.Now().UTC().Format(time.RFC3339Nano)}
	raw, _ := json.Marshal(info)
	tmp := s.epochPath(tenantName) + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return mailbox.CutoverInfo{}, err
	}
	if err := os.Rename(tmp, s.epochPath(tenantName)); err != nil {
		return mailbox.CutoverInfo{}, err
	}
	return info, nil
}

// ---------- starter behaviour (deliberately incomplete) ----------

func (s *Store) appendStarter(tenantName, key, room, sender, text string, ts int64) (Record, bool, error) {
	s.mu.Lock()
	t, err := s.tenantLocked(tenantName)
	s.mu.Unlock()
	if err != nil {
		return Record{}, false, err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	next := int64(len(t.recs)) + 1
	r := Record{Kind: mailbox.RecMessage, Seq: next, ID: key, Room: room, Sender: sender, Text: text, TS: ts}
	b, _ := json.Marshal(r)
	if _, err := t.file.Write(append(b, '\n')); err != nil {
		return Record{}, false, err
	}
	t.recs = append(t.recs, r)
	t.bySeq[r.Seq] = r
	return r, false, nil
}

func (s *Store) starterList(t *tenant) []Record {
	out := make([]Record, len(t.recs))
	copy(out, t.recs)
	return out
}