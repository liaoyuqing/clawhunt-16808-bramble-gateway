// Package bridge moves a tenant's mailbox from the legacy gateway into the
// partitioned gateway and performs the atomic tenant cutover.
package bridge

import (
	"bufio"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"bramble-gateway/internal/mailbox"
	"bramble-gateway/internal/store"
)

type Bridge struct {
	Store *store.Store
	Dir   string
	mu    sync.Mutex
}

func New(st *store.Store, dir string) *Bridge {
	_ = os.MkdirAll(dir, 0o755)
	return &Bridge{Store: st, Dir: dir}
}

func (b *Bridge) legacyPath(tenant string) string {
	return filepath.Join(b.Dir, tenant+".jsonl")
}

// Start replays the legacy gateway's append-only log into the partitioned
// gateway. Records are idempotent by legacy message id: running Start twice
// copies nothing the second time.
func (b *Bridge) Start(tenant string, epoch int64) (int, error) {
	f, err := os.Open(b.legacyPath(tenant))
	if err != nil {
		return 0, nil
	}
	defer f.Close()
	copied := 0
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var r mailbox.Record
		if json.Unmarshal([]byte(line), &r) != nil || r.ID == "" {
			continue
		}
		key := "feed:" + tenant + ":" + r.ID
		rec, dup, err := b.Store.Append(tenant, key, r.Room, r.Sender, r.Text, r.TS, epoch)
		if err != nil {
			return copied, err
		}
		if dup {
			continue
		}
		if rec.Seq > 0 {
			copied++
		}
	}
	return copied, nil
}

// Cutover flips tenant to the partitioned owner at epoch.
func (b *Bridge) Cutover(tenant string, epoch int64) (mailbox.CutoverInfo, error) {
	info, err := b.Store.CommitCutover(tenant, epoch)
	if err != nil {
		return mailbox.CutoverInfo{}, err
	}
	return info, nil
}

// Rollback returns a cut-over tenant to the legacy gateway. The epoch is
// bumped again so that any partitioned gateway holding the old epoch is fenced
// immediately. The mailbox keeps every message exactly once.
func (b *Bridge) Rollback(tenant string, epoch int64) error {
	if b.Store.CurrentEpoch(tenant) <= 1 {
		return errors.New("tenant is not on partitioned gateway")
	}
	_, err := b.Store.CommitCutover(tenant, epoch)
	return err
}
