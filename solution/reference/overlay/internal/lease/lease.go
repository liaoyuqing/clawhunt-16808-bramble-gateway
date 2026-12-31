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
	"context"
	"crypto/sha1"
	"encoding/json"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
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

	// rdb is set when the table is backed by Redis instead of the local files.
	rdb *redis.Client
	ns  string
}

func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	return &Store{dir: dir, path: filepath.Join(dir, "leases.json"), lock: filepath.Join(dir, "leases.lock"), Now: time.Now}, nil
}

// OpenRedis opens the same lease table in Redis. Every key is namespaced by a
// hash of dir so independent runs that share one Redis server stay isolated,
// while the gateways of one run (which share -lease-dir) see the same table.
// A lease is a JSON string with a Redis TTL (SET NX PX semantics); the epoch
// counter is a separate INCR key so it stays monotonic after the lease key
// expires. All compare-and-swap transitions run as Lua scripts.
func OpenRedis(addr, dir string) (*Store, error) {
	if addr == "" {
		return nil, errors.New("lease: redis address is empty")
	}
	rdb := redis.NewClient(&redis.Options{Addr: addr})
	if err := rdb.Ping(context.Background()).Err(); err != nil {
		return nil, err
	}
	return &Store{rdb: rdb, ns: Namespace(dir), Now: time.Now}, nil
}

// Namespace returns the short isolation prefix derived from a local state
// directory. Two runs using different directories never share rows or keys.
func Namespace(dir string) string {
	abs, err := filepath.Abs(dir)
	if err != nil {
		abs = dir
	}
	sum := sha1.Sum([]byte(filepath.Clean(abs)))
	return hex.EncodeToString(sum[:])[:12]
}

func (s *Store) leaseKey(tenant string) string { return "bramble:lease:" + s.ns + ":" + tenant }
func (s *Store) epochKey(tenant string) string { return "bramble:lease-epoch:" + s.ns + ":" + tenant }

var redisAcquire = redis.NewScript(`
local cur = redis.call('GET', KEYS[1])
local now = tonumber(ARGV[3])
local ttl = tonumber(ARGV[4])
if cur then
  local ok, t = pcall(cjson.decode, cur)
  if ok and t['owner'] == ARGV[1] then
    t['expires_at_ms'] = now + ttl
    redis.call('SET', KEYS[1], cjson.encode(t), 'PX', ttl)
    return {1, tonumber(t['epoch']), now + ttl}
  end
  return {0, 0, 0}
end
local epoch = redis.call('INCR', KEYS[2])
local lease = {tenant=ARGV[2], owner=ARGV[1], epoch=epoch, expires_at_ms=now+ttl}
redis.call('SET', KEYS[1], cjson.encode(lease), 'PX', ttl)
return {1, epoch, now + ttl}
`)

var redisRenew = redis.NewScript(`
local cur = redis.call('GET', KEYS[1])
if not cur then return {0, 0, 0} end
local ok, t = pcall(cjson.decode, cur)
if not ok or t['owner'] ~= ARGV[1] or tonumber(t['epoch']) ~= tonumber(ARGV[2]) then
  return {0, 0, 0}
end
t['expires_at_ms'] = tonumber(ARGV[3]) + tonumber(ARGV[4])
redis.call('SET', KEYS[1], cjson.encode(t), 'PX', tonumber(ARGV[4]))
return {1, tonumber(t['epoch']), tonumber(t['expires_at_ms'])}
`)

var redisForce = redis.NewScript(`
local epoch = tonumber(ARGV[2])
local curEpoch = tonumber(redis.call('GET', KEYS[2]) or '0')
if curEpoch < epoch then curEpoch = epoch end
redis.call('SET', KEYS[2], curEpoch)
local lease = {tenant=ARGV[3], owner=ARGV[1], epoch=epoch, expires_at_ms=tonumber(ARGV[4]) + tonumber(ARGV[5])}
redis.call('SET', KEYS[1], cjson.encode(lease), 'PX', tonumber(ARGV[5]))
return {epoch, tonumber(ARGV[4]) + tonumber(ARGV[5])}
`)

var redisRelease = redis.NewScript(`
local cur = redis.call('GET', KEYS[1])
if cur then
  local ok, t = pcall(cjson.decode, cur)
  if ok and t['owner'] == ARGV[1] and tonumber(t['epoch']) == tonumber(ARGV[2]) then
    redis.call('DEL', KEYS[1])
    redis.call('DEL', KEYS[2])
    return 1
  end
end
return 0
`)

func (s *Store) redisLease(tenant string) (Lease, bool) {
	raw, err := s.rdb.Get(context.Background(), s.leaseKey(tenant)).Result()
	if err != nil {
		return Lease{}, false
	}
	var l Lease
	if json.Unmarshal([]byte(raw), &l) != nil {
		return Lease{}, false
	}
	return l, true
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
	if s.rdb != nil {
		ttlMS := ttl.Milliseconds()
		if ttlMS <= 0 {
			ttlMS = 1
		}
		res, err := redisAcquire.Run(context.Background(), s.rdb, []string{s.leaseKey(tenant), s.epochKey(tenant)},
			owner, tenant, s.nowMS(), ttlMS).Int64Slice()
		if err != nil {
			return Lease{}, false, err
		}
		if len(res) != 3 || res[0] != 1 {
			return Lease{}, false, nil
		}
		return Lease{Tenant: tenant, Owner: owner, Epoch: res[1], ExpiresAtMS: res[2]}, true, nil
	}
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
	if s.rdb != nil {
		ttlMS := ttl.Milliseconds()
		if ttlMS <= 0 {
			ttlMS = 1
		}
		res, err := redisRenew.Run(context.Background(), s.rdb, []string{s.leaseKey(tenant)},
			owner, epoch, s.nowMS(), ttlMS).Int64Slice()
		if err != nil {
			return Lease{}, false, err
		}
		if len(res) != 3 || res[0] != 1 {
			return Lease{}, false, nil
		}
		return Lease{Tenant: tenant, Owner: owner, Epoch: res[1], ExpiresAtMS: res[2]}, true, nil
	}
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
	if s.rdb != nil {
		cur, ok := s.redisLease(tenant)
		return ok && cur.Owner == owner && cur.Epoch == epoch
	}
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
	if s.rdb != nil {
		return s.redisLease(tenant)
	}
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
	if s.rdb != nil {
		ttlMS := ttl.Milliseconds()
		if ttlMS <= 0 {
			ttlMS = 1
		}
		res, err := redisForce.Run(context.Background(), s.rdb, []string{s.leaseKey(tenant), s.epochKey(tenant)},
			owner, epoch, tenant, s.nowMS(), ttlMS).Int64Slice()
		if err != nil {
			return Lease{}, err
		}
		if len(res) != 2 {
			return Lease{}, errors.New("lease: unexpected redis reply")
		}
		return Lease{Tenant: tenant, Owner: owner, Epoch: epoch, ExpiresAtMS: res[1]}, nil
	}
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
	if s.rdb != nil {
		_, err := redisRelease.Run(context.Background(), s.rdb, []string{s.leaseKey(tenant), s.epochKey(tenant)}, owner, epoch).Result()
		return err
	}
	return s.withLock(func(t *table) error {
		cur, exists := t.Leases[tenant]
		if exists && cur.Owner == owner && cur.Epoch == epoch {
			delete(t.Leases, tenant)
		}
		return nil
	})
}
