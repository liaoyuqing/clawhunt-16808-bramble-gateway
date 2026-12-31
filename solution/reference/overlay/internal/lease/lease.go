// Package lease implements the gateway shard lease table.
//
// A shard is a tenant. Every gateway instance that wants to write for a tenant
// must hold the tenant's lease. A lease carries a monotonic epoch; acquiring a
// tenant from a different owner (or after the previous lease expired) bumps the
// epoch, which permanently fences every older owner. The table is stored in a
// JSON file guarded by a short-lived lock file so that several gateway
// processes can share one table on a single host.
package lease

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"
)

var ErrNotOwner = errors.New("not lease owner")

type Lease struct {
	Tenant      string `json:"tenant"`
	Owner       string `json:"owner"`
	Epoch       int64  `json:"epoch"`
	ExpiresAtMS int64  `json:"expires_at_ms"`
}

type table struct {
	Leases map[string]Lease `json:"leases"`
}

type Store struct {
	mu   sync.Mutex
	dir  string
	path string
	lock string
	Now  func() time.Time
}

func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	return &Store{dir: dir, path: filepath.Join(dir, "leases.json"), lock: filepath.Join(dir, "leases.lock"), Now: time.Now}, nil
}

func (s *Store) nowMS() int64 { return s.Now().UnixMilli() }

func (s *Store) withLock(fn func(*table) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	deadline := time.Now().Add(3 * time.Second)
	for {
		f, err := os.OpenFile(s.lock, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err == nil {
			f.Close()
			break
		}
		if st, serr := os.Stat(s.lock); serr == nil && time.Since(st.ModTime()) > 5*time.Second {
			os.Remove(s.lock)
			continue
		}
		if time.Now().After(deadline) {
			return errors.New("lease table lock timeout")
		}
		time.Sleep(2 * time.Millisecond)
	}
	defer os.Remove(s.lock)

	t := &table{Leases: map[string]Lease{}}
	if raw, err := os.ReadFile(s.path); err == nil && len(raw) > 0 {
		_ = json.Unmarshal(raw, t)
	}
	if err := fn(t); err != nil {
		return err
	}
	raw, err := json.Marshal(t)
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

// Acquire claims tenant for owner. It succeeds when the tenant has no lease,
// when the current lease has expired, or when owner already holds it.
func (s *Store) Acquire(tenant, owner string, ttl time.Duration) (Lease, bool, error) {
	var out Lease
	ok := false
	err := s.withLock(func(t *table) error {
		cur, exists := t.Leases[tenant]
		now := s.nowMS()
		switch {
		case !exists:
			out = Lease{Tenant: tenant, Owner: owner, Epoch: 1, ExpiresAtMS: now + ttl.Milliseconds()}
		case cur.Owner == owner && cur.ExpiresAtMS > now:
			out = cur
			out.ExpiresAtMS = now + ttl.Milliseconds()
		case cur.ExpiresAtMS <= now:
			out = Lease{Tenant: tenant, Owner: owner, Epoch: cur.Epoch + 1, ExpiresAtMS: now + ttl.Milliseconds()}
		default:
			return nil
		}
		t.Leases[tenant] = out
		ok = true
		return nil
	})
	return out, ok, err
}

// Renew extends the lease only if owner still holds it with the same epoch and
// the lease has not expired. A lease that expired is lost forever.
func (s *Store) Renew(tenant, owner string, epoch int64, ttl time.Duration) (Lease, bool, error) {
	var out Lease
	ok := false
	err := s.withLock(func(t *table) error {
		cur, exists := t.Leases[tenant]
		now := s.nowMS()
		if !exists || cur.Owner != owner || cur.Epoch != epoch || cur.ExpiresAtMS <= now {
			return nil
		}
		out = cur
		out.ExpiresAtMS = now + ttl.Milliseconds()
		t.Leases[tenant] = out
		ok = true
		return nil
	})
	return out, ok, err
}

// Check reports whether owner holds a live lease for tenant at epoch.
func (s *Store) Check(tenant, owner string, epoch int64) bool {
	res := false
	_ = s.withLock(func(t *table) error {
		cur, exists := t.Leases[tenant]
		res = exists && cur.Owner == owner && cur.Epoch == epoch && cur.ExpiresAtMS > s.nowMS()
		return nil
	})
	return res
}

// Get returns the current lease for tenant, if any.
func (s *Store) Get(tenant string) (Lease, bool) {
	var out Lease
	ok := false
	_ = s.withLock(func(t *table) error {
		if cur, exists := t.Leases[tenant]; exists {
			out = cur
			ok = true
		}
		return nil
	})
	return out, ok
}

// ForceAcquire replaces whatever lease exists with owner at the given epoch.
// Used by the migration controller when it hands a tenant from the legacy
// gateway to the partitioned gateway (or back during rollback).
func (s *Store) ForceAcquire(tenant, owner string, epoch int64, ttl time.Duration) (Lease, error) {
	out := Lease{}
	err := s.withLock(func(t *table) error {
		out = Lease{Tenant: tenant, Owner: owner, Epoch: epoch, ExpiresAtMS: s.nowMS() + ttl.Milliseconds()}
		t.Leases[tenant] = out
		return nil
	})
	return out, err
}

// Release drops a lease held by owner at epoch.
func (s *Store) Release(tenant, owner string, epoch int64) error {
	return s.withLock(func(t *table) error {
		cur, exists := t.Leases[tenant]
		if exists && cur.Owner == owner && cur.Epoch == epoch {
			delete(t.Leases, tenant)
		}
		return nil
	})
}
