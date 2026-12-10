package gateevidence_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	coreplugin "wefthq.dev/weft/core/plugin"
	hostplugin "wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/plugins/weft-local/pluginserver/internal/servertest"
)

type docsRootAuthority struct {
	mu       sync.Mutex
	deadline time.Time
	done     chan struct{}
	revoked  bool
}

func (a *docsRootAuthority) LeaseRootValidity() (time.Duration, <-chan struct{}, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.revoked {
		return 0, a.done, coreplugin.ErrLeaseRootRevoked
	}
	remaining := time.Until(a.deadline)
	if remaining <= 0 {
		return 0, a.done, coreplugin.ErrLeaseRootExpired
	}
	return remaining, a.done, nil
}

func TestDocsCurrentAttestedSandbox(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, fault := range []string{"current", "stale", "unattested", "forged", "wrong_root", "wrong_task", "ended", "lost", "expired", "verifier_dead", "transition"} {
		t.Run(fault, func(t *testing.T) {
			project, root := t.TempDir(), t.TempDir()
			seedDocsWorkspace(t, project, false)
			seedDocsWorkspace(t, root, fault != "stale")
			r, err := hostplugin.NewLeaseRootRegistry()
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			bootstrap, err := r.Bootstrap("fixture")
			if err != nil {
				t.Fatal(err)
			}
			for key, value := range bootstrap.Environment() {
				t.Setenv(key, value)
			}
			a := &docsRootAuthority{deadline: time.Now().Add(time.Minute), done: make(chan struct{})}
			value, release, err := r.RegisterLeaseRoot(t.Context(), root, a, coreplugin.LeaseRootCorrelation{RunID: "run", ExecutionID: "execution", TaskID: "task"})
			if err != nil {
				t.Fatal(err)
			}
			defer release()
			value.Audience = bootstrap.Audience
			server := servertest.NewServer(t, project)
			evaluate := func(attestation *coreplugin.LeaseRootContext, evidenceRoot, task string, transition bool) (bool, string) {
				evidence, err := json.Marshal(map[string]string{"root": evidenceRoot, "task_id": task})
				if err != nil {
					t.Fatal(err)
				}
				params := map[string]any{"gate_name": "docs_current", "evidence_json": string(evidence)}
				method, component := "evaluate", "gates"
				if transition {
					delete(params, "gate_name")
					params["workflow_yaml"] = "process: {name: attested}\ninitial: pending\nstates: [{name: pending}, {name: done, terminal: true, terminal_kind: success}]\ntransitions: [{from: pending, to: [done]}]\ngates: {docs_current: {}}\ngate_bindings: [{transition: {from: pending, to: done}, gate: docs_current, auto: true}]\n"
					params["from"], params["to"] = "pending", "done"
					component, method = "workflows", "transition"
				}
				if attestation != nil {
					params["lease_root_context"] = attestation
				}
				encoded, err := json.Marshal(params)
				if err != nil {
					t.Fatal(err)
				}
				response := servertest.StdioRoundtrip(t, server, component, method, encoded)
				if response.Error != nil {
					return false, response.Error.Message
				}
				var result struct {
					Passed bool `json:"passed"`
				}
				if err := json.Unmarshal(response.Result, &result); err != nil {
					t.Fatal(err)
				}
				if !transition && !strings.Contains(string(response.Result), "standalone_check_verdict") {
					t.Fatalf("lost standalone label: %s", response.Result)
				}
				return result.Passed, ""
			}
			passed, diagnostic := evaluate(&value, root, "task", false)
			if diagnostic != "" || passed != (fault != "stale") {
				t.Fatalf("live control: passed=%v diagnostic=%s", passed, diagnostic)
			}
			observation := filepath.Join(root, "generator-root")
			before, err := os.ReadFile(observation)
			if err != nil {
				t.Fatal(err)
			}
			canonical, err := filepath.EvalSymlinks(root)
			if err != nil {
				t.Fatal(err)
			}
			if strings.TrimSpace(string(before)) != canonical {
				t.Fatalf("wrong generator root: %s", before)
			}
			if _, err := os.Stat(filepath.Join(project, "generator-root")); !os.IsNotExist(err) {
				t.Fatal("project generator ran")
			}
			if fault == "current" || fault == "stale" {
				return
			}
			// Remove the positive observation: a denial must not execute again.
			if err := os.Remove(observation); err != nil {
				t.Fatal(err)
			}
			attestation := &value
			evidenceRoot, task := root, "task"
			switch fault {
			case "unattested":
				attestation = nil
			case "forged":
				value.Reference, _ = coreplugin.LeaseRootRandom()
			case "wrong_root":
				evidenceRoot = project // Even an allowlisted root must not downgrade.
			case "wrong_task":
				task = "other"
			case "ended":
				release()
			case "lost":
				a.mu.Lock()
				a.revoked = true
				close(a.done)
				a.mu.Unlock()
			case "expired":
				a.mu.Lock()
				a.deadline = time.Now().Add(-time.Second)
				a.mu.Unlock()
			case "verifier_dead":
				r.Close()
			}
			passed, diagnostic = evaluate(attestation, evidenceRoot, task, fault == "transition")
			if fault == "transition" {
				if !passed || diagnostic != "" {
					t.Fatalf("transition refused: %s", diagnostic)
				}
				return
			}
			if passed || diagnostic == "" {
				t.Fatalf("invalid attestation evaluated: passed=%v diagnostic=%s", passed, diagnostic)
			}
			if fault == "expired" && !strings.Contains(diagnostic, "lease_root_expired") {
				t.Fatalf("expiry was not deciding: %s", diagnostic)
			}
			if _, err := os.Stat(observation); !os.IsNotExist(err) {
				t.Fatal("refused root executed generator")
			}
			if _, err := os.Stat(filepath.Join(project, "generator-root")); !os.IsNotExist(err) {
				t.Fatal("refused request executed project generator")
			}

			if _, err := os.Stat(root); err != nil {
				t.Fatal("test reclaimed root instead of refusing authority")
			}
		})
	}
}
