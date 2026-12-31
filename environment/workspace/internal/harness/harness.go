// Package harness provides the scenario runner and process helpers used by
// the hidden grading scenarios. It deliberately avoids the testing package so
// the grader is a normal command with deterministic exit codes.
package harness

import (
	"bytes"
	"fmt"
	"os/exec"
	"path/filepath"
	"sync"
)

// FailAbort is the sentinel panic raised by Fatalf. The grader recognises it
// and does not report it as an unexpected panic.
type FailAbort struct{}

// T is the minimal test handle handed to scenarios.
type T struct {
	mu     sync.Mutex
	failed bool
	msgs   []string
}

func (t *T) Helper() {}

func (t *T) Fail(msg string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.failed = true
	t.msgs = append(t.msgs, msg)
}

func (t *T) Fatalf(format string, a ...any) {
	t.Fail(fmt.Sprintf(format, a...))
	panic(FailAbort{})
}

func (t *T) Errorf(format string, a ...any) {
	t.Fail(fmt.Sprintf(format, a...))
}

func (t *T) Failed() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.failed
}

func (t *T) Failure() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := ""
	for _, m := range t.msgs {
		if out != "" {
			out += "\n"
		}
		out += m
	}
	return out
}

var (
	binPath string
)

func SetBin(p string) { binPath = p }

// BuildGateway builds the module's gateway command into dir and returns the
// binary path.
func BuildGateway(moduleDir, dir string) (string, error) {
	out := filepath.Join(dir, "gateway-bin")
	cmd := exec.Command("go", "build", "-o", out, "./cmd/gateway")
	cmd.Dir = moduleDir
	var buf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &buf, &buf
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("go build ./cmd/gateway: %v: %s", err, buf.String())
	}
	return out, nil
}
