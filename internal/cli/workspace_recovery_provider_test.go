package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	wire "wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/plugin"
)

const recoveryHoldFixtureName = "recovery-hold-fixture"

func TestWorkspaceRecoveryReclaimAsksActiveProviderWithoutLocalStore(t *testing.T) {
	f := newRecoveryCommandFixture(t)
	record, digest := f.workspace(t, "provider-held-workspace", "")
	if record.ExternalEffectHeld() || record.RecoveryCause != "" {
		t.Fatal("fixture has a local hold")
	}
	ref, ok := record.LeaseReference()
	if !ok {
		t.Fatal("fixture has no lease reference")
	}
	fingerprint, err := daemonproto.OutsideDecisionLeaseDigest("workspace_recovery", ref)
	if err != nil {
		t.Fatal(err)
	}
	hold := fmt.Sprintf(`{"holds":[{"run_id":%q,"task_id":%q,"reason":"unsettled_invocation","lease_generation":%q,"lease_fingerprint":%q}]}`, record.RunID, record.TaskID, ref.Generation, fingerprint)
	trace := installRecoveryHoldProvider(t, f.source, "v1", "", hold)
	if _, err := os.Lstat(filepath.Join(f.source, ".weft", "sdlc.db")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("conventional provider store must be absent, got %v", err)
	}

	out, err := callRecoveryCommand(t, recoveryCommand(t, "recovery-reclaim"), record.WorkspaceID, "--root", f.source, "--expected-record", digest, "--discard")
	if err == nil || !strings.Contains(err.Error(), "provider external-effect hold (unsettled_invocation)") {
		_, treeErr := os.Stat(record.RootDir)
		_, callErr := os.Stat(trace + ".call")
		t.Fatalf("expected provider hold refusal, got %v, output %s (worktree removed: %t, provider called: %t)", err, out, errors.Is(treeErr, os.ErrNotExist), callErr == nil)
	}
	assertRecoveryHoldCall(t, trace, f.source)
	if _, err := os.Stat(record.RootDir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(record.RootDir), "record.json")); err != nil {
		t.Fatal(err)
	}
	cliWorkspaceGit(t, f.source, "rev-parse", "refs/heads/"+record.Branch)
	t.Log("active provider was asked with no conventional store and reclaim preserved the worktree, record and branch")
}

func TestWorkspaceRecoveryListCorrelatesProviderHolds(t *testing.T) {
	for _, tc := range []struct {
		name, inventoryReason, status string
		matched                       bool
	}{
		{name: "matched_without_fingerprint", matched: true, inventoryReason: "matched_by_run_and_task", status: "unresolved"},
		{name: "unmatched_without_fingerprint", inventoryReason: "unmatched_without_lease_fingerprint", status: "unresolved"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRecoveryCommandFixture(t)
			record, digest := f.workspace(t, "provider-held-workspace", "")
			hold := daemonproto.WorkspaceRecoveryHold{RunID: record.RunID, TaskID: record.TaskID, Reason: "unsettled_invocation"}
			if !tc.matched {
				// A matching run alone cannot make a hold for another task apply.
				hold.TaskID = "different-task"
			}
			reply, err := json.Marshal(daemonproto.WorkspaceRecoveryHolds{Holds: []daemonproto.WorkspaceRecoveryHold{hold}})
			if err != nil {
				t.Fatal(err)
			}
			trace := installRecoveryHoldProvider(t, f.source, "v1", "", string(reply))
			out, err := callRecoveryCommand(t, recoveryCommand(t, "recovery-list"), "--root", f.source)
			if err != nil {
				t.Fatal(err)
			}
			assertRecoveryHoldCall(t, trace, f.source)
			t.Logf("list sample: %s", out)
			var result struct {
				State   string                   `json:"hold_scan"`
				Entries []workspaceRecoveryEntry `json:"entries"`
				Holds   []workspaceRecoveryHold  `json:"held_executions"`
			}
			if err := json.Unmarshal([]byte(out), &result); err != nil {
				t.Fatal(err)
			}
			if result.State != "complete" || len(result.Holds) != 1 || len(result.Entries) != 1 {
				t.Fatalf("unexpected provider inventory: %s", out)
			}
			entry, listed := result.Entries[0], result.Holds[0]
			if entry.WorkspaceID != record.WorkspaceID || entry.Reclaimable == tc.matched || tc.matched && entry.Reason != hold.Reason {
				t.Errorf("workspace eligibility disagrees with provider hold: reclaimable=%t reason=%q", entry.Reclaimable, entry.Reason)
			}
			workspaceID := ""
			if tc.matched {
				workspaceID = record.WorkspaceID
			}
			if listed.WorkspaceID != workspaceID || listed.InventoryReason != tc.inventoryReason || listed.InventoryStatus != tc.status {
				t.Errorf("unexpected hold annotation: workspace=%q reason=%q status=%q", listed.WorkspaceID, listed.InventoryReason, listed.InventoryStatus)
			}

			_, err = callRecoveryCommand(t, recoveryCommand(t, "recovery-reclaim"), record.WorkspaceID, "--root", f.source, "--expected-record", digest, "--discard")
			if tc.matched {
				if err == nil || !strings.Contains(err.Error(), "provider external-effect hold (unsettled_invocation)") {
					t.Fatalf("reclaim did not refuse the same hold: %v", err)
				}
			} else if err != nil {
				t.Fatalf("an unmatched hold blocked reclaim: %v", err)
			}
		})
	}
}

func TestWorkspaceRecoveryListCorrelatesFingerprintedHoldAtVerifiedOrigin(t *testing.T) {
	f := newRecoveryCommandFixture(t)
	record, _ := f.workspace(t, "fingerprinted-hold", "")
	fingerprint := workspaceRecoveryFingerprint(&record)
	if fingerprint == "" {
		t.Fatal("fixture has no lease fingerprint")
	}
	hold := workspaceRecoveryHold{
		WorkspaceRecoveryHold: daemonproto.WorkspaceRecoveryHold{
			RunID: record.RunID, TaskID: record.TaskID, LeaseFingerprint: fingerprint,
			RuntimeLocator: f.layout.Workspaces(), Reason: "unsettled_invocation",
		},
		InventoryStatus: "unresolved", InventoryReason: "record_unavailable",
	}
	// These rows already passed runtime-origin verification. Test attribution
	// independently of native machine identity availability on the test host.
	for _, tc := range []struct {
		name, origin, fingerprint string
		matched                   bool
	}{
		{name: "verified_origin", origin: hold.RuntimeLocator, fingerprint: fingerprint, matched: true},
		{name: "different_origin", origin: t.TempDir(), fingerprint: fingerprint},
		{name: "different_acquisition", origin: hold.RuntimeLocator, fingerprint: strings.Repeat("0", 64)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			holds := []workspaceRecoveryHold{hold}
			holds[0].LeaseFingerprint = tc.fingerprint
			reason := recordWorkspaceRecoveryHold(holds, &record, tc.origin, "", false)
			if tc.matched {
				if reason != hold.Reason || holds[0].WorkspaceID != record.WorkspaceID ||
					holds[0].InventoryStatus != "complete" || holds[0].InventoryReason != "" {
					t.Fatalf("verified fingerprint did not annotate the record: reason=%q hold=%+v", reason, holds[0])
				}
			} else if reason != "" || holds[0].WorkspaceID != "" || holds[0].InventoryReason != hold.InventoryReason {
				t.Fatalf("unverified fingerprint annotated the record: reason=%q hold=%+v", reason, holds[0])
			}
		})
	}
}

func TestWorkspaceRecoveryProviderInspectionTimeoutDetail(t *testing.T) {
	for _, name := range []string{"recovery-list", "recovery-reclaim"} {
		t.Run(name, func(t *testing.T) {
			f := newRecoveryCommandFixture(t)
			record, digest := f.workspace(t, "timeout-workspace", "")
			trace := installRecoveryHoldProvider(t, f.source, "v1", "timeout", "")
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			args := []string{"--root", f.source}
			if name == "recovery-reclaim" {
				args = append(args, record.WorkspaceID, "--expected-record", digest, "--discard")
			}
			out, err := callRecoveryCommandContext(t, ctx, recoveryCommand(t, name), args...)
			assertRecoveryHoldCall(t, trace, f.source)
			const diagnostic = "provider hold scan unavailable (inspection timed out)"
			if name == "recovery-reclaim" {
				if err == nil || !strings.Contains(err.Error(), diagnostic) {
					t.Fatalf("reclaim did not explain the inspection timeout: %v", err)
				}
				if _, err := os.Stat(record.RootDir); err != nil {
					t.Fatal(err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("list sample: %s", out)
			var result struct {
				State  string                  `json:"hold_scan"`
				Detail string                  `json:"hold_scan_detail"`
				Holds  []workspaceRecoveryHold `json:"held_executions"`
			}
			if err := json.Unmarshal([]byte(strings.TrimPrefix(out, diagnostic+"\n")), &result); err != nil {
				t.Fatal(err)
			}
			if !strings.HasPrefix(out, diagnostic+"\n") || result.State != "unavailable" ||
				result.Detail != "inspection timed out" || result.Holds == nil || len(result.Holds) != 0 {
				t.Fatalf("list did not explain the inspection timeout: %s", out)
			}
		})
	}
}

func TestWorkspaceRecoveryReclaimRefusesUnanswerableDeclaredProvider(t *testing.T) {
	for _, tc := range []struct {
		name, declaration, mode, reply string
	}{
		{name: "startup", declaration: "v1", mode: "startup"},
		{name: "unsupported_version", declaration: "v2"},
		{name: "null_declaration", declaration: "null"},
		{name: "protocol_version", declaration: "v1", mode: "protocol_version"},
		{name: "method_error", declaration: "v1", mode: "method_error"},
		{name: "missing_holds", declaration: "v1", reply: `{}`},
		{name: "null_holds", declaration: "v1", reply: `{"holds":null}`},
		{name: "invalid_row", declaration: "v1", reply: `{"holds":[{"run_id":"known","reason":"not a code"}]}`},
		{name: "missing_run", declaration: "v1", reply: `{"holds":[{"reason":"unsettled_invocation"}]}`},
		{name: "foreign_source", declaration: "v1", reply: `{"holds":[{"run_id":"known","source_root":"/other","reason":"unsettled_invocation"}]}`},
		{name: "payload_version", declaration: "v1", reply: `{"version":2,"holds":[]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRecoveryCommandFixture(t)
			record, digest := f.workspace(t, "reclaimable-workspace", "")
			trace := installRecoveryHoldProvider(t, f.source, tc.declaration, tc.mode, tc.reply)
			out, err := callRecoveryCommandContext(t, t.Context(), recoveryCommand(t, "recovery-reclaim"),
				record.WorkspaceID, "--root", f.source, "--expected-record", digest, "--discard")
			if err == nil || !strings.Contains(err.Error(), "provider hold scan unavailable") ||
				strings.Contains(err.Error()+out, "private-diagnostic-canary") {
				t.Fatalf("expected safe provider scan refusal, got %v (%s)", err, out)
			}
			if tc.mode == "method_error" || tc.reply != "" {
				assertRecoveryHoldCall(t, trace, f.source)
			}
			if _, err := os.Stat(record.RootDir); err != nil {
				t.Fatal(err)
			}
			cliWorkspaceGit(t, f.source, "rev-parse", "refs/heads/"+record.Branch)
		})
	}
}

func TestWorkspaceRecoveryProviderDeclarationControlsClearScan(t *testing.T) {
	for _, tc := range []struct {
		name, declaration, reply, state string
	}{
		{name: "issuer_only", state: "no_authority"},
		{name: "verified_empty", declaration: "v1", reply: `{"holds":[]}`, state: "complete"},
		{name: "nonmatching", declaration: "v1", reply: `{"holds":[{"run_id":"another-run","reason":"unsettled_invocation"}]}`, state: "complete"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRecoveryCommandFixture(t)
			record, digest := f.workspace(t, "clear-workspace", "")
			t.Setenv("WEFT_DB", filepath.Join(t.TempDir(), "ambient-store.db"))
			trace := installRecoveryHoldProvider(t, f.source, tc.declaration, "", tc.reply)
			if tc.declaration == "" {
				// A conventional path must not turn an issuer-only owner into a
				// hold authority or affect reclaim even when it is unusable.
				if err := os.Mkdir(filepath.Join(f.source, ".weft", "sdlc.db"), 0700); err != nil {
					t.Fatal(err)
				}
			}
			out, err := callRecoveryCommand(t, recoveryCommand(t, "recovery-list"), "--root", f.source)
			if err != nil {
				t.Fatal(err)
			}
			var inventory struct {
				State string            `json:"hold_scan"`
				Holds []json.RawMessage `json:"held_executions"`
			}
			if err := json.Unmarshal([]byte(out), &inventory); err != nil {
				t.Fatal(err)
			}
			if inventory.State != tc.state || inventory.Holds == nil ||
				(len(inventory.Holds) != 0) != (tc.name == "nonmatching") {
				t.Fatalf("unexpected hold inventory: %s", out)
			}

			out, err = callRecoveryCommand(t, recoveryCommand(t, "recovery-reclaim"), record.WorkspaceID, "--root", f.source, "--expected-record", digest, "--discard")
			if err != nil || !strings.Contains(out, `"reclaimed":true`) {
				t.Fatalf("expected native reclaim, got %v (%s)", err, out)
			}
			if _, err := os.Stat(record.RootDir); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("reclaimed worktree still present: %v", err)
			}
			cliWorkspaceGit(t, f.source, "rev-parse", "refs/heads/"+record.Branch)
			if tc.declaration == "" {
				if _, err := os.Stat(trace); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("undeclared provider started: %v", err)
				}
			} else {
				assertRecoveryHoldCall(t, trace, f.source)
			}
		})
	}
}

func TestWorkspaceRecoveryRefusesSplitProviderOwnership(t *testing.T) {
	f := newRecoveryCommandFixture(t)
	record, digest := f.workspace(t, "split-workspace", "")
	trace := installRecoveryHoldProvider(t, f.source, "v1", "", `{"holds":[]}`)
	// A higher-ranked daemon-only owner cannot answer for the storage owner.
	dir := filepath.Join(f.source, ".weft", "plugins", "another-daemon")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	manifest := "name: another-daemon\nversion: 1.0.0\ntransport: stdio\nbinary: provider\ncomponents:\n  daemon:\n    enabled: true\n"
	if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}

	_, err := callRecoveryCommand(t, recoveryCommand(t, "recovery-reclaim"), record.WorkspaceID, "--root", f.source, "--expected-record", digest, "--discard")
	if err == nil || !strings.Contains(err.Error(), "provider hold scan unavailable") {
		t.Fatalf("expected split owner refusal, got %v", err)
	}
	if _, err := os.Stat(trace); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("inspection started for split owners: %v", err)
	}
	if _, err := os.Stat(record.RootDir); err != nil {
		t.Fatal(err)
	}
}

func TestWorkspaceRecoverySurfacesProviderBindingChange(t *testing.T) {
	for _, name := range []string{"recovery-list", "recovery-reclaim"} {
		t.Run(name, func(t *testing.T) {
			f := newRecoveryCommandFixture(t)
			record, digest := f.workspace(t, "changed-binding-workspace", "")
			trace := installRecoveryHoldProvider(t, f.source, "v1", "binding_change", `{"holds":[]}`)
			args := []string{"--root", f.source}
			if name == "recovery-reclaim" {
				args = append(args, record.WorkspaceID, "--expected-record", digest, "--discard")
			}
			_, err := callRecoveryCommand(t, recoveryCommand(t, name), args...)
			if !plugin.IsDaemonRestartRequired(err) {
				t.Fatalf("expected restart-required after provider declaration changed, got %v", err)
			}
			assertRecoveryHoldCall(t, trace, f.source)
			if _, err := os.Stat(record.RootDir); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func installRecoveryHoldProvider(t *testing.T, source, declaration, mode, reply string) string {
	t.Helper()
	dir := filepath.Join(source, ".weft", "plugins", recoveryHoldFixtureName)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	store := filepath.Join(dir, "retained-effects.json")
	trace := filepath.Join(dir, "trace")
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'" }
	script := "#!/bin/sh\nexport GO_WEFT_TEST_ISOLATED=1\n" +
		"exec " + quote(self) + " -test.run=^TestWorkspaceRecoveryHoldProviderProcess$ -- " +
		quote(store) + " " + quote(trace) + " " + quote(mode) + " recovery-hold-provider\n"
	manifest := "name: " + recoveryHoldFixtureName + "\nversion: 1.0.0\ntransport: stdio\nbinary: provider\ncomponents:\n" +
		"  storage:\n    enabled: true\n  daemon:\n    enabled: true\n    config:\n      adhoc_issuer_inspection: verification-only-v1\n"
	if declaration != "" {
		manifest += "      workspace_recovery_holds: " + declaration + "\n"
	}
	for _, file := range []struct {
		name, content string
		mode          os.FileMode
	}{
		{"provider", script, 0700},
		{"plugin.yaml", manifest, 0600},
		{filepath.Base(store), reply, 0600},
	} {
		if err := os.WriteFile(filepath.Join(dir, file.name), []byte(file.content), file.mode); err != nil {
			t.Fatal(err)
		}
	}
	return trace
}

func assertRecoveryHoldCall(t *testing.T, trace, source string) {
	t.Helper()
	raw, err := os.ReadFile(trace + ".call")
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != source {
		t.Fatalf("unexpected inspection source %q", raw)
	}
}

func TestWorkspaceRecoveryHoldProviderProcess(t *testing.T) {
	n := len(os.Args)
	if n < 5 || os.Args[n-1] != "recovery-hold-provider" {
		return
	}
	if err := serveRecoveryHoldFixture(os.Args[n-4], os.Args[n-3], os.Args[n-2]); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(23)
	}
	os.Exit(0)
}

func serveRecoveryHoldFixture(store, trace, mode string) error {
	if err := os.WriteFile(trace, nil, 0600); err != nil { // #nosec G703 -- test-owned fixture path from the parent test's temp dir.
		return err
	}
	if mode == "startup" {
		return errors.New("private-diagnostic-canary")
	}
	if os.Getenv("WEFT_DB") != "" || os.Getenv("WEFT_ADHOC_ISSUER_INSPECTION") != "verification-only-v1" {
		return errors.New("incorrect hold inspection environment")
	}
	reader, writer := wire.NewReader(os.Stdin), wire.NewWriter(os.Stdout)
	for {
		raw, err := reader.ReadFrame()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		var req wire.Request
		if err := json.Unmarshal(raw, &req); err != nil {
			return err
		}
		switch req.Type {
		case wire.TypeInit:
			version := wire.ProtocolVersion
			if mode == "protocol_version" {
				version = "99.0"
			}
			if err := writer.WriteFrame(wire.InitResponse{Type: wire.TypeInitResponse, Name: recoveryHoldFixtureName,
				Version: "1.0.0", ProtocolVersion: version, Components: []string{"daemon"}}); err != nil {
				return err
			}
		case wire.TypeShutdown:
			return nil
		default:
			if req.Component != "daemon" || req.Method != "workspace_recovery_holds" || !bytes.Equal(req.Params, []byte(`{}`)) {
				return errors.New("unexpected hold inspection request")
			}
			if err := os.WriteFile(trace+".call", []byte(os.Getenv("WEFT_PROJECT_ROOT")), 0600); err != nil { // #nosec G703 -- test-owned fixture path from the parent test's temp dir.
				return err
			}
			if mode == "timeout" {
				continue
			}
			if mode == "binding_change" {
				manifest := filepath.Join(filepath.Dir(store), "plugin.yaml")
				data, err := os.ReadFile(manifest) // #nosec G703 -- test-owned fixture path from the parent test's temp dir.
				if err != nil {
					return err
				}
				data = bytes.Replace(data, []byte("workspace_recovery_holds: v1"), []byte("workspace_recovery_holds: v2"), 1)
				if err := os.WriteFile(manifest, data, 0600); err != nil { // #nosec G703 -- test-owned fixture path from the parent test's temp dir.
					return err
				}
			}
			resp := wire.Response{Type: wire.TypeResponse, RequestID: req.RequestID}
			if mode == "method_error" {
				resp.Error = &wire.ProtocolError{Code: "METHOD_NOT_FOUND", Message: "private-diagnostic-canary"}
			} else {
				resp.Result, err = os.ReadFile(store) // #nosec G703 -- test-owned fixture path from the parent test's temp dir.
				if err != nil {
					return err
				}
			}
			if err := writer.WriteFrame(resp); err != nil {
				return err
			}
		}
	}
}
