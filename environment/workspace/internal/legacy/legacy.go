// Package legacy implements the old gateway's append-only tenant log.
package legacy

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
)

type Record struct {
	ID     string `json:"id"`
	Room   string `json:"room"`
	Sender string `json:"sender"`
	Text   string `json:"text"`
	TS     int64  `json:"ts"`
}

type Logger struct {
	dir string
	mu  sync.Mutex
}

func Open(dir string) (*Logger, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	return &Logger{dir: dir}, nil
}

func (l *Logger) Path(tenant string) string { return filepath.Join(l.dir, tenant+".jsonl") }

func (l *Logger) Append(tenant string, r Record) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	f, err := os.OpenFile(l.Path(tenant), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_, err = f.Write(append(b, '\n'))
	return err
}

func (l *Logger) Read(tenant string) ([]Record, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	raw, err := os.ReadFile(l.Path(tenant))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []Record
	start := 0
	for i := 0; i < len(raw); i++ {
		if raw[i] == '\n' {
			var r Record
			if json.Unmarshal(raw[start:i], &r) == nil && r.ID != "" {
				out = append(out, r)
			}
			start = i + 1
		}
	}
	return out, nil
}
