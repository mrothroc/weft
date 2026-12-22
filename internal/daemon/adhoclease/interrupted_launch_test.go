package adhoclease

import (
	"database/sql"
	"encoding/json"
	"errors"
	"testing"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/internal/procidentity"
)

func TestInterruptedLaunchProofMatrix(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(schema); err != nil {
		t.Fatal(err)
	}
	leader := legacyLeader
	leader.ParentPID = legacyRunner.PID
	raw, err := json.Marshal([]execproc.ProcessIdentity{leader})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO adhoc_execution_drains(execution_id,lease_token,runner_pid,runner_start_identity,phase,owned_processes,updated_at)
 VALUES(?,'',?,?,'running',?,'now')`, leader.Nonce, legacyRunner.PID, legacyRunner.Birth, raw); err != nil {
		t.Fatal(err)
	}
	owner := dispatcherIdentity{PID: legacyRunner.PID, Birth: legacyRunner.Birth}
	other := execproc.ProcessIdentity{PID: 900, ParentPID: 1, Group: 900, Birth: leader.Birth}
	check := func(row execproc.ProcessIdentity, proof string) (RecoveryObservation, error) {
		obs := RecoveryObservation{Proof: proof, dispatcher: owner}
		var c recoveryCensus
		c.table.Processes = []procidentity.NativeProcess{{Process: row}}
		err := inspectBindingDrains(t.Context(), db, Grant{}, c, &obs)
		return obs, err
	}
	if obs, err := check(other, proofDispatcherIdentity); err != nil || len(obs.BindingOnly) != 1 || obs.BindingOnly[0].Leader != leader || len(obs.Recovered) != 0 || len(obs.Waived) != 0 {
		t.Fatalf("absence: %+v %v", obs, err)
	}
	if _, err := check(other, proofLegacyAttested); !errors.Is(err, ErrBindingDrainUnproven) {
		t.Fatal("legacy accepted", err)
	}
	for name, change := range map[string]func(*execproc.ProcessIdentity){
		"group":      func(p *execproc.ProcessIdentity) { p.Group = leader.Group },
		"child":      func(p *execproc.ProcessIdentity) { p.ParentPID = leader.PID },
		"reuse":      func(p *execproc.ProcessIdentity) { p.PID = leader.PID; p.Birth = legacyRunner.Birth },
		"zombie":     func(p *execproc.ProcessIdentity) { p.Group = leader.Group; p.Zombie = true },
		"unreadable": func(p *execproc.ProcessIdentity) { p.Birth = "" },
	} {
		t.Run(name, func(t *testing.T) {
			p := other
			change(&p)
			if _, err := check(p, proofDispatcherIdentity); !errors.Is(err, ErrBindingDrainUnproven) {
				t.Fatalf("obstructed census admitted or wrong refusal: %v", err)
			}
		})
	}
	for _, mutation := range []string{"phase='launch_pending'", "phase='draining'", "drain_receipt=x''", "runner_pid=123", "runner_start_identity='invalid'", "owned_processes=NULL", "owned_processes='[]'", "execution_id='different'"} {
		t.Run(mutation, func(t *testing.T) {
			if _, err := db.Exec("SAVEPOINT fixture"); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if _, err := db.Exec("ROLLBACK TO fixture; RELEASE fixture"); err != nil {
					t.Fatal(err)
				}
			}()
			if _, err := db.Exec("UPDATE adhoc_execution_drains SET " + mutation); err != nil {
				t.Fatal(err)
			}
			if _, err := check(other, proofDispatcherIdentity); !errors.Is(err, ErrBindingDrainUnproven) {
				t.Fatal(err)
			}
		})
	}

	// Even a previously completed sibling names a group that the interrupted
	// attempt must not ignore.
	prior := other
	prior.Nonce = "earlier"
	receipt, err := json.Marshal(execproc.ProcessEvidence{Nonce: prior.Nonce, Leader: prior, Joined: true, DrainKnown: true, Owned: []execproc.ProcessIdentity{prior}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO adhoc_execution_drains(execution_id,lease_token,runner_pid,runner_start_identity,phase,drain_receipt,updated_at)
 VALUES(?,'',?,?,'drained',?,'now')`, prior.Nonce, legacyRunner.PID, legacyRunner.Birth, receipt); err != nil {
		t.Fatal(err)
	}
	other.PID++
	if _, err := check(other, proofDispatcherIdentity); !errors.Is(err, ErrBindingDrainUnproven) {
		t.Fatalf("live sibling group: %v", err)
	}
	other.Group = other.PID
	if _, err := check(other, proofDispatcherIdentity); err != nil {
		t.Fatalf("absent sibling group: %v", err)
	}
}

func TestInterruptedLaunchProofIsBindingOnly(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(schema); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO adhoc_execution_drains(execution_id,lease_token,runner_pid,runner_start_identity,phase,updated_at)
 VALUES('launch','',42,'birth','running','now');
 INSERT INTO adhoc_operations(operation_id,lease_token,run_id,attempt,generation,kind,request_digest,payload,state,created_at)
 VALUES('obs','','run',1,1,'recovery_observation','digest','{"value":{"binding_only_drains":[{"leader":{"nonce":"launch"}}]}}','confirmed','now')`); err != nil {
		t.Fatal(err)
	}
	if err := recoveryReadyExcept(t.Context(), db, Grant{}, Operation{}, nil); !errors.Is(err, ErrConflict) {
		t.Fatalf("generic recovery: %v", err)
	}
	for _, strict := range []bool{false, true} {
		var count int
		if err := db.QueryRow("SELECT count(*) FROM adhoc_execution_drains d WHERE " + unresolvedDrainWhere(strict)).Scan(&count); err != nil || count != 1 {
			t.Fatalf("strict=%v unresolved=%d err=%v", strict, count, err)
		}
	}
}
