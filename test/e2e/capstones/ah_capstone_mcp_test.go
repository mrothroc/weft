package capstones

import (
	"bufio"
	"context"
	"encoding/json"
	"os/exec"
	"testing"
	"time"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

type ahMCP struct {
	s      *e2eutil.MCPSession
	ctx    context.Context
	cancel context.CancelFunc
}

func ahStartMCP(t *testing.T, binary string, f e2eutil.IsolatedEnv, disabled bool) *ahMCP {
	t.Helper()
	value := ""
	if disabled {
		value = "1"
	}
	env := e2eutil.SetEnv(f.Env, "WEFT_MCP_DISABLE_STALENESS_CHECK", value)
	ctx, cancel := context.WithTimeout(context.Background(), 65*time.Second)
	cmd := exec.CommandContext(ctx, binary, "mcp") // #nosec G702 -- attributed harness binary with isolated environment.
	cmd.Dir = f.Root
	cmd.Env = env
	cmd.WaitDelay = time.Second
	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	s := &e2eutil.MCPSession{Cmd: cmd, Stdin: stdin, Reader: bufio.NewReader(stdout), T: t, NextID: 1}
	// EOF lets the host join its plugins, including any in-flight scheduler
	// store open. Cancelling first kills only the host and races TempDir.
	// Keep the session deadline armed through Wait as the kill backstop.
	t.Cleanup(func() {
		defer cancel()
		if err := stdin.Close(); err != nil {
			t.Errorf("close MCP stdin (pid %d): %v", cmd.Process.Pid, err)
		}
		if err := cmd.Wait(); err != nil {
			t.Errorf("MCP shutdown (pid %d): %v", cmd.Process.Pid, err)
		}
	})
	startupTimer := time.AfterFunc(20*time.Second, cancel)
	s.Initialize()
	startupTimer.Stop()
	return &ahMCP{s: s, ctx: ctx, cancel: cancel}
}

type ahTool struct {
	body           string
	bad            bool
	blocks         int
	fresh, refusal map[string]any
}

func (m *ahMCP) docs(t *testing.T, action, topic string) ahTool {
	t.Helper()
	requestTimer := time.AfterFunc(10*time.Second, m.cancel)
	defer requestTimer.Stop()
	m.s.T = t
	raw := m.s.CallTool("docs", map[string]any{"action": action, "topic": topic})
	var result struct {
		IsError bool                          `json:"isError"`
		Content []struct{ Type, Text string } `json:"content"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatal(err)
	}
	r := ahTool{bad: result.IsError, blocks: len(result.Content)}
	envelopes := 0
	// Read every block. Document comparisons exclude the PID-bearing host block.
	for i, b := range result.Content {
		if b.Type != "text" {
			t.Fatalf("unexpected docs content type %q", b.Type)
		}
		var object map[string]any
		if json.Unmarshal([]byte(b.Text), &object) == nil {
			if object["error"] == "daemon_stale" {
				r.refusal = object
			}
			if fresh, ok := object["daemon_freshness"].(map[string]any); ok {
				envelopes++
				r.fresh = fresh
				if object["error"] == "daemon_stale" {
					r.refusal = object
				} else if len(object) != 1 {
					t.Fatal("freshness block contains payload fields")
				}
				continue
			}
		}
		if i == 0 {
			r.body = b.Text
		} else {
			t.Fatalf("unexpected payload block %d", i)
		}
	}
	if envelopes > 1 {
		t.Fatal("duplicate daemon_freshness")
	}
	return r
}

func (r ahTool) evidence(t *testing.T, m *ahMCP, state string) {
	t.Helper()
	n := 2
	if state == "stale" || state == "unverifiable" {
		n = 1
	}
	if r.blocks != n || r.fresh == nil || len(r.fresh) != 12 {
		t.Fatalf("freshness: blocks=%d want=%d envelope=%v body=%q", r.blocks, n, r.fresh, r.body)
	}
	ahFields(t, r.fresh, map[string]any{"freshness": state, "pid": m.s.Cmd.Process.Pid, "assessment_scope": "admission_snapshot", "cache_ttl_seconds": 30})
	if state != "disabled" {
		ahFields(t, r.fresh, map[string]any{"binary_path": m.s.Cmd.Path})
		for _, key := range []string{"binary_modtime", "daemon_started", "checked_at"} {
			value, _ := r.fresh[key].(string)
			if _, err := time.Parse(time.RFC3339Nano, value); err != nil {
				t.Errorf("freshness timestamp %s=%q: %v", key, value, err)
			}
		}
	}
	for _, key := range []string{"reason", "evaluation_mode", "binary_path", "binary_modtime", "daemon_started", "checked_at", "currency_scope", "currency_notice"} {
		if _, ok := r.fresh[key].(string); !ok {
			t.Errorf("freshness key %s not string: %v", key, r.fresh)
		}
	}
}
