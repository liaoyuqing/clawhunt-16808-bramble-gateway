// Package backends pins the third-party modules that are vendored for the
// optional WebSocket channel and the optional Redis, PostgreSQL and NATS
// backends. Nothing in this file opens a connection; the modules are vendored
// so the reference implementation and the integration checks build offline.
package backends

import (
	_ "github.com/gorilla/websocket"
	_ "github.com/jackc/pgx/v5/pgxpool"
	_ "github.com/nats-io/nats.go"
	_ "github.com/nats-io/nats.go/jetstream"
	_ "github.com/redis/go-redis/v9"
)
