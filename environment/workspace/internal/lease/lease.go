// Package lease is the gateway shard lease table skeleton.
package lease

import "errors"

var ErrNotOwner = errors.New("not lease owner")
