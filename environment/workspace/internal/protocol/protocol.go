package protocol

import (
	"errors"
	"strconv"
	"strings"
)

const (
	OpHello      = "hello"
	OpWelcome    = "welcome"
	OpPing       = "ping"
	OpPong       = "pong"
	OpSend       = "send"
	OpAck        = "ack"
	OpMessage    = "message"
	OpSync       = "sync"
	OpSyncResult = "sync.result"
	OpError      = "error"
)

const (
	CodeBadRequest     = "bad_request"
	CodeBadCursor      = "bad_cursor"
	CodeFenced         = "fenced"
	CodeWrongPartition = "wrong_partition"
	CodeNotCutover     = "not_cutover"
	CodeNotImplemented = "not_implemented"
	CodeInternal       = "internal"
)

type Message struct {
	Seq         int64  `json:"seq"`
	ClientMsgID string `json:"client_msg_id"`
	Room        string `json:"room"`
	Sender      string `json:"sender"`
	Text        string `json:"text"`
	TS          int64  `json:"ts"`
}

type Frame struct {
	Op          string    `json:"op"`
	ReqID       string    `json:"req_id,omitempty"`
	ConnID      string    `json:"conn_id,omitempty"`
	Tenant      string    `json:"tenant,omitempty"`
	User        string    `json:"user,omitempty"`
	Room        string    `json:"room,omitempty"`
	Epoch       int64     `json:"epoch,omitempty"`
	ClientMsgID string    `json:"client_msg_id,omitempty"`
	Text        string    `json:"text,omitempty"`
	Seq         int64     `json:"seq,omitempty"`
	Cursor      string    `json:"cursor,omitempty"`
	After       string    `json:"after,omitempty"`
	Limit       int       `json:"limit,omitempty"`
	HasMore     bool      `json:"has_more,omitempty"`
	Messages    []Message `json:"messages,omitempty"`
	Code        string    `json:"code,omitempty"`
	Error       string    `json:"error,omitempty"`
	ServerTS    int64     `json:"server_ts,omitempty"`
}

const CursorPrefix = "c1."

var ErrBadCursor = errors.New("bad cursor")

// EncodeCursor turns an acknowledged prefix length into an opaque cursor token.
func EncodeCursor(n int64) string {
	if n <= 0 {
		return ""
	}
	return CursorPrefix + strconv.FormatInt(n, 10)
}

func DecodeCursor(s string) (int64, error) {
	if s == "" {
		return 0, nil
	}
	if !strings.HasPrefix(s, CursorPrefix) {
		return 0, ErrBadCursor
	}
	v, err := strconv.ParseInt(strings.TrimPrefix(s, CursorPrefix), 10, 64)
	if err != nil || v < 0 {
		return 0, ErrBadCursor
	}
	return v, nil
}

func ErrorFrame(code, msg string) Frame {
	return Frame{Op: OpError, Code: code, Error: msg}
}
