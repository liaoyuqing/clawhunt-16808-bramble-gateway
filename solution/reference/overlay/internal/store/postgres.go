// PostgreSQL backend of the mailbox engine.
//
// One table holds every record keyed by (ns, tenant, seq); the namespace is a
// hash of -data-dir so independent runs that share a server stay isolated.
// Per tenant a row lock on the mailbox_state row serialises writers, the seq
// comes from a counter inside that row (no gaps, no duplicates), the unique
// index on (ns, tenant, id) makes dedupe a constraint rather than a check,
// and the cutover barrier is the state row lock: a cutover takes it, waits for
// the row count to reach the allocated sequence and writes the committed
// epoch in the same transaction.
package store

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"path/filepath"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"bramble-gateway/internal/mailbox"
)

const pgSchema = `
CREATE TABLE IF NOT EXISTS bramble_mailbox_state (
  ns TEXT NOT NULL,
  tenant TEXT NOT NULL,
  next_seq BIGINT NOT NULL DEFAULT 0,
  epoch BIGINT NOT NULL DEFAULT 0,
  cutover_epoch BIGINT NOT NULL DEFAULT 0,
  barrier_epoch BIGINT NOT NULL DEFAULT 0,
  cutover_at TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (ns, tenant)
);
CREATE TABLE IF NOT EXISTS bramble_mailbox (
  ns TEXT NOT NULL,
  tenant TEXT NOT NULL,
  seq BIGINT NOT NULL,
  id TEXT NOT NULL,
  room TEXT NOT NULL DEFAULT '',
  sender TEXT NOT NULL DEFAULT '',
  text TEXT NOT NULL DEFAULT '',
  ts BIGINT NOT NULL DEFAULT 0,
  PRIMARY KEY (ns, tenant, seq),
  UNIQUE (ns, tenant, id)
);
`

// OpenPostgres opens the mailbox in PostgreSQL. Required creates the schema and
// is used by the integration check to prepare a fresh database.
func OpenPostgres(dsn, dir string) (*Store, error) {
	if dsn == "" {
		return nil, errors.New("store: postgres dsn is empty")
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		return nil, err
	}
	if err := pool.Ping(context.Background()); err != nil {
		pool.Close()
		return nil, err
	}
	if _, err := pool.Exec(context.Background(), pgSchema); err != nil {
		pool.Close()
		return nil, err
	}
	abs, aerr := filepath.Abs(dir)
	if aerr != nil {
		abs = dir
	}
	sum := sha1.Sum([]byte(filepath.Clean(abs)))
	return &Store{dir: dir, ref: true, pg: pool, ns: hex.EncodeToString(sum[:])[:12], tenants: map[string]*tenant{}}, nil
}

type pgState struct {
	tenant       string
	nextSeq      int64
	epoch        int64
	cutoverEpoch int64
	barrierEpoch int64
	at           string
}

func (s *Store) pgEnsureTenant(ctx context.Context, tx pgx.Tx, tenant string) (pgState, error) {
	if _, err := tx.Exec(ctx, `INSERT INTO bramble_mailbox_state (ns, tenant) VALUES ($1, $2) ON CONFLICT DO NOTHING`, s.ns, tenant); err != nil {
		return pgState{}, err
	}
	var st pgState
	err := tx.QueryRow(ctx, `SELECT tenant, next_seq, epoch, cutover_epoch, barrier_epoch, cutover_at FROM bramble_mailbox_state WHERE ns=$1 AND tenant=$2 FOR UPDATE`, s.ns, tenant).
		Scan(&st.tenant, &st.nextSeq, &st.epoch, &st.cutoverEpoch, &st.barrierEpoch, &st.at)
	return st, err
}

func (s *Store) pgCurrentEpoch(name string) int64 {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tx, err := s.pg.Begin(ctx)
	if err != nil {
		return 0
	}
	defer tx.Rollback(ctx)
	st, err := s.pgEnsureTenant(ctx, tx, name)
	if err != nil {
		return 0
	}
	_ = tx.Commit(ctx)
	return st.epoch
}

func (s *Store) pgAppend(tenantName, key, room, sender, text string, ts int64, epoch int64) (Record, bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	tx, err := s.pg.Begin(ctx)
	if err != nil {
		return Record{}, false, err
	}
	defer tx.Rollback(ctx)
	st, err := s.pgEnsureTenant(ctx, tx, tenantName)
	if err != nil {
		return Record{}, false, err
	}
	if (st.cutoverEpoch > 0 && epoch < st.cutoverEpoch) || (st.barrierEpoch > 0 && epoch < st.barrierEpoch) {
		return Record{}, false, ErrFenced
	}
	var existing Record
	err = tx.QueryRow(ctx, `SELECT seq, id, room, sender, text, ts FROM bramble_mailbox WHERE ns=$1 AND tenant=$2 AND id=$3`, s.ns, tenantName, key).
		Scan(&existing.Seq, &existing.ID, &existing.Room, &existing.Sender, &existing.Text, &existing.TS)
	if err == nil {
		existing.Kind = mailbox.RecMessage
		if cerr := tx.Commit(ctx); cerr != nil {
			return Record{}, false, cerr
		}
		return existing, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return Record{}, false, err
	}
	if s.writeDelay > 0 {
		// Keep the state row lock while sleeping: the delayed write is a real
		// in-flight transaction, exactly like the file store's reserved seq.
		time.Sleep(s.writeDelay)
	}
	next := st.nextSeq + 1
	if _, err := tx.Exec(ctx, `UPDATE bramble_mailbox_state SET next_seq=$3 WHERE ns=$1 AND tenant=$2`, s.ns, tenantName, next); err != nil {
		return Record{}, false, err
	}
	rec := Record{Kind: mailbox.RecMessage, Seq: next, ID: key, Room: room, Sender: sender, Text: text, TS: ts}
	if _, err := tx.Exec(ctx, `INSERT INTO bramble_mailbox (ns, tenant, seq, id, room, sender, text, ts) VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
		s.ns, tenantName, rec.Seq, rec.ID, rec.Room, rec.Sender, rec.Text, rec.TS); err != nil {
		return Record{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Record{}, false, err
	}
	s.notifyAppend(tenantName, rec)
	return rec, false, nil
}

func (s *Store) pgSnapshot(tenantName string) ([]Record, string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	rows, err := s.pg.Query(ctx, `SELECT seq, id, room, sender, text, ts FROM bramble_mailbox WHERE ns=$1 AND tenant=$2 ORDER BY seq`, s.ns, tenantName)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	out := make([]Record, 0)
	var want int64 = 1
	for rows.Next() {
		var r Record
		if err := rows.Scan(&r.Seq, &r.ID, &r.Room, &r.Sender, &r.Text, &r.TS); err != nil {
			return nil, "", err
		}
		if r.Seq != want {
			break
		}
		r.Kind = mailbox.RecMessage
		out = append(out, r)
		want++
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	return out, EncodeCursor(int64(len(out))), nil
}

func (s *Store) pgSync(tenantName, after string, limit int) ([]Record, string, bool, error) {
	afterN, err := DecodeCursor(after)
	if err != nil {
		return nil, "", false, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var nextSeq int64
	err = s.pg.QueryRow(ctx, `SELECT COALESCE((SELECT next_seq FROM bramble_mailbox_state WHERE ns=$1 AND tenant=$2), 0)`, s.ns, tenantName).Scan(&nextSeq)
	if err != nil {
		return nil, "", false, err
	}
	if afterN > nextSeq {
		return nil, "", false, ErrBadCursor
	}
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.pg.Query(ctx, `SELECT seq, id, room, sender, text, ts FROM bramble_mailbox WHERE ns=$1 AND tenant=$2 AND seq>$3 ORDER BY seq LIMIT $4`,
		s.ns, tenantName, afterN, limit+1)
	if err != nil {
		return nil, "", false, err
	}
	defer rows.Close()
	out := make([]Record, 0, limit)
	for rows.Next() {
		var r Record
		if err := rows.Scan(&r.Seq, &r.ID, &r.Room, &r.Sender, &r.Text, &r.TS); err != nil {
			return nil, "", false, err
		}
		r.Kind = mailbox.RecMessage
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, "", false, err
	}
	hasMore := len(out) > limit
	if hasMore {
		out = out[:limit]
	}
	end := afterN + int64(len(out))
	return out, EncodeCursor(end), hasMore, nil
}

func (s *Store) pgCommitCutover(tenantName string, epoch int64) (mailbox.CutoverInfo, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	tx, err := s.pg.Begin(ctx)
	if err != nil {
		return mailbox.CutoverInfo{}, err
	}
	defer tx.Rollback(ctx)
	st, err := s.pgEnsureTenant(ctx, tx, tenantName)
	if err != nil {
		return mailbox.CutoverInfo{}, err
	}
	if epoch <= st.epoch {
		return mailbox.CutoverInfo{}, errors.New("cutover epoch must increase")
	}
	// The state row is locked: every append transaction that already took it
	// commits before this one proceeds, so the visible row count reaches the
	// allocated sequence before the epoch barrier is published.
	var visible int64
	if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM bramble_mailbox WHERE ns=$1 AND tenant=$2`, s.ns, tenantName).Scan(&visible); err != nil {
		return mailbox.CutoverInfo{}, err
	}
	if visible != st.nextSeq {
		return mailbox.CutoverInfo{}, errors.New("cutover barrier: allocated sequence is not fully visible")
	}
	at := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := tx.Exec(ctx, `UPDATE bramble_mailbox_state SET epoch=$3, cutover_epoch=$3, barrier_epoch=0, cutover_at=$4 WHERE ns=$1 AND tenant=$2`, s.ns, tenantName, epoch, at); err != nil {
		return mailbox.CutoverInfo{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return mailbox.CutoverInfo{}, err
	}
	return mailbox.CutoverInfo{Tenant: tenantName, Epoch: epoch, Mark: st.nextSeq, At: at}, nil
}