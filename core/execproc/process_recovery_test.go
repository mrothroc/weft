//go:build linux || darwin

package execproc

import (
	"bytes"
	"encoding/json"
	"reflect"
	"syscall"
	"testing"
)

func TestRecoveryCensusUsesRetainedObligations(t *testing.T) {
	leader := ProcessIdentity{PID: 4100, Group: 4100, Birth: "leader", Nonce: "launch"}
	child := ProcessIdentity{PID: 4200, Group: 4200, Birth: "child", Nonce: "launch"}
	original := ProcessEvidence{Nonce: "launch", Leader: leader, Owned: []ProcessIdentity{leader, child}, Joined: true}
	facts := ProcessFinishFacts{Uncertainty: "snapshot_unavailable", OutageCount: 2}
	for _, tc := range []struct {
		name    string
		rows    []ProcessIdentity
		success bool
	}{
		{"absent", []ProcessIdentity{}, true},
		{"retained_child", []ProcessIdentity{{PID: 4200, Group: 4200, Birth: "child"}}, false},
		{"birth_mismatch", []ProcessIdentity{{PID: 4200, Group: 4200, Birth: "replacement"}}, false},
		{"mixed", []ProcessIdentity{{PID: 4200, Group: 4300, Birth: "replacement"}, {PID: 4301, Group: 4100, Birth: "group"}}, false},
		{"missing_birth", []ProcessIdentity{{PID: 4200, Group: 4200}}, false},
		{"zombie_child", []ProcessIdentity{{PID: 4200, Group: 4200, Birth: "child", Zombie: true}}, false},
		{"group_obstruction", []ProcessIdentity{{PID: 4300, Group: 4100, Birth: "foreign"}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := copyProcessEvidence(original)
			e, next, err := RecoverProcessEvidence(original, facts, tc.rows, nil)
			if (err == ErrRecoveryBirthConflict) != (tc.name == "birth_mismatch") {
				t.Fatalf("wrong classification: %v", err)
			}
			if tc.success && (err != nil || !e.DrainKnown || !e.Joined || len(e.Owned) != 1 || e.Owned[0] != leader || next.OutageCount != 2) {
				t.Fatalf("complete later proof: evidence=%+v facts=%+v err=%v", e, next, err)
			}
			if !tc.success && e.DrainKnown {
				t.Fatal("incomplete or contradictory census claimed drain")
			}
			if e.Nonce != original.Nonce || !e.Joined || next.OutageCount != facts.OutageCount {
				t.Fatal("census lost original launch identity or outage provenance")
			}
			if tc.name == "retained_child" || tc.name == "birth_mismatch" || tc.name == "missing_birth" || tc.name == "zombie_child" {
				retained := false
				for _, row := range e.Owned {
					if row.PID == child.PID && row.Birth == child.Birth {
						retained = true
					}
				}
				if !retained {
					t.Fatal("present descendant obligation was erased or replaced")
				}
			}
			if (tc.name == "birth_mismatch" || tc.name == "missing_birth") && next.Uncertainty != "sticky" {
				t.Fatal("identity anomaly did not stay sticky")
			}
			// The caller may mutate its returned copy, even after refusal.
			if len(e.Owned) != 0 {
				e.Owned[0].Birth = "changed returned identity"
			}
			if !reflect.DeepEqual(*before, original) {
				t.Fatal("recovery mutated frozen launch evidence")
			}
		})
	}
}

func TestRecoveryCensusRefusesMissingAndStickyHistory(t *testing.T) {
	e := ProcessEvidence{Nonce: "launch", Joined: true, Leader: ProcessIdentity{PID: 4100, Group: 4100, Birth: "leader", Nonce: "launch"}}
	e.Owned = []ProcessIdentity{e.Leader}
	for _, facts := range []ProcessFinishFacts{{}, {Uncertainty: "sticky"}, {Uncertainty: "guessed"}} {
		out, _, err := RecoverProcessEvidence(e, facts, nil, nil)
		if err == nil || out.DrainKnown {
			t.Fatal("missing or sticky history accepted a clean census")
		}
	}
	e.Joined = false
	out, _, err := RecoverProcessEvidence(e, ProcessFinishFacts{Uncertainty: "none"}, nil, nil)
	if err == nil || out.DrainKnown {
		t.Fatal("unjoined launch was census-recoverable")
	}
	e.Joined = true
	out, facts, err := RecoverProcessEvidence(e, ProcessFinishFacts{Uncertainty: "none"}, nil, &CensusSnapshotUnavailableError{Err: syscall.EIO})
	if err == nil || out.DrainKnown || facts.Uncertainty != "snapshot_unavailable" || facts.OutageCount != 1 {
		t.Fatal("whole-table outage lost typed history")
	}
}

func TestRecoveryCensusNotStartedPositiveControl(t *testing.T) {
	e := ProcessEvidence{Nonce: "launch", NotStarted: true, DrainKnown: true}
	out, facts, err := RecoverProcessEvidence(e, ProcessFinishFacts{Uncertainty: "none"}, nil, nil)
	if err != nil || !out.NotStarted || !out.DrainKnown || facts.Uncertainty != "none" {
		t.Fatalf("durable NotStarted proof refused: %+v %+v %v", out, facts, err)
	}
}

func TestRecoveryEvidenceOwnsReturnedStorage(t *testing.T) {
	for _, sampleErr := range []error{nil, syscall.EIO} {
		leader := ProcessIdentity{PID: 4100, Group: 4100, Birth: "leader", Nonce: "launch"}
		ns, retries, late := int64(3), uint64(1), false
		diag := &CensusSampleDiagnostic{Probe: &CensusDiagnostic{Version: 2}, WallToDeadlineNS: &ns, GoroutineStartLatencyNS: &ns, CensusEnterNS: &ns, CensusExitNS: &ns, RetryCount: &retries, ReturnedAfterDeadline: &late}
		original := ProcessEvidence{Nonce: "launch", Joined: true, Leader: leader, Owned: []ProcessIdentity{leader}, InitialSample: diag, PostJoinSample: diag}
		before, err := json.Marshal(original)
		if err != nil {
			t.Fatal(err)
		}
		out, _, _ := RecoverProcessEvidence(original, ProcessFinishFacts{Uncertainty: "none"}, nil, sampleErr)
		out.Owned[0].Birth = "changed"
		for _, d := range []*CensusSampleDiagnostic{out.InitialSample, out.PostJoinSample} {
			d.Probe.Version = 0
			*d.WallToDeadlineNS = 0
			*d.GoroutineStartLatencyNS = 0
			*d.CensusEnterNS = 0
			*d.CensusExitNS = 0
			*d.RetryCount = 0
			*d.ReturnedAfterDeadline = true
		}
		after, err := json.Marshal(original)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(before, after) {
			t.Fatal("recovery mutated frozen launch evidence through returned aliases")
		}
	}
}
