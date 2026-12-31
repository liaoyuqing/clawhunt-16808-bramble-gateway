package harness

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"bramble-gateway/internal/driver"
)

// Env is one isolated run of a scenario: fresh directories and, optionally,
// freshly started gateway processes.
type Env struct {
	T        *T
	Root     string
	DataDir  string
	LeaseDir string
	LogDir   string
	BridgeDir string
	LegacyDir string
	Bin      string
	Inst     map[string]*driver.Instance
}

func NewEnvFor(t *T, bin string) *Env {
	root, err := os.MkdirTemp("", "bramble-grade-")
	if err != nil {
		t.Fatalf("temp dir: %v", err)
	}
	e := &Env{
		T: t, Root: root,
		DataDir: filepath.Join(root, "data"), LeaseDir: filepath.Join(root, "leases"),
		LogDir: filepath.Join(root, "logs"), BridgeDir: filepath.Join(root, "bridge"), LegacyDir: filepath.Join(root, "legacy"),
		Bin: bin, Inst: map[string]*driver.Instance{},
	}
	return e
}

// Close stops every started gateway and removes the run directory.
func (e *Env) Close() {
	for _, in := range e.Inst {
		in.Stop()
	}
	os.RemoveAll(e.Root)
}

// Start launches a gateway instance with sane defaults.
func (e *Env) Start(name, mode string, leaseTTL string) *driver.Instance {
	return e.StartWith(name, mode, leaseTTL, 0)
}

func (e *Env) StartWith(name, mode string, leaseTTL string, writeDelayMS int) *driver.Instance {
	e.T.Helper()
	if leaseTTL == "" {
		leaseTTL = "1s"
	}
	inst, err := driver.Start(driver.StartOpts{
		Name: name, Bin: e.Bin, Mode: mode, DataDir: e.DataDir, LeaseDir: e.LeaseDir,
		LogDir: e.LogDir, LegacyDir: e.LegacyDir, BridgeDir: e.LegacyDir, LeaseTTL: leaseTTL, WriteDelayMS: writeDelayMS,
	})
	if err != nil {
		e.T.Fatalf("start %s: %v", name, err)
	}
	if !driver.WaitHealthy(inst, 5*time.Second) {
		e.T.Fatalf("gateway %s not healthy", name)
	}
	e.Inst[name] = inst
	return inst
}

func (e *Env) Must(inst *driver.Instance, op driver.Op) driver.Result {
	e.T.Helper()
	r, err := inst.Do(op)
	if err != nil {
		e.T.Fatalf("op %v: %v", op["op"], err)
	}
	if !r.OK {
		e.T.Fatalf("op %v want ok, got code=%s error=%s raw=%s", op["op"], r.Code, r.Error, string(r.Raw))
	}
	return r
}

func (e *Env) ExpectFail(inst *driver.Instance, op driver.Op, code string) driver.Result {
	e.T.Helper()
	r, err := inst.Do(op)
	if err != nil {
		e.T.Fatalf("op %v: %v", op["op"], err)
	}
	if r.OK {
		e.T.Fatalf("op %v want failure code=%s, got ok raw=%s", op["op"], code, string(r.Raw))
	}
	if code != "" && r.Code != code {
		e.T.Fatalf("op %v want code=%s got code=%s raw=%s", op["op"], code, r.Code, string(r.Raw))
	}
	return r
}

// Append is a shorthand for mail.append against a partitioned gateway.
func (e *Env) Append(inst *driver.Instance, tenant string, epoch int64, cid, room, sender, text string) driver.Result {
	e.T.Helper()
	return e.Must(inst, driver.Op{"op": "mail.append", "tenant": tenant, "epoch": epoch, "client_msg_id": cid, "room": room, "sender": sender, "text": text})
}

// All pulls the whole contiguous prefix of tenant via mail.sync with the
// provided page size.
func (e *Env) All(inst *driver.Instance, tenant string, limit int) []driver.Record {
	e.T.Helper()
	var out []driver.Record
	after := ""
	for i := 0; i < 10000; i++ {
		r := e.Must(inst, driver.Op{"op": "mail.sync", "tenant": tenant, "after": after, "limit": limit})
		out = append(out, r.Messages...)
		after = r.Cursor
		if !r.HasMore {
			break
		}
	}
	return out
}

func CheckPrefix(t *T, recs []driver.Record, want int) {
	t.Helper()
	if len(recs) != want {
		t.Fatalf("want %d records in contiguous prefix, got %d: %v", want, len(recs), seqs(recs))
	}
	for i, r := range recs {
		if r.Seq != int64(i+1) {
			t.Fatalf("prefix broken at index %d: want seq %d got %d (all=%v)", i, i+1, r.Seq, seqs(recs))
		}
	}
}

func seqs(recs []driver.Record) []int64 {
	out := make([]int64, len(recs))
	for i, r := range recs {
		out[i] = r.Seq
	}
	return out
}

func RandID(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func WriteJSON(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(v, "", "  ")
	return os.WriteFile(path, b, 0o644)
}

var _ fs.FS