package daemonproto

import (
	"encoding/json"
	"testing"
	"time"
)

func TestSchedulerLeaseSemanticValidation(t *testing.T) {
	a := schedulerWireAcquisition()
	valid := SchedulerWorkLease{Version: 1, Acquisition: a, LeaseToken: a.Lease.Token, Item: WorkItem{Key: a.TaskID, Payload: json.RawMessage(`{}`)}, ExpiresAt: time.Now().UTC().Add(time.Minute), Attempt: 1}
	changes := map[string]func(*SchedulerWorkLease){
		"version":    func(p *SchedulerWorkLease) { p.Version = 2 },
		"token":      func(p *SchedulerWorkLease) { p.LeaseToken = "other" },
		"item":       func(p *SchedulerWorkLease) { p.Item.Key = "other" },
		"generation": func(p *SchedulerWorkLease) { p.Acquisition.Lease.Generation = "0" },
		"expiry":     func(p *SchedulerWorkLease) { p.ExpiresAt = time.Time{} },
		"zone":       func(p *SchedulerWorkLease) { p.ExpiresAt = p.ExpiresAt.In(time.FixedZone("offset", 3600)) },
		"attempt":    func(p *SchedulerWorkLease) { p.Attempt = 0 },
	}
	raw, err := json.Marshal(valid)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = DecodeSchedulerWorkLease(raw); err != nil {
		t.Fatal("positive lease", err)
	}
	for name, mutate := range changes {
		t.Run(name, func(t *testing.T) {
			p := valid
			mutate(&p)
			raw, e := json.Marshal(p)
			if e != nil {
				t.Fatal(e)
			}
			if _, e = DecodeSchedulerWorkLease(raw); e == nil {
				t.Fatal("invalid lease admitted")
			}
		})
	}
}

func TestSchedulerCommandDigestBinding(t *testing.T) {
	a := schedulerWireAcquisition()
	n, notes := 20, "opaque"
	command := SchedulerLifecycleCommand{Kind: "progress", Percentage: &n, Notes: &notes}
	digest, err := SchedulerLifecycleCommandDigest(a, command)
	if err != nil {
		t.Fatal(err)
	}
	p := SchedulerLifecycleApplyParams{Version: 1, Acquisition: a, EffectID: "effect", CommandDigest: digest, Command: command}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = DecodeSchedulerLifecycleApplyParams(raw); err != nil {
		t.Fatal(err)
	}
	p.CommandDigest = "0000000000000000000000000000000000000000000000000000000000000000"
	raw, err = json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = DecodeSchedulerLifecycleApplyParams(raw); err == nil {
		t.Fatal("mismatched scheduler digest admitted")
	}
}

func TestSchedulerWorkflowCommandPresence(t *testing.T) {
	a := schedulerWireAcquisition()
	from, state := "", "active"
	p := SchedulerLifecycleApplyParams{Version: 1, Acquisition: a, EffectID: "workflow", Command: SchedulerLifecycleCommand{Kind: "workflow_state", From: &from, State: &state}}
	digest, err := SchedulerLifecycleCommandDigest(a, p.Command)
	if err != nil {
		t.Fatal(err)
	}
	p.CommandDigest = digest
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = DecodeSchedulerLifecycleApplyParams(raw); err != nil {
		t.Fatal("explicit empty from refused", err)
	}
	p.Command.From = nil
	raw, err = json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = DecodeSchedulerLifecycleApplyParams(raw); err == nil {
		t.Fatal("missing workflow origin admitted")
	}
}
