// Package store is the mailbox engine skeleton handed to candidates.
//
// The starter only supports the legacy single-writer path used by the old
// gateway smoke test. Every migration-facing method must be implemented.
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

	"bramble-gateway/internal/mailbox"
)

var (
	ErrFenced    = errors.New("fenced: tenant has moved to a newer epoch")
	ErrBadCursor = errors.New("bad cursor")
	ErrNotReady  = errors.New("not_implemented")
)

type Record = mailbox.Record

type Store struct {
	dir string

	mu      sync.Mutex
	tenants map[string]*tenant
}

func Open(dir string, reference bool) (*Store, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	return &Store{dir: dir, tenants: map[string]*tenant{}}, nil
}

type tenant struct {
	id       string
	mu       sync.Mutex
	recs     []Record
	bySeq    map[int64]Record
	epoch    int64
	inflight int
	file     *os.File
}

func (s *Store) tenantLocked(name string) (*tenant, error) {
	if t, ok := s.tenants[name]; ok {
		return t, nil
	}
	if err := os.MkdirAll(filepath.Join(s.dir, name), 0o755); err != nil {
		return nil, err
	}
	t := &tenant{id: name, bySeq: map[int64]Record{}, epoch: 1}
	if f, err := os.Open(filepath.Join(s.dir, name, "mailbox.jsonl")); err == nil {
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
			}
		}
		f.Close()
	}
	sort.SliceStable(t.recs, func(i, j int) bool { return t.recs[i].Seq < t.recs[j].Seq })
	var err error
	t.file, err = os.OpenFile(filepath.Join(s.dir, name, "mailbox.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	s.tenants[name] = t
	return t, nil
}

func (s *Store) CurrentEpoch(name string) int64 { return 1 }

// Append is the one write primitive the legacy smoke test relies on.
func (s *Store) Append(tenantName, key, room, sender, text string, ts int64, epoch int64) (Record, bool, error) {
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

func (s *Store) Snapshot(tenantName string) ([]Record, string, error) {
	return nil, "", ErrNotReady
}

func (s *Store) Sync(tenantName string, after string, limit int) ([]Record, string, bool, error) {
	return nil, "", false, ErrNotReady
}

func (s *Store) CommitCutover(tenantName string, epoch int64) (mailbox.CutoverInfo, error) {
	return mailbox.CutoverInfo{}, ErrNotReady
}

var _ = time.Now
