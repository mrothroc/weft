package executor

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func provisionOptionsFixture() (TaskLease, ProvisionOpts) {
	run := RunBinding{RunID: "fixture-run", DispatchedAt: time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC), Placement: "pool", Attempt: 1, Lease: LeaseRef{Token: "token", Generation: "generation"}}
	fleet := FleetGitDescriptor{RepositoryID: "project", SourceEndpointID: "source", SourceRef: "refs/heads/main", BaseOID: strings.Repeat("a", 40), ResultEndpointID: "results", ResultRef: "refs/heads/weft/results/fixture-run/attempt-1-g1"}
	fleetCopy := fleet
	return TaskLease{Run: run, FleetGit: &fleet,
		LeaseToken: "token", LeaseGeneration: "generation", TaskID: "task",
		Contract: TaskContract{
			WorkspaceMode: "tarball", RepoURL: "repo", Branch: "branch",
			WorkspaceURI: "workspace-uri", WorkspaceSHA256: "workspace-sha",
			PatchURI: "patch-uri", PatchSHA256: "patch-sha",
		},
	}, ProvisionOpts{RunID: "fixture-run", Run: run, FleetGit: &fleetCopy,
		Lease: LeaseRef{Token: "token", Generation: "generation"}, TaskID: "task",
		Mode: ModeTarball, RepoURL: "repo", Branch: "branch",
		WorkspaceURI: "workspace-uri", WorkspaceSHA256: "workspace-sha",
		PatchURI: "patch-uri", PatchSHA256: "patch-sha",
	}
}

func TestProvisionOptsFromLeaseCopiesWorkspaceContract(t *testing.T) {
	lease, want := provisionOptionsFixture()
	want.Run.DispatchedAt = want.Run.DispatchedAt.In(time.FixedZone("fixture UTC", 0))
	if got := ProvisionOptsFromLease(lease); !got.Equal(want) {
		t.Errorf("provision options = %#v, want %#v", got, want)
	}
	if got := ProvisionOptsFromLease(TaskLease{}); !got.Equal(ProvisionOpts{}) {
		t.Errorf("zero lease options = %#v, want zero", got)
	}
}

func TestProvisionOptsFromLeaseCoversEveryField(t *testing.T) {
	lease, want := provisionOptionsFixture()
	gotValue, wantValue := reflect.ValueOf(ProvisionOptsFromLease(lease)), reflect.ValueOf(want)
	// Every current field has a non-zero lease-derived expectation. Any future
	// exception must name the field and explain why the builder leaves it unset.
	allowUnset := map[string]string{}
	for name, reason := range allowUnset {
		if _, ok := wantValue.Type().FieldByName(name); !ok || strings.TrimSpace(reason) == "" {
			t.Errorf("invalid unset allowlist entry %q: %q", name, reason)
		}
	}
	for i := 0; i < wantValue.NumField(); i++ {
		name := wantValue.Type().Field(i).Name
		_, allowed := allowUnset[name]
		if wantValue.Field(i).IsZero() {
			if !allowed {
				t.Errorf("ProvisionOpts.%s has no non-zero contract expectation or documented allowance", name)
			}
		} else if allowed {
			t.Errorf("stale unset allowance for mapped ProvisionOpts.%s", name)
		}
		// Prove Equal observes this field before trusting it to compare the
		// projection. Reflection only selects the field to change.
		if !wantValue.Field(i).IsZero() {
			missing := want
			reflect.ValueOf(&missing).Elem().Field(i).SetZero()
			if want.Equal(missing) {
				t.Errorf("ProvisionOpts.Equal ignores %s", name)
			}
		}
		projected := want
		reflect.ValueOf(&projected).Elem().Field(i).Set(gotValue.Field(i))
		if !want.Equal(projected) {
			t.Errorf("ProvisionOpts.%s = %v, want %v", name, gotValue.Field(i).Interface(), wantValue.Field(i).Interface())
		}
	}
}
