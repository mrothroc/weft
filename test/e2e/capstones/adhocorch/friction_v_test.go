//go:build darwin || linux

package adhocorch

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	wire "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/plugin/hostlifetime"
	"wefthq.dev/weft/internal/worker/runtimepath"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// Run the fixture provider before TestMain can build another host. Delegate
// discovery, gates, task preparation and ordinary effects to the staged owner.
func init() {
	if self, err := os.Executable(); err == nil && filepath.Base(self) == "friction-provider" {
		if err := serveFriction(filepath.Dir(self)); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
}

func serveFriction(dir string) (resultErr error) {
	cmd := exec.Command(filepath.Join(dir, "weft-local"))
	cmd.Stderr = os.Stderr
	if value := os.Getenv(hostlifetime.Env); value != "" {
		fd, e := strconv.Atoi(value)
		if e != nil || fd < 3 {
			return errors.New("invalid lifetime descriptor")
		}
		lifetime := os.NewFile(uintptr(fd), "host-lifetime")
		defer func() { resultErr = errors.Join(resultErr, lifetime.Close()) }()
		cmd.ExtraFiles = []*os.File{lifetime}
		cmd.Env = append(os.Environ(), hostlifetime.Env+"=3")
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err = cmd.Start(); err != nil {
		return err
	}
	var mu sync.Mutex
	write := func(raw []byte) error {
		mu.Lock()
		defer mu.Unlock()
		_, e := fmt.Fprintln(os.Stdout, string(raw))
		return e
	}
	done := make(chan error, 1)
	go func() {
		reader := transport.NewReader(out)
		for {
			raw, e := reader.ReadFrame()
			if e != nil {
				break
			}
			if write(raw) != nil {
				break
			}
		}
		done <- cmd.Wait()
	}()
	forward := func() error {
		reader := transport.NewReader(os.Stdin)
		for {
			raw, e := reader.ReadFrame()
			if errors.Is(e, io.EOF) {
				return nil
			}
			if e != nil {
				return e
			}
			var req transport.Request
			if e = json.Unmarshal(raw, &req); e != nil {
				return e
			}
			if req.Type == transport.TypeRequest && req.Component == "daemon" {
				reply, handled, e := frictionReply(dir, req)
				if e != nil {
					return e
				}
				if handled {
					if reply != nil {
						reply.Type = transport.TypeResponse
						reply.RequestID = req.RequestID
						body, e := json.Marshal(reply)
						if e != nil {
							return e
						}
						if e = write(body); e != nil {
							return e
						}
					}
					continue
				}
			}
			if _, e = fmt.Fprintln(in, string(raw)); e != nil {
				return e
			}
		}
	}
	err = forward()
	_ = in.Close()
	return errors.Join(err, <-done)
}

func frictionReply(dir string, r transport.Request) (*transport.Response, bool, error) {
	switch r.Method {
	case wire.MethodTaskAdhocApply, wire.MethodTaskAdhocReserve, wire.MethodTaskAdhocInspect, wire.MethodTaskAdhocRelease, wire.MethodTaskAdhocCancel:
	default:
		return nil, false, nil
	}
	mode, err := os.ReadFile(filepath.Join(dir, "mode"))
	if err != nil {
		return nil, false, err
	}
	record := func(event string) error {
		f, e := os.OpenFile(filepath.Join(dir, "trace"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
		if e != nil {
			return e
		}
		_, e = fmt.Fprintln(f, string(mode), event)
		return errors.Join(e, f.Close())
	}
	unavailable := &transport.Response{Error: &transport.ProtocolError{Code: transport.ProtocolCodeConflict, Message: "provider unavailable", Details: map[string]any{"error_kind": "adhoc_reference_provider_unavailable"}}}
	if r.Method == wire.MethodTaskAdhocCancel {
		if string(mode) == "late" || string(mode) == "unavailable" {
			return unavailable, true, record("cancel")
		}
		return nil, false, nil
	}
	p, err := wire.DecodeAdhocEffectParams(r.Params)
	if err != nil {
		return nil, false, err
	}
	kind := p.Operation.Kind
	if r.Method == wire.MethodTaskAdhocInspect {
		if string(mode) == "unavailable" {
			return unavailable, true, nil
		}
		if string(mode) != "late" || kind != "complete" {
			return nil, false, nil
		}
		stored, e := os.ReadFile(filepath.Join(dir, "receipt"))
		if errors.Is(e, os.ErrNotExist) {
			return unavailable, true, nil
		}
		if e != nil {
			return nil, false, e
		}
		if _, e = wire.DecodeAdhocEffectResult(stored, p); e != nil {
			return nil, false, e
		}
		return &transport.Response{Result: stored}, true, record("historical")
	}
	if err = record(kind); err != nil {
		return nil, false, err
	}
	switch string(mode) {
	case "claim":
		if kind == "reserve" {
			receipt, e := wire.NewAdhocEffectReceipt(p, "refused", "fixture claim refused")
			if e != nil {
				return nil, false, e
			}
			receipt.RefusalKind = wire.RefusalKindClaimedByOther
			raw, e := json.Marshal(wire.AdhocEffectResult{Version: 2, Receipt: receipt})
			return &transport.Response{Result: raw}, true, e
		}
	case "unavailable":
		if kind == "reserve" {
			return unavailable, true, nil
		}
	case "slow":
		c, e := wire.DecodeAdhocOperationCommand(p.Operation)
		if e != nil {
			return nil, false, e
		}
		if kind == "state" && c.State == "completed" || kind == "progress" && strings.Contains(c.Message, `"workflow_state":"completed"`) || kind == "complete" {
			start := time.Now()
			time.Sleep(2 * time.Second)
			if time.Since(start) < 2*time.Second {
				return nil, false, errors.New("short delay")
			}
			return nil, false, record("delayed " + kind)
		}
	case "late":
		if kind == "complete" {
			// Admission and commit are separated by the test's foreground-exit barrier.
			// No reply, including on cleanup probes, may consume the original slot.
			return nil, true, os.WriteFile(filepath.Join(dir, "pending"), r.Params, 0600)
		}
	}
	return nil, false, nil
}

func TestAdhocFrictionVLifecycle(t *testing.T) {
	f := newAOFixture(t, aoOptions{stock: true, processName: aoStockProcess, title: "ao non-design fixture"})
	f.env = e2eutil.WithoutEnv(f.env, "WEFT_DB")
	aoAttribute(t, f.binary)
	dir := t.TempDir()
	mode := func(value string) { aoWrite(t, filepath.Join(dir, "mode"), value, 0600) }
	mode("short")
	aoWrite(t, filepath.Join(dir, "trace"), "", 0600)
	shadow := filepath.Join(f.root, ".weft", "plugins", "weft-local")
	aoCopyPluginPayload(t, aoMaterializedPluginDir(t, &f), shadow)
	binary := filepath.Join(shadow, "bin", "weft-local")
	real := filepath.Join(dir, "weft-local")
	if err := os.Rename(binary, real); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// The relay and its delegate share a private fixture directory. Only
	// this installed copy of the test binary enters provider mode.
	relay := filepath.Join(dir, "friction-provider")
	executable, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	fixture, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err = errors.Join(fixture.WriteFile("friction-provider", executable, 0700), fixture.Close()); err != nil {
		t.Fatal(err)
	}
	aoWrite(t, binary, "#!/bin/sh\nexec '"+strings.ReplaceAll(relay, "'", "'\\''")+"'\n", 0700)
	aoAssertProjectPlugin(t, &f)
	trace := func() string {
		b, e := os.ReadFile(filepath.Join(dir, "trace"))
		if e != nil {
			t.Fatal(e)
		}
		return string(b)
	}
	require := func(r aoResult, words ...string) {
		t.Helper()
		for _, word := range words {
			if !strings.Contains(r.out+r.stderr, word) {
				t.Fatalf("missing %q: %s", word, r)
			}
		}
	}
	short := f.dispatch(t, "--timeout", "1s")
	require(short, "adhoc_dispatch_timeout_below_gate_limit", "--timeout")
	if short.code != 2 || trace() != "" || f.taskStatus(t) != "todo" {
		t.Fatal(short, trace())
	}
	mode("claim")
	claim := f.dispatch(t)
	require(claim, "claimed_by_other", "claimed by another actor", "weft tasks get", "weft tasks release")
	if claim.code == 0 || trace() != "claim reserve\n" || len(f.witnesses(t)) != 0 {
		t.Fatal(claim, trace())
	}
	mode("unavailable")
	unavailable := f.dispatch(t)
	require(unavailable, "adhoc_reference_provider_unavailable")
	if unavailable.code == 0 || strings.Contains(unavailable.out+unavailable.stderr, "protocol_conflict") {
		t.Fatal(unavailable)
	}
	db := e2eutil.OpenCapstoneDBReadOnly(t, f.daemonDB)
	var cause string
	if err = db.QueryRow("SELECT x.hold_intent FROM adhoc_binding_epochs x JOIN adhoc_task_bindings b USING(binding_id) WHERE b.task_ref=? AND x.hold_intent IS NOT NULL", f.task).Scan(&cause); err != nil || !strings.Contains(cause, "protocol_failure") || strings.Contains(cause, "protocol_conflict") {
		t.Fatalf("hold=%q err=%v", cause, err)
	}
	newTask := func(name string) {
		f.task = e2eutil.StringField(t, f.object(t, "tasks", "create", "--project-id", f.project, "--name", name, "--description", "Implement the fixture result.", "--acceptance-criteria", "The ad hoc orchestration result is recorded and committed"), "id")
	}
	newTask("slow finalization")
	mode("slow")
	slow := f.dispatch(t)
	aoAssertTerminal(t, slow, "completed")
	log := trace()
	if strings.Count(log, "slow delayed ") != 3 || !strings.Contains(log, "slow delayed state\nslow progress\nslow delayed progress\nslow complete\nslow delayed complete\nslow release\n") || strings.Count(log, "slow complete\n") != 1 {
		t.Fatal(log, slow)
	}
	newTask("late finalization")
	mode("late")
	late := f.dispatch(t)
	require(late, "delivery_unconfirmed", "recover-binding")
	if late.code != 8 {
		t.Fatal(late)
	}
	pending, err := os.ReadFile(filepath.Join(dir, "pending"))
	if err != nil {
		t.Fatal(err)
	}
	p, err := wire.DecodeAdhocEffectParams(pending)
	if err != nil {
		t.Fatal(err)
	}
	id := p.Operation.Run.RunID
	require(late, id)
	// Observe closure directly before any second command could repair it.
	check := func(closed bool) {
		t.Helper()
		var phase, opState string
		var absent bool
		e := db.QueryRow(`SELECT b.phase,x.guard_absent,o.state
 FROM adhoc_task_bindings b JOIN adhoc_binding_epochs x USING(binding_id)
 JOIN adhoc_operations o USING(lease_token)
 WHERE b.binding_id=? AND o.operation_id=? AND o.run_id=? AND o.kind='complete'`, p.Operation.BindingID, p.Operation.OperationID, id).Scan(&phase, &absent, &opState)
		if e != nil || absent != closed || (phase == "closed") != closed || closed && opState != "confirmed" || !closed && opState != "uncertain" {
			t.Fatalf("phase=%s guard_absent=%t operation=%s want closed=%t: %v", phase, absent, opState, closed, e)
		}
	}
	check(false)
	receipt, err := wire.NewAdhocEffectReceipt(p, "closing", "")
	if err != nil {
		t.Fatal(err)
	}
	committed, err := json.Marshal(wire.AdhocEffectResult{Version: 2, Historical: true, Receipt: receipt})
	if err != nil {
		t.Fatal(err)
	}
	aoWrite(t, filepath.Join(dir, "receipt"), string(committed), 0600)
	inspected := f.run(t, "run", "inspect", "--root", f.root, "--run-id", id)
	var result struct {
		Confirmed bool `json:"terminal_confirmed"`
		Terminal  struct{ Kind string }
	}
	if json.Unmarshal([]byte(inspected), &result) != nil || !result.Confirmed || result.Terminal.Kind != "complete" {
		t.Fatal(inspected, trace())
	}
	check(true)
	layout, err := runtimepath.Resolve(f.runtime, f.home)
	if err != nil {
		t.Fatal(err)
	}
	v, err := dispatch.ReadRunOutcome(layout, f.root, f.root, id, nil)
	if err != nil || v == nil || v.Code != 0 || v.Provider != "confirmed" || v.Outcome != "completed" {
		t.Fatal(v, err, trace())
	}
	wait := f.run(t, "run", "wait", id, "--root", f.root)
	if !strings.Contains(wait, "outcome=completed") {
		t.Fatal(wait)
	}
	list := f.run(t, "workspace", "recovery-list", "--root", f.root)
	var inventory struct {
		Scan string          `json:"binding_scan"`
		Rows json.RawMessage `json:"retained_bindings"`
	}
	if json.Unmarshal([]byte(list), &inventory) != nil || inventory.Scan != "complete" || len(inventory.Rows) == 0 || bytes.Contains(inventory.Rows, []byte(p.Operation.BindingID)) {
		t.Fatal(list)
	}
	log = trace()
	if strings.Count(log, "late complete\n") != 1 || strings.Count(log, "late historical\n") != 1 || strings.Count(log, "late release\n") != 1 || !strings.HasSuffix(log, "late historical\nlate release\n") {
		t.Fatal(log)
	}
}
