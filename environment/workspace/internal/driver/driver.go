// Package driver starts and stops the gateway binary so scenarios can drive
// the real HTTP surface instead of linking the packages.
package driver

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"
)

type Instance struct {
	Name     string
	Mode     string
	Bin      string
	Cmd      *exec.Cmd
	Addr     string
	DataDir  string
	LeaseDir string
	LogDir   string
	Base     string
}

type StartOpts struct {
	Name       string
	Bin        string
	Mode       string
	DataDir    string
	LeaseDir   string
	LogDir     string
	LegacyDir  string
	BridgeDir  string
	LeaseTTL   string
	BridgeDown bool
	WriteDelayMS int
	FrameLog   string
}

func Start(o StartOpts) (*Instance, error) {
	if err := os.MkdirAll(o.LogDir, 0o755); err != nil {
		return nil, err
	}
	addrFile := filepath.Join(o.LogDir, o.Name+".addr")
	os.Remove(addrFile)
	args := []string{
		"-name", o.Name, "-mode", o.Mode,
		"-data-dir", o.DataDir, "-lease-dir", o.LeaseDir,
		"-bridge-dir", o.BridgeDir, "-legacy-dir", o.LegacyDir,
		"-lease-ttl", o.LeaseTTL, "-addr", net.JoinHostPort(net.IPv4(127, 0, 0, 1).String(), "0"),
		"-write-delay-ms", strconv.Itoa(o.WriteDelayMS),
	}
	frameLog := o.FrameLog
	if frameLog == "" {
		if dir, ok := os.LookupEnv("BRAMBLE_FRAMES_DIR"); ok && dir != "" {
			scenario := os.Getenv("BRAMBLE_SCENARIO_ID")
			if scenario == "" {
				scenario = "_default"
			}
			sub := filepath.Join(dir, scenario)
			if err := os.MkdirAll(sub, 0o755); err == nil {
				frameLog = filepath.Join(sub, o.Name+".frames.jsonl")
			}
		}
	}
	if frameLog != "" {
		if err := os.MkdirAll(filepath.Dir(frameLog), 0o755); err == nil {
			// Each scenario run starts a fresh transcript for this instance;
			// the gateway appends every frame it exchanges to the file.
			_ = os.Remove(frameLog)
			args = append(args, "-frame-log", frameLog)
		}
	}
	if o.Mode == "" {
		args[3] = "new"
	}
	cmd := exec.Command(o.Bin, args...)
	cmd.Env = append(os.Environ(), "BRAMBLE_ADDR_FILE="+addrFile)
	logf, err := os.Create(filepath.Join(o.LogDir, o.Name+".log"))
	if err != nil {
		return nil, err
	}
	cmd.Stdout, cmd.Stderr = logf, logf
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	inst := &Instance{Name: o.Name, Mode: o.Mode, Bin: o.Bin, Cmd: cmd, DataDir: o.DataDir, LeaseDir: o.LeaseDir, LogDir: o.LogDir}
	deadline := time.Now().Add(15 * time.Second)
	for {
		if b, err := os.ReadFile(addrFile); err == nil && len(bytes.TrimSpace(b)) > 0 {
			inst.Addr = string(bytes.TrimSpace(b))
			inst.Base = "http://" + inst.Addr
			break
		}
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			return nil, fmt.Errorf("gateway %s did not announce an address; see %s", o.Name, filepath.Join(o.LogDir, o.Name+".log"))
		}
		time.Sleep(25 * time.Millisecond)
	}
	return inst, nil
}

func (in *Instance) Stop() {
	if in == nil || in.Cmd == nil || in.Cmd.Process == nil {
		return
	}
	_ = in.Cmd.Process.Kill()
	_, _ = in.Cmd.Process.Wait()
}

type Op map[string]any

type Result struct {
	Op       string          `json:"op"`
	OK       bool            `json:"ok"`
	Code     string          `json:"code,omitempty"`
	Error    string          `json:"error,omitempty"`
	Owner    string          `json:"owner,omitempty"`
	Epoch    int64           `json:"epoch,omitempty"`
	Seq      int64           `json:"seq,omitempty"`
	Deduped  bool            `json:"deduped,omitempty"`
	Cursor   string          `json:"cursor,omitempty"`
	HasMore  bool            `json:"has_more,omitempty"`
	Messages []Record        `json:"messages,omitempty"`
	Mark     int64           `json:"mark,omitempty"`
	Copied   int             `json:"copied,omitempty"`
	Forced   bool            `json:"forced,omitempty"`
	ID       string          `json:"id,omitempty"`
	Raw      json.RawMessage `json:"-"`
}

type Record struct {
	Kind   string `json:"k"`
	Seq    int64  `json:"seq"`
	ID     string `json:"id"`
	Room   string `json:"room"`
	Sender string `json:"sender"`
	Text   string `json:"text"`
	TS     int64  `json:"ts"`
}

func (in *Instance) Do(op Op) (Result, error) {
	b, err := json.Marshal(op)
	if err != nil {
		return Result{}, err
	}
	client := &http.Client{Timeout: 20 * time.Second}
	resp, err := client.Post(in.Base+"/op", "application/json", bytes.NewReader(b))
	if err != nil {
		return Result{}, err
	}
	defer resp.Body.Close()
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(resp.Body); err != nil {
		return Result{}, err
	}
	var r Result
	if err := json.Unmarshal(buf.Bytes(), &r); err != nil {
		return Result{}, fmt.Errorf("decode op reply: %v: %s", err, buf.String())
	}
	r.Raw = append([]byte(nil), buf.Bytes()...)
	return r, nil
}

func (in *Instance) Must(op Op) (Result, error) {
	r, err := in.Do(op)
	if err != nil {
		return r, err
	}
	if !r.OK {
		return r, fmt.Errorf("op %v failed: code=%s error=%s", op["op"], r.Code, r.Error)
	}
	return r, nil
}

func (in *Instance) Healthy() bool {
	c := &http.Client{Timeout: 2 * time.Second}
	resp, err := c.Get(in.Base + "/healthz")
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == 200
}

func WaitHealthy(in *Instance, d time.Duration) bool {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if in.Healthy() {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

var _ = bufio.NewReader
