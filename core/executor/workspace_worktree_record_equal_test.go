package executor

import (
	"reflect"
	"testing"
	"time"
)

func requireEqualCoversEveryField[T any](t *testing.T, want T, equal func(*T, *T) bool) {
	t.Helper()
	value := reflect.ValueOf(want)
	for i := 0; i < value.NumField(); i++ {
		name := value.Type().Field(i).Name
		if value.Field(i).IsZero() {
			t.Errorf("%s.%s has no non-zero fixture value", value.Type(), name)
			continue
		}
		missing := want
		reflect.ValueOf(&missing).Elem().Field(i).SetZero()
		if equal(&want, &missing) || equal(&missing, &want) {
			t.Errorf("%s.Equal ignores %s", value.Type(), name)
		}
	}
}

func fleetPublicationIntentEqualityFixture() fleetPublicationIntent {
	lease, _ := provisionOptionsFixture()
	intent := fleetPublicationIntent{
		Run: lease.Run, Descriptor: *lease.FleetGit, EndpointDigest: "endpoint-digest",
		HeadOID: "head", BaseOID: lease.FleetGit.BaseOID, CreateReceipt: true,
		Failure:     &fleetPublicationFailure{Code: FleetGitPushFailed, Phase: "push"},
		DrainProven: true, TerminalConfirmed: true,
	}
	result := intent.result()
	intent.Declared = &result
	return intent
}

func TestFleetPublicationIntentEqualCoversEveryField(t *testing.T) {
	requireEqualCoversEveryField(t, fleetPublicationIntentEqualityFixture(), (*fleetPublicationIntent).Equal)
}

func TestFleetPublicationIntentEqualComparesRunIdentityAndOptionalEvidence(t *testing.T) {
	intent, copy := fleetPublicationIntentEqualityFixture(), fleetPublicationIntentEqualityFixture()
	copy.Run.DispatchedAt = copy.Run.DispatchedAt.In(time.FixedZone("fixture UTC", 0))
	if !intent.Equal(&copy) {
		t.Fatal("equivalent run identity and separately allocated evidence compare unequal")
	}
	copy.Declared.HeadOID = "different head"
	if intent.Equal(&copy) {
		t.Error("changed declared result compares equal")
	}
	copy.Declared.HeadOID = intent.Declared.HeadOID
	copy.Failure.Code = FleetGitResultRefRefused
	if intent.Equal(&copy) {
		t.Error("changed publication failure compares equal")
	}
	var absent *fleetPublicationIntent
	if !absent.Equal(nil) || absent.Equal(&fleetPublicationIntent{}) || (&fleetPublicationIntent{}).Equal(nil) {
		t.Error("nil intent must compare equal only to nil")
	}
}

func worktreeRecordEqualityFixture() WorktreeRecord {
	intent := fleetPublicationIntentEqualityFixture()
	recordedAt := time.Date(2026, time.January, 2, 3, 4, 5, 0, time.FixedZone("", 4*60*60+30*60))
	return WorktreeRecord{
		PrivateStore: true, ExecutionID: "execution", StoreID: "store",
		FleetPublication: &intent, FleetRetentionReason: fleetClearancePending,
		ExternalEffect: &ExternalEffectRecord{Scope: ExternalEffectScope, Status: "unstarted"},
		RunID:          intent.Run.RunID, Version: WorktreeRecordVersion, WorkspaceID: "workspace",
		RootDir: "/workspace/tree", CommonDir: "/repo/.git", BaseCommit: intent.BaseOID, Branch: "branch",
		CreatedAt: recordedAt, State: worktreeRecordReady,
		LeaseToken: intent.Run.Lease.Token, LeaseGeneration: intent.Run.Lease.Generation,
		TaskID: "task", SourceRoot: "/repo", HeartbeatInterval: time.Second,
		LastRenewalServerTime: recordedAt.Add(time.Second), RecoveryDisposition: WorktreeInspectionOnly,
		RecoveryCause: "recovery-cause", EntryClosed: true, OwnerVerifiedPreEntry: &intent.Run.Lease,
		LeaseBranchRetentionReason: leaseBranchHeadMoved,
	}
}

func TestWorktreeRecordEqualCoversEveryField(t *testing.T) {
	requireEqualCoversEveryField(t, worktreeRecordEqualityFixture(), (*WorktreeRecord).Equal)
}

func TestWorktreeRecordEqualComparesSnapshotAndOptionalEvidence(t *testing.T) {
	record, copy := worktreeRecordEqualityFixture(), worktreeRecordEqualityFixture()
	copy.FleetPublication.Run.DispatchedAt = copy.FleetPublication.Run.DispatchedAt.In(time.FixedZone("fixture UTC", 0))
	if !record.Equal(&copy) {
		t.Fatal("separate copies of the same record compare unequal")
	}
	copy.CreatedAt = copy.CreatedAt.UTC()
	if record.Equal(&copy) {
		t.Error("changed timestamp representation compares equal")
	}
	copy.CreatedAt = record.CreatedAt
	copy.ExternalEffect.Status = "pending"
	if record.Equal(&copy) {
		t.Error("changed external-effect evidence compares equal")
	}
	copy.ExternalEffect.Status = record.ExternalEffect.Status
	copy.OwnerVerifiedPreEntry = &LeaseRef{Token: record.OwnerVerifiedPreEntry.Token, Generation: "different generation"}
	if record.Equal(&copy) {
		t.Error("changed pre-entry evidence compares equal")
	}
	var absent *WorktreeRecord
	if !absent.Equal(nil) || absent.Equal(&WorktreeRecord{}) || (&WorktreeRecord{}).Equal(nil) {
		t.Error("nil record must compare equal only to nil")
	}
}
