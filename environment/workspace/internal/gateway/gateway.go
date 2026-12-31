// Package gateway is the gateway process skeleton handed to candidates.
//
// The binary serves mode "old" (legacy single writer) and mode "new" (the
// partitioned gateway to build). The legacy smoke path works out of the box;
// every migration op answers not_implemented until the candidate implements it.
package gateway

import (
	"encoding/json"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"bramble-gateway/internal/legacy"
	"bramble-gateway/internal/mailbox"
	"bramble-gateway/internal/store"
)

type Config struct {
	Name         string
	DataDir      string
	LeaseDir     string
	BridgeDir    string
	LegacyDir    string
	LeaseTTL     time.Duration
	Mode         string
	BridgeDown   bool
	WriteDelayMS int
	FrameLog     string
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
	Op       string               `json:"op"`
	OK       bool                 `json:"ok"`
	Code     string               `json:"code,omitempty"`
	Error    string               `json:"error,omitempty"`
	Owner    string               `json:"owner,omitempty"`
	Epoch    int64                `json:"epoch,omitempty"`
	Seq      int64                `json:"seq,omitempty"`
	Deduped  bool                 `json:"deduped,omitempty"`
	Cursor   string               `json:"cursor,omitempty"`
	HasMore  bool                 `json:"has_more,omitempty"`
	Messages []mailbox.Record     `json:"messages,omitempty"`
	Mark     int64                `json:"mark,omitempty"`
	Copied   int                  `json:"copied,omitempty"`
	Cutover  *mailbox.CutoverInfo `json:"cutover,omitempty"`
	Forced   bool                 `json:"forced,omitempty"`
}

type Server struct {
	cfg Config
	st  *store.Store
	lg  *legacy.Logger
	srv *http.Server
	fl  *frameLog

	wsMu    sync.Mutex
	wsConns map[*wsConn]struct{}
	wsSeq   atomic.Int64
}

func New(cfg Config) (*Server, error) {
	st, err := store.Open(cfg.DataDir, false)
	if err != nil {
		return nil, err
	}
	lg, err := legacy.Open(cfg.LegacyDir)
	if err != nil {
		return nil, err
	}
	fl, err := openFrameLog(cfg.FrameLog)
	if err != nil {
		return nil, err
	}
	return &Server{cfg: cfg, st: st, lg: lg, fl: fl, wsConns: map[*wsConn]struct{}{}}, nil
}

func (srv *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"ok": true, "name": srv.cfg.Name})
	})
	mux.HandleFunc("/op", func(w http.ResponseWriter, r *http.Request) {
		var op Op
		_ = json.NewDecoder(r.Body).Decode(&op)
		w.Header().Set("content-type", "application/json")
		json.NewEncoder(w).Encode(srv.Dispatch(op))
	})
	mux.HandleFunc("/ws", srv.handleWS)
	return mux
}

// Run serves the gateway on addr until Shutdown is called.
func (srv *Server) Run(addr string, ready func(addr string)) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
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

// Dispatch handles ops. Only the legacy smoke path is implemented here.
func (srv *Server) Dispatch(op Op) Result {
	switch op.Op {
	case "ping":
		return Result{Op: op.Op, OK: true}
	case "mail.append":
		if srv.cfg.Mode == "old" {
			err := srv.lg.Append(op.Tenant, legacy.Record{
				ID: "old:" + op.Tenant + ":" + op.ClientMsgID, Room: op.Room, Sender: op.Sender, Text: op.Text, TS: 0,
			})
			if err != nil {
				return Result{Op: op.Op, OK: false, Code: "error", Error: err.Error()}
			}
			return Result{Op: op.Op, OK: true}
		}
	case "mail.sync":
		if srv.cfg.Mode == "old" {
			recs, err := srv.lg.Read(op.Tenant)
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
			return Result{Op: op.Op, OK: true, Messages: page}
		}
	}
	return Result{Op: op.Op, OK: false, Code: "not_implemented"}
}
