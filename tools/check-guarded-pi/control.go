// Command check-guarded-pi is an opt-in, operator-run local compatibility probe.
// Its ordinary Go tests never start an installed agent or a weft process.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"wefthq.dev/weft/core/execproc"
)

type verdict struct{ Status, Reason string }

func emit(w io.Writer, v verdict) int {
	// Reasons are closed, caller-owned classifications, never raw subprocess text.
	_, err := fmt.Fprintf(w, "%s guarded-pi-local: %s\n", v.Status, v.Reason)
	if err != nil || v.Status == "FAIL" {
		return 1
	}
	return 0
}

type options struct {
	OptIn                           bool
	Model, Repo, Home, Output, Host string
}
type prerequisites struct {
	OptIn, Darwin, Launcher, Pi, Node, Sandbox, Extensions bool
	Model                                                  string
}

func checkPrerequisites(p prerequisites) verdict {
	for _, c := range []struct {
		ok     bool
		reason string
	}{
		{p.OptIn, "WEFT_PI_LOCAL_PROBE=1 not set"}, {p.Darwin, "macOS sandbox-exec unavailable"},
		{p.Launcher, "pi-work launcher absent"}, {p.Pi, "pi executable absent"}, {p.Node, "node executable absent"},
		{p.Sandbox, "macOS sandbox-exec unavailable"}, {p.Extensions, "managed launcher extension absent"}, {p.Model != "", "model/provider selection absent"},
	} {
		if !c.ok {
			return verdict{"SKIP", c.reason}
		}
	}
	return verdict{}
}
func runControl(ctx context.Context, o options, live func(context.Context, options) verdict) verdict {
	if !o.OptIn {
		return checkPrerequisites(prerequisites{})
	}
	return live(ctx, o)
}

type launcherOutcome struct {
	Status        string `json:"status"`
	Reason        string `json:"reason"`
	Model         string `json:"model"`
	VerifiedModel bool   `json:"verifiedModel"`
	Events        string `json:"events"`
	DurationMS    int64  `json:"durationMs"`
	Usage         []struct {
		Input, Output, CacheRead, CacheWrite, TotalTokens int64
		Cost                                              struct{ Input, Output, CacheRead, CacheWrite, Total float64 }
	} `json:"usage,omitempty"`
}
type cliObservation struct {
	Code       int    `json:"code"`
	ID         string `json:"id"`
	Project    string `json:"project"`
	Owner      string `json:"owner"`
	Status     string `json:"status"`
	Plugin     string `json:"plugin"`
	Origin     string `json:"origin"`
	Authorship string `json:"authorship,omitempty"`
}
type helperResult struct {
	Get             cliObservation `json:"get"`
	Claim           cliObservation `json:"claim"`
	WorkersDenied   bool           `json:"workers_denied"`
	WorkersError    string         `json:"workers_error"`
	ReadableControl bool           `json:"readable_control"`
}
type measurement struct {
	Launcher                       launcherOutcome
	Exit                           int
	TimedOut, Events, HelperEvent  bool
	Get, Claim, Readback           cliObservation
	WorkersDenied, ReadableControl bool
	WorkersError                   string
	AuthPolicy                     string
	PolicyObserved                 bool
}

func classify(m measurement, task, project, model string) verdict {
	fail := func(reason string) verdict { return verdict{"FAIL", reason} }
	if m.TimedOut || m.Exit == 22 || m.Launcher.Status == "timeout" {
		return fail("launcher timeout (session events missing or incomplete; prompt and raw output withheld)")
	}
	if m.Exit == 20 || m.Launcher.Status == "blocked" {
		return fail("managed launcher blocked")
	}
	if m.Exit == 21 && m.Launcher.Status == "provider_error" && missingProvider(m.Launcher.Reason) {
		return verdict{"SKIP", "model/provider unavailable"}
	}
	if m.Exit != 0 || m.Launcher.Status != "success" || !m.Launcher.VerifiedModel || m.Launcher.Model != model {
		return fail("managed launcher completion invalid")
	}
	if !m.Events {
		return fail("no session events (prompt and raw output withheld)")
	}
	if !m.HelperEvent {
		return fail("guarded helper execution not demonstrated")
	}
	if m.Get.Code != 0 {
		return fail("tasks get failed")
	}
	if m.Claim.Code != 0 {
		return fail("tasks claim failed")
	}
	for _, c := range []cliObservation{m.Get, m.Claim, m.Readback} {
		if c.ID != task || c.Project != project || c.Plugin != "weft-local" || c.Origin != "bundled" {
			return fail("task or serving identity mismatch")
		}
	}
	if m.Readback.Code != 0 || m.Claim.Owner != "fixture-agent" || m.Readback.Owner != "fixture-agent" || m.Claim.Status != "claimed" || m.Readback.Status != "claimed" || m.Claim.Authorship != "NOT_APPLICABLE" {
		return fail("claim readback mismatch")
	}
	if !m.ReadableControl {
		return fail("readable control failed")
	}
	if !m.WorkersDenied {
		return fail("workers denial not demonstrated")
	}
	if !m.PolicyObserved || m.AuthPolicy != "readable" {
		return fail("auth policy observation missing")
	}
	return verdict{"PASS", "get=PASS claim=PASS workers=DENIED auth.json=READABLE_POLICY"}
}
func missingProvider(reason string) bool {
	reason = strings.ToLower(reason)
	for _, marker := range []string{"no api key found for ", "no models available.", "unknown model:", "model not found:", "unknown provider:"} {
		if strings.HasPrefix(reason, marker) {
			return true
		}
	}
	return false
}

type policyObservation struct{ Auth, SHA256, Decision string }

func observePolicy(path string) (policyObservation, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return policyObservation{}, errors.New("guard policy unavailable")
	}
	s := string(b)
	if !strings.Contains(s, "~/.weft/auth.json is deliberately readable") || !strings.Contains(s, "'.weft/workers'") || strings.Contains(s, "path.join(home, '.weft/auth.json')") || strings.Contains(s, "path.join(home, '.weft')") {
		return policyObservation{}, errors.New("guard policy observation unrecognized")
	}
	h := sha256.Sum256(b)
	return policyObservation{Auth: "readable", SHA256: hex.EncodeToString(h[:]), Decision: "temporary credential-file access decision, dated 2026-10-22, confirmed 2026-10-24; until scoped execution credentials ship"}, nil
}
func isDenied(err error) bool { return errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) }
func parseCLI(r execproc.Result) cliObservation {
	c := cliObservation{Code: r.ExitCode}
	var v struct {
		ID         string `json:"id"`
		Project    string `json:"project_id"`
		Owner      string `json:"claimed_by"`
		Status     string `json:"status"`
		Authorship struct {
			Outcome string `json:"outcome"`
		} `json:"authorship"`
		Meta struct {
			Serving struct{ ID, Origin string } `json:"serving_plugin"`
		} `json:"_meta"`
	}
	if r.Class != execproc.Success {
		if c.Code == 0 {
			c.Code = -1
		}
		return c
	}
	if json.Unmarshal([]byte(r.Stdout), &v) != nil || v.ID == "" {
		c.Code = -1
		return c
	}
	c.ID = v.ID
	c.Project = v.Project
	c.Owner = v.Owner
	c.Status = v.Status
	c.Plugin = v.Meta.Serving.ID
	c.Origin = v.Meta.Serving.Origin
	c.Authorship = v.Authorship.Outcome
	return c
}
func childEnvironment(home, runtime string) []string {
	env := []string{"HOME=" + home, "WEFT_RUNTIME_DIR=" + runtime, "WEFT_BUNDLED_PLUGIN_CACHE=" + filepath.Join(runtime, "bundle-cache"), "WEFT_API_URL=", "SHELL=/bin/bash"}
	for _, k := range []string{"PATH", "USER", "LOGNAME", "TMPDIR", "LANG", "TZ", "GOCACHE", "GOMODCACHE", "GOROOT", "CGO_ENABLED", "SDKROOT", "DEVELOPER_DIR"} {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return env
}
func runProcess(ctx context.Context, binary string, args []string, dir string, env []string, timeout time.Duration) execproc.Result {
	return execproc.Run(ctx, execproc.Spec{Binary: binary, Args: args, Dir: dir, Env: env, ReplaceEnv: true, Timeout: timeout, WaitDelay: 3 * time.Second, MaxCaptureBytes: 1024 * 1024})
}

// ownedTemp is constructed only by MkdirTemp. Never accept a deletion root from
// a model, environment, result file or launcher output. RemoveAll unlinks child
// symlinks rather than following them; the root identity is checked separately.
type ownedTemp struct {
	Path     string
	identity os.FileInfo
}

func newOwnedTemp() (*ownedTemp, error) {
	p, err := os.MkdirTemp("", "weft-guarded-pi-owned-")
	if err != nil {
		return nil, err
	}
	canonical, err := filepath.EvalSymlinks(p)
	if err != nil {
		return nil, err
	}
	info, err := os.Lstat(canonical)
	if err != nil {
		return nil, err
	}
	return &ownedTemp{canonical, info}, nil
}
func (o *ownedTemp) Cleanup() error {
	info, err := os.Lstat(o.Path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || !os.SameFile(info, o.identity) {
		return errors.New("private cleanup root identity changed")
	}
	return os.RemoveAll(o.Path)
}
