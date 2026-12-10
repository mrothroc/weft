package sqlite

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/core/worker"
)

func TestRenewalLegacyRootAndMalformedRefusalOrdering(t *testing.T) {
	store, _ := NewRenewalTraceStoreForTest(t, t.TempDir())
	leaser := NewSQLiteTaskLeaserWithProjectRoot(store.DB(), "holder", "/admitted", []string{"codex", "engine"})
	expiry := timefmt.Format(time.Now().UTC().Add(time.Hour))
	for _, row := range []struct{ id, root string }{{"legacy-admitted", "/admitted"}, {"legacy-foreign", "/foreign"}} {
		if _, err := store.DB().Exec(`INSERT INTO task_queue(id,task_id,task_spec,status,leased_by,lease_generation,lease_expires_at,project_root) VALUES(?, 'subject','{"required_engine":"engine"}','leased','holder',7,?,?)`, row.id, expiry, row.root); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name, token, generation string
		identity                bool
		reason                  executor.LeaseLossReason
	}{
		{"legacy", "legacy-admitted", "7", true, executor.LeaseLossRenewalRefused},
		{"legacy-before-malformed", "legacy-admitted", "bad", true, executor.LeaseLossRenewalRefused},
		{"foreign-legacy", "legacy-foreign", "7", false, executor.LeaseLossOwnerMismatch},
		{"foreign-before-malformed", "legacy-foreign", "bad", false, executor.LeaseLossRenewalRefused},
		{"legacy-before-noncanonical", "legacy-admitted", "07", true, executor.LeaseLossRenewalRefused},
		{"foreign-noncanonical", "legacy-foreign", "07", false, executor.LeaseLossRenewalRefused},
		{"missing-malformed", "missing", "bad", false, executor.LeaseLossRenewalRefused},
		{"missing-valid", "missing", "7", false, executor.LeaseLossNotFound},
		{"empty-token", "", "7", false, executor.LeaseLossRenewalRefused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ref := executor.LeaseRef{Token: tc.token, Generation: tc.generation}
			reason, checkErr := leaser.CheckLeaseRef(t.Context(), ref)
			if reason != tc.reason {
				t.Fatalf("check reason=%s want=%s", reason, tc.reason)
			}
			_, renewErr := leaser.RenewLease(t.Context(), ref)
			for _, err := range []error{checkErr, renewErr} {
				var identity *RunIdentityRequiredError
				if got := errors.As(err, &identity); got != tc.identity {
					t.Fatalf("legacy diagnosis=%t want=%t err=%v", got, tc.identity, err)
				}
				if tc.identity && (identity.TaskID != "subject" || identity.LeaseID != worker.LeaseID(executor.LeaseRef{Token: tc.token, Generation: "7"}) || strings.Contains(err.Error(), tc.token) || identity.Reason() != "run_identity_required" || !strings.Contains(err.Error(), "new dispatch")) {
					t.Fatalf("unusable legacy diagnosis: %v", err)
				}
			}
			if !tc.identity {
				if checkErr != nil {
					t.Fatalf("unexpected check error: %v", checkErr)
				}
				var lost *executor.LeaseLostError
				if !errors.As(renewErr, &lost) || lost.Loss.Reason != tc.reason {
					t.Fatalf("renewal reason=%v want=%s", renewErr, tc.reason)
				}
			}
		})
	}
}

func TestRenewalFailurePhaseDoesNotLogBearer(t *testing.T) {
	for _, kind := range []string{"authority_read", "renewal_update"} {
		t.Run(kind, func(t *testing.T) {
			leaser, grant, trace := tracedRenewalGrant(t)
			var logs bytes.Buffer
			leaser.logger = slog.New(slog.NewTextHandler(&logs, nil))
			cause := errors.New("private driver detail " + grant.Run.Lease.Token)
			trace.Reset(func(_ context.Context, query string) error {
				if RenewalStatementKind(query) == kind {
					return cause
				}
				return nil
			})
			ctx := renewalGrantContext(t.Context(), grant)
			var err error
			if kind == "authority_read" {
				_, err = leaser.CheckLeaseRef(ctx, grant.Run.Lease)
			} else {
				_, err = leaser.RenewLease(ctx, grant.Run.Lease)
			}
			if !errors.Is(err, cause) {
				t.Fatalf("underlying cause lost: %v", err)
			}
			if !strings.Contains(logs.String(), "phase="+kind) {
				t.Fatalf("failing phase not observable: %s", logs.String())
			}
			if strings.Contains(err.Error(), grant.Run.Lease.Token) {
				t.Fatal("storage error exposed bearer")
			}
			if strings.Contains(logs.String(), grant.Run.Lease.Token) {
				t.Fatal("storage failure log exposed bearer")
			}
		})
	}
}
