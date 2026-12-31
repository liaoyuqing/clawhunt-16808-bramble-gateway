// Command grade runs the hidden grading scenarios against a gateway binary.
//
// Usage:
//
//	grade -bin <gateway-bin> -out evidence/grade.json [-only ID,ID]
//
// Exit code 0 means every scenario passed; 1 means at least one failed.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"bramble-gateway/internal/harness"
	"bramble-gateway/scenarios"
)

type CaseResult struct {
	ID       string  `json:"id"`
	Title    string  `json:"title"`
	Pass     bool    `json:"pass"`
	Duration float64 `json:"duration_seconds"`
	Detail   string  `json:"detail,omitempty"`
}

type Report struct {
	GeneratedAt string       `json:"generated_at"`
	Bin         string       `json:"bin"`
	Scenarios   []CaseResult `json:"scenarios"`
	Passed      int          `json:"passed"`
	Total       int          `json:"total"`
	AllPass     bool         `json:"all_pass"`
}

func main() {
	bin := flag.String("bin", "", "gateway binary under test")
	out := flag.String("out", "evidence/grade.json", "grade report path")
	only := flag.String("only", "", "comma separated scenario ids to run")
	flag.Parse()
	os.Exit(run(*bin, *out, *only))
}

func run(bin, out, only string) int {
	if bin == "" {
		fmt.Fprintln(os.Stderr, "grade: -bin is required")
		return 2
	}
	if _, err := os.Stat(bin); err != nil {
		fmt.Fprintf(os.Stderr, "grade: binary not found: %v\n", err)
		return 2
	}
	filter := map[string]bool{}
	for _, id := range strings.Split(only, ",") {
		if s := strings.TrimSpace(id); s != "" {
			filter[s] = true
		}
	}
	shownOut := out
	norm := strings.ReplaceAll(out, "\\", "/")
	if i := strings.LastIndex(norm, "/evidence/"); i >= 0 {
		shownOut = norm[i+1:]
	} else if i := strings.Index(norm, "evidence/"); i >= 0 {
		shownOut = norm[i:]
	}
	rep := Report{GeneratedAt: time.Now().UTC().Format(time.RFC3339), Bin: filepath.Base(bin)}
	harness.SetBin(bin)
	names := make([]string, 0, len(scenarios.All))
	for id := range scenarios.All {
		if len(filter) == 0 || filter[id] {
			names = append(names, id)
		}
	}
	sort.Strings(names)
	rep.Total = len(names)
	for _, id := range names {
		c := scenarios.All[id]
		t0 := time.Now()
		tr := &harness.T{}
		// Scenario id is exported so the driver can name per-scenario frame logs
		// when BRAMBLE_FRAMES_DIR is set; without it nothing changes.
		_ = os.Setenv("BRAMBLE_SCENARIO_ID", id)
		ok := runOne(tr, c, bin)
		res := CaseResult{ID: id, Title: c.Title, Pass: ok, Duration: time.Since(t0).Seconds()}
		if !ok {
			res.Detail = tr.Failure()
		} else {
			rep.Passed++
		}
		rep.Scenarios = append(rep.Scenarios, res)
		status := "PASS"
		if !ok {
			status = "FAIL"
		}
		fmt.Printf("%s  %-22s %-56s %6.2fs\n", status, id, c.Title, res.Duration)
		if !ok {
			fmt.Printf("      %s\n", strings.ReplaceAll(res.Detail, "\n", "\n      "))
		}
	}
	rep.AllPass = rep.Total > 0 && rep.Passed == rep.Total
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err == nil {
		b, _ := json.MarshalIndent(rep, "", "  ")
		_ = os.WriteFile(out, b, 0o644)
	}
	fmt.Printf("grade: %d/%d passed all_pass=%v -> %s\n", rep.Passed, rep.Total, rep.AllPass, shownOut)
	if rep.AllPass {
		return 0
	}
	return 1
}

func runOne(tr *harness.T, c scenarios.Case, bin string) (ok bool) {
	defer func() {
		if r := recover(); r != nil {
			if _, isAbort := r.(harness.FailAbort); !isAbort {
				tr.Fail(fmt.Sprintf("scenario panicked: %v", r))
			}
			ok = false
		}
	}()
	env := harness.NewEnvFor(tr, bin)
	defer env.Close()
	c.Fn(tr, env)
	return !tr.Failed()
}
