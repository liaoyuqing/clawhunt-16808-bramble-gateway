// WebSocket frame log for the gateway.
package gateway

import (
	"encoding/json"
	"os"
	"sync"
	"time"
)

// frameLog appends every WebSocket frame exchanged by this gateway as one JSON
// object per line: direction, time, connection and the frame JSON itself.
type frameLog struct {
	mu sync.Mutex
	f  *os.File
}

type frameEntry struct {
	TS      string          `json:"ts"`
	Dir     string          `json:"dir"`
	Conn    string          `json:"conn"`
	Dropped bool            `json:"dropped,omitempty"`
	Frame   json.RawMessage `json:"frame"`
}

func openFrameLog(path string) (*frameLog, error) {
	if path == "" {
		return nil, nil
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	return &frameLog{f: f}, nil
}

func (l *frameLog) record(dir, conn string, raw []byte, dropped bool) {
	if l == nil {
		return
	}
	frame := json.RawMessage(append([]byte(nil), raw...))
	if !json.Valid(frame) {
		quoted, _ := json.Marshal(string(raw))
		frame = quoted
	}
	entry := frameEntry{TS: time.Now().UTC().Format(time.RFC3339Nano), Dir: dir, Conn: conn, Dropped: dropped, Frame: frame}
	b, err := json.Marshal(entry)
	if err != nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	_, _ = l.f.Write(append(b, '\n'))
}
