// Package bridge is the tenant migration bridge skeleton.
package bridge

import (
	"errors"

	"bramble-gateway/internal/mailbox"
	"bramble-gateway/internal/store"
)

type Bridge struct {
	Store *store.Store
	Dir   string
}

func New(st *store.Store, dir string) *Bridge { return &Bridge{Store: st, Dir: dir} }

// Start replays the legacy append log into the partitioned store.
func (b *Bridge) Start(tenant string, epoch int64) (int, error) {
	return 0, errors.New("not_implemented")
}

// Cutover flips ownership of the tenant from the legacy gateway to the
// partitioned gateway.
func (b *Bridge) Cutover(tenant string, epoch int64) (mailbox.CutoverInfo, error) {
	return mailbox.CutoverInfo{}, errors.New("not_implemented")
}

// Rollback returns a migrated tenant to the legacy gateway.
func (b *Bridge) Rollback(tenant string, epoch int64) error {
	return errors.New("not_implemented")
}
