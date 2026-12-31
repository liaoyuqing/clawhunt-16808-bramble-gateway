// Package gateway is the gateway process for the Bramble messaging stack.
//
// One binary serves both roles: mode "old" is the legacy single writer that
// appends to a per-tenant legacy log; mode "new" is the partitioned gateway
// that writes to the shared mailbox store and obeys the lease epoch fence.
// Every state transition is exposed as a JSON op on POST /op so scenarios can
// deterministically drive both gateways.
package gateway

import (
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"bramble-gateway/internal/bridge"
	"bramble-gateway/internal/legacy"
	"bramble-gateway/internal/lease"
	"bramble-gateway/internal/mailbox"
	"bramble-gateway/internal/store"
)

type Config struct {
	Name       string
	DataDir    string
	LeaseDir   string
	BridgeDir  string
	LegacyDir  string
	LeaseTTL   time.Duration
	Mode       string
	BridgeDown bool
	WriteDelayMS int
	FrameLog     string
}

type gwServer struct {
	cfg    Config
	leases *lease.Store
	st     *store.Store
	br     *bridge.Bridge
	lg     *legacy.Logger
	srv    *Server

	mu       sync.Mutex
	cutovers map[string]int64

	Appended    atomic.Int64
	Deduped     atomic.Int64
	Fenced      atomic.Int64
	BridgeCalls atomic.Int64
	CutoversRun atomic.Int64
}

type Op struct {
	Op          string `json:"op"`
	Tenant      string `json:"tenant,omitempty"`
	Epoch       int64  `json:"epoch,omitempty"`
	ClientMsgID string `json:"client_msg_id,omitempty"`
	MsgID       string `json:"msg_id,omitempty"`
	Room        string `json:"room,omitempty"`
	Sender      string `json:"sender,omitempty"`
	Text        string `json:"text,omitempty"`
	After       string `json:"after,omitempty"`
	Limit       int    `json:"limit,omitempty"`
	Force       int    `json:"force,omitempty"`
	Owner       string `json:"owner,omitempty"`
}

type Result struct {
	Op       string              `json:"op"`
	OK       bool                `json:"ok"`
	Code     string              `json:"code,omitempty"`
	Error    string              `json:"error,omitempty"`
	Owner    string              `json:"owner,omitempty"`
	Epoch    int64               `json:"epoch,omitempty"`
	Seq      int64               `json:"seq,omitempty"`
	Deduped  bool                `json:"deduped,omitempty"`
	Cursor   string              `json:"cursor,omitempty"`
	HasMore  bool                `json:"has_more,omitempty"`
	Messages []mailbox.Record    `json:"messages,omitempty"`
	Mark     int64               `json:"mark,omitempty"`
	Copied   int                 `json:"copied,omitempty"`
	Cutover  *mailbox.CutoverInfo `json:"cutover,omitempty"`
	Forced   bool                `json:"forced,omitempty"`
	Appended int64               `json:"appended,omitempty"`
	DedupedN int64               `json:"deduped_n,omitempty"`
	FencedN  int64               `json:"fenced_n,omitempty"`
	ID       string              `json:"id,omitempty"`
	BridgeN  int64               `json:"bridge_n,omitempty"`
	CutoverN int64               `json:"cutover_n,omitempty"`
}

type Server struct {
	cfg Config
	s   *gwServer
	readyAddr string
	srv *http.Server

	fl      *frameLog
	wsMu    sync.Mutex
	wsConns map[*wsConn]struct{}
	wsSeq   atomic.Int64
	events  *eventPublisher
}

// New opens the gateway's state. Reference implementation.
func New(cfg Config) (*Server, error) {
	if cfg.Name == "" {
		cfg.Name = "gw"
	}
	if cfg.LeaseTTL <= 0 {
		cfg.LeaseTTL = 3 * time.Second
	}
	if cfg.Mode == "" {
		cfg.Mode = "new"
	}
	var ls *lease.Store
	var err error
	if strings.EqualFold(os.Getenv("BRAMBLE_LEASE_BACKEND"), "redis") {
		ls, err = lease.OpenRedis(os.Getenv("BRAMBLE_REDIS_ADDR"), cfg.LeaseDir)
	} else {
		ls, err = lease.Open(cfg.LeaseDir)
	}
	if err != nil {
		return nil, err
	}
	var st *store.Store
	if strings.EqualFold(os.Getenv("BRAMBLE_STORE_BACKEND"), "postgres") {
		st, err = store.OpenPostgres(os.Getenv("BRAMBLE_PG_DSN"), cfg.DataDir)
	} else {
		st, err = store.Open(cfg.DataDir, true)
	}
	if err != nil {
		return nil, err
	}
	if cfg.WriteDelayMS > 0 {
		st.SetWriteDelay(time.Duration(cfg.WriteDelayMS) * time.Millisecond)
	}
	var events *eventPublisher
	if strings.EqualFold(os.Getenv("BRAMBLE_EVENTS"), "nats") {
		events, err = openEvents(os.Getenv("BRAMBLE_NATS_URL"), os.Getenv("BRAMBLE_NATS_STREAM"))
		if err != nil {
			return nil, err
		}
		// Publish after commit; a publish failure is logged and does not undo
		// the durable record (the stream can be replayed from the mailbox id).
		st.SetOnAppend(func(tenant string, rec mailbox.Record) {
			if perr := events.publish(tenant, rec); perr != nil {
				log.Printf("events: publish tenant=%s seq=%d: %v", tenant, rec.Seq, perr)
			}
		})
	}
	br := bridge.New(st, cfg.BridgeDir)
	lg, err := legacy.Open(cfg.LegacyDir)
	if err != nil {
		return nil, err
	}
	fl, err := openFrameLog(cfg.FrameLog)
	if err != nil {
		return nil, err
	}
	s := &gwServer{cfg: cfg, leases: ls, st: st, br: br, lg: lg, cutovers: map[string]int64{}}
	srv := &Server{cfg: cfg, s: s, fl: fl, wsConns: map[*wsConn]struct{}{}, events: events}
	s.srv = srv
	return srv, nil
}

func (g *gwServer) lgFind(tenant, clientMsgID string) (int64, bool) {
	recs, err := g.lg.Read(tenant)
	if err != nil {
		return 0, false
	}
	for _, r := range recs {
		if r.ID == "old:"+tenant+":"+clientMsgID {
			return int64(len(recs)), true
		}
	}
	return 0, false
}

func (srv *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"ok": true, "name": srv.cfg.Name})
	})
	mux.HandleFunc("/op", srv.s.handleOp)
	mux.HandleFunc("/metrics", srv.s.handleMetrics)
	mux.HandleFunc("/ws", srv.handleWS)
	return mux
}

func (srv *Server) Run(addr string, ready func(addr string)) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	srv.readyAddr = ln.Addr().String()
	if ready != nil {
		ready(ln.Addr().String())
	}
	srv.srv = &http.Server{Handler: srv.Handler()}
	return srv.srv.Serve(ln)
}

// Shutdown stops the HTTP server.
func (srv *Server) Shutdown() {
	if srv.srv != nil {
		_ = srv.srv.Close()
	}
}

// liveOwner reports which gateway currently holds the tenant lease. Lease
// ownership lives in the shared lease table; a gateway that lost it must
// refuse writes even if its local view of the mode flag is stale.
func (g *gwServer) liveOwner(tenant string) (string, int64, bool) {
	l, ok := g.leases.Get(tenant)
	if !ok {
		return "", 0, false
	}
	return l.Owner, l.Epoch, true
}

// reconcileMode re-reads the lease table and mirrors it into the process mode
// so that a gateway handed a tenant by the controller accepts writes for it.
func (g *gwServer) reconcileMode(tenant string) string {
	owner, epoch, ok := g.liveOwner(tenant)
	if !ok {
		return g.cfg.Mode
	}
	if owner == g.cfg.Name && epoch > 1 && g.cfg.Mode == "old" {
		g.cfg.Mode = "new"
	}
	return g.cfg.Mode
}

func (g *gwServer) writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("content-type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (g *gwServer) handleMetrics(w http.ResponseWriter, r *http.Request) {
	g.writeJSON(w, 200, Result{
		Op: "metrics", OK: true,
		Appended: g.Appended.Load(),
		DedupedN: g.Deduped.Load(),
		FencedN:  g.Fenced.Load(),
		BridgeN:  g.BridgeCalls.Load(),
		CutoverN: g.CutoversRun.Load(),
	})
}

func (g *gwServer) handleOp(w http.ResponseWriter, r *http.Request) {
	var op Op
	if err := json.NewDecoder(r.Body).Decode(&op); err != nil {
		g.writeJSON(w, 200, Result{Op: op.Op, OK: false, Code: "bad_request", Error: err.Error()})
		return
	}
	g.writeJSON(w, 200, g.Dispatch(op))
}

func (g *gwServer) Dispatch(op Op) Result {
	res := Result{Op: op.Op, OK: true}
	switch op.Op {
	case "ping":
		return res
	case "stats":
		res.Appended = g.Appended.Load()
		res.DedupedN = g.Deduped.Load()
		res.FencedN = g.Fenced.Load()
		res.BridgeN = g.BridgeCalls.Load()
		return res
	case "lease.acquire":
		if g.cfg.Mode == "new" {
			if l, exists := g.leases.Get(op.Tenant); exists && l.Owner != g.cfg.Name && l.ExpiresAtMS > g.leases.Now().UnixMilli() {
				return Result{Op: op.Op, OK: false, Code: "not_owner"}
			}
		}
		l, ok, err := g.leases.Acquire(op.Tenant, g.cfg.Name, g.cfg.LeaseTTL)
		if err != nil {
			return Result{Op: op.Op, OK: false, Code: "error", Error: err.Error()}
		}
		if !ok {
			return Result{Op: op.Op, OK: false, Code: "not_owner"}
		}
		res.Owner, res.Epoch = l.Owner, l.Epoch
		return res
	case "lease.renew":
		if g.cfg.Mode == "new" {
			if owner, _, ok := g.liveOwner(op.Tenant); ok && owner != g.cfg.Name {
				return Result{Op: op.Op, OK: false, Code: "not_owner"}
			}
		}
		if g.cfg.Mode == "old" {
			// Legacy gateway keeps renewing blindly with its own epoch.
			l, ok, _ := g.leases.Renew(op.Tenant, g.cfg.Name, op.Epoch, g.cfg.LeaseTTL)
			if !ok {
				return Result{Op: op.Op, OK: false, Code: "not_owner"}
			}
			res.Owner, res.Epoch = l.Owner, l.Epoch
			return res
		}
		l, ok, _ := g.leases.Renew(op.Tenant, g.cfg.Name, op.Epoch, g.cfg.LeaseTTL)
		if !ok {
			return Result{Op: op.Op, OK: false, Code: "not_owner"}
		}
		res.Owner, res.Epoch = l.Owner, l.Epoch
		return res
	case "lease.get":
		l, ok := g.leases.Get(op.Tenant)
		res.OK = true
		if !ok {
			res.Code = "none"
			return res
		}
		res.Owner, res.Epoch = l.Owner, l.Epoch
		return res
	case "lease.assign":
		if op.Epoch <= 0 || op.Owner == "" {
			return Result{Op: op.Op, OK: false, Code: "bad_request", Error: "epoch and owner required"}
		}
		l, err := g.leases.ForceAcquire(op.Tenant, op.Owner, op.Epoch, g.cfg.LeaseTTL)
		if err != nil {
			return Result{Op: op.Op, OK: false, Code: "error", Error: err.Error()}
		}
		res.Owner, res.Epoch, res.Forced = l.Owner, l.Epoch, true
		return res
	case "lease.force":
		if op.Epoch <= 0 {
			return Result{Op: op.Op, OK: false, Code: "bad_request", Error: "epoch required"}
		}
		l, err := g.leases.ForceAcquire(op.Tenant, g.cfg.Name, op.Epoch, g.cfg.LeaseTTL)
		if err != nil {
			return Result{Op: op.Op, OK: false, Code: "error", Error: err.Error()}
		}
		res.Owner, res.Epoch, res.Forced = l.Owner, l.Epoch, true
		return res
	case "mail.append":
		if g.cfg.Mode == "old" {
			if l, ok := g.leases.Get(op.Tenant); ok && l.Epoch > 1 && l.Owner != g.cfg.Name {
				g.Fenced.Add(1)
				return Result{Op: op.Op, OK: false, Code: "fenced", Error: "tenant moved to a newer owner"}
			}
			if rec, dup := g.lgFind(op.Tenant, op.ClientMsgID); dup {
				res.Seq, res.Deduped, res.ID = rec, true, "old:"+op.Tenant+":"+op.ClientMsgID
				return res
			}
			err := g.lg.Append(op.Tenant, legacy.Record{
				ID: "old:" + op.Tenant + ":" + op.ClientMsgID, Room: op.Room, Sender: op.Sender, Text: op.Text, TS: time.Now().UnixMilli(),
			})
			if err != nil {
				return Result{Op: op.Op, OK: false, Code: "error", Error: err.Error()}
			}
			g.Appended.Add(1)
			return res
		}
		if op.Epoch < g.st.CurrentEpoch(op.Tenant) {
			g.Fenced.Add(1)
			return Result{Op: op.Op, OK: false, Code: "fenced", Error: "epoch below committed cutover"}
		}
		if !g.leases.Check(op.Tenant, g.cfg.Name, op.Epoch) {
			return Result{Op: op.Op, OK: false, Code: "not_owner"}
		}
		key := "c:" + op.Tenant + ":" + op.ClientMsgID
		rec, deduped, err := g.st.Append(op.Tenant, key, op.Room, op.Sender, op.Text, time.Now().UnixMilli(), op.Epoch)
		if err != nil {
			if errors.Is(err, store.ErrFenced) {
				g.Fenced.Add(1)
				return Result{Op: op.Op, OK: false, Code: "fenced", Error: err.Error()}
			}
			return Result{Op: op.Op, OK: false, Code: "error", Error: err.Error()}
		}
		if deduped {
			g.Deduped.Add(1)
		} else {
			g.Appended.Add(1)
		}
		res.Seq, res.Deduped, res.ID = rec.Seq, deduped, rec.ID
		return res
	case "mail.snapshot":
		msgs, cursor, err := g.st.Snapshot(op.Tenant)
		if err != nil {
			return Result{Op: op.Op, OK: false, Code: "error", Error: err.Error()}
		}
		res.Messages, res.Cursor = msgs, cursor
		return res
	case "mail.sync":
		if g.cfg.Mode == "old" {
			recs, err := g.lg.Read(op.Tenant)
			if err != nil {
				return Result{Op: op.Op, OK: false, Code: "error", Error: err.Error()}
			}
			limit := op.Limit
			if limit <= 0 {
				limit = 100
			}
			var page []mailbox.Record
			for _, r := range recs {
				page = append(page, mailbox.Record{Kind: mailbox.RecMessage, ID: "legacy:" + r.ID, Room: r.Room, Sender: r.Sender, Text: r.Text, TS: r.TS})
				if len(page) >= limit {
					break
				}
			}
			res.Messages = page
			return res
		}
		page, cursor, hasMore, err := g.st.Sync(op.Tenant, op.After, op.Limit)
		if err != nil {
			code := "error"
			if errors.Is(err, store.ErrBadCursor) {
				code = "bad_cursor"
			}
			return Result{Op: op.Op, OK: false, Code: code, Error: err.Error()}
		}
		res.Messages, res.Cursor, res.HasMore = page, cursor, hasMore
		return res
	case "mail.append_legacy":
		err := g.lg.Append(op.Tenant, legacy.Record{ID: op.MsgID, Room: op.Room, Sender: op.Sender, Text: op.Text, TS: time.Now().UnixMilli()})
		if err != nil {
			return Result{Op: op.Op, OK: false, Code: "error", Error: err.Error()}
		}
		g.Appended.Add(1)
		return res
	case "bridge.start":
		if g.cfg.BridgeDown {
			return Result{Op: op.Op, OK: false, Code: "bridge_down"}
		}
		g.BridgeCalls.Add(1)
		n, err := g.br.Start(op.Tenant, op.Epoch)
		if err != nil {
			return Result{Op: op.Op, OK: false, Code: "error", Error: err.Error()}
		}
		res.Copied = n
		return res
	case "cutover":
		return g.cutover(op)
	case "rollback":
		return g.rollback(op)
	}
	return Result{Op: op.Op, OK: false, Code: "unknown_op"}
}

func (g *gwServer) cutover(op Op) Result {
	if op.Epoch <= 0 {
		return Result{Op: op.Op, OK: false, Code: "bad_request", Error: "epoch required"}
	}
	g.mu.Lock()
	if done, ok := g.cutovers[op.Tenant]; ok && done == op.Epoch && op.Force == 0 {
		g.mu.Unlock()
		l, _ := g.leases.Get(op.Tenant)
		mark := l.Epoch
		if st, err := readCutoverMark(filepath.Join(g.cfg.DataDir, op.Tenant, "epoch.json")); err == nil {
			mark = st.Mark
		}
		return Result{Op: op.Op, OK: true, Owner: l.Owner, Epoch: l.Epoch, Mark: mark}
	}
	g.mu.Unlock()

	if g.cfg.BridgeDown {
		return Result{Op: op.Op, OK: false, Code: "bridge_down"}
	}
	g.BridgeCalls.Add(1)
	if op.Epoch <= g.st.CurrentEpoch(op.Tenant) {
		return Result{Op: op.Op, OK: false, Code: "stale_epoch", Error: "cutover epoch must increase"}
	}
	// The controller takes the lease at the new epoch, which fences the old
	// owner immediately.
	owner := op.Owner
	if owner == "" {
		owner = g.cfg.Name
	}
	if _, err := g.leases.ForceAcquire(op.Tenant, owner, op.Epoch, g.cfg.LeaseTTL); err != nil {
		return Result{Op: op.Op, OK: false, Code: "error", Error: err.Error()}
	}
	info, err := g.br.Cutover(op.Tenant, op.Epoch)
	if err != nil {
		return Result{Op: op.Op, OK: false, Code: "error", Error: err.Error()}
	}
	g.mu.Lock()
	g.cutovers[op.Tenant] = op.Epoch
	g.mu.Unlock()
	g.CutoversRun.Add(1)
	res := Result{Op: op.Op, OK: true, Owner: owner, Epoch: info.Epoch, Mark: info.Mark}
	res.Cutover = &info
	return res
}

type cutoverMarkFile struct {
	Mark int64 `json:"mark"`
}

func readCutoverMark(path string) (cutoverMarkFile, error) {
	var out cutoverMarkFile
	raw, err := os.ReadFile(path)
	if err != nil {
		return out, err
	}
	err = json.Unmarshal(raw, &out)
	return out, err
}

func (g *gwServer) rollback(op Op) Result {
	if op.Epoch <= 0 {
		return Result{Op: op.Op, OK: false, Code: "bad_request", Error: "epoch required"}
	}
	if op.Epoch <= g.st.CurrentEpoch(op.Tenant) {
		return Result{Op: op.Op, OK: false, Code: "stale_epoch", Error: "rollback epoch must increase"}
	}
	if err := g.br.Rollback(op.Tenant, op.Epoch); err != nil {
		return Result{Op: op.Op, OK: false, Code: "error", Error: err.Error()}
	}
	owner := op.Owner
	if owner == "" {
		owner = g.cfg.Name + "#legacy"
	}
	l, _ := g.leases.ForceAcquire(op.Tenant, owner, op.Epoch, g.cfg.LeaseTTL)
	g.mu.Lock()
	delete(g.cutovers, op.Tenant)
	g.mu.Unlock()
	res := Result{Op: op.Op, OK: true, Owner: l.Owner, Epoch: l.Epoch}
	return res
}

var _ = log.Printf
var _ = os.Getenv
