package sqlite

import (
	"fmt"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"

	"context"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestLeaseAuthorityConsumersRefuseMismatches(t *testing.T) {
	for _, tc := range []struct{ name, change string }{
		{"identity", "UPDATE task_queue SET leased_by='other'"},
		{"root", "UPDATE task_queue SET project_root='/other'"},
		{"unscoped-identity", "UPDATE task_queue SET project_root='', leased_by='other'"},
		{"generation", "UPDATE task_queue SET lease_generation=2"},
		{"expiry", "UPDATE task_queue SET lease_expires_at='2040-01-02T03:04:05.000000000Z'"},
		{"status", "UPDATE task_queue SET status='completed'"},
	} {
		for _, operation := range []string{"check", "renew", "decline", "mutation", "rebind", "checkpoint"} {
			t.Run(tc.name+"/"+operation, func(t *testing.T) {
				s := newTestStore(t)
				l := NewSQLiteTaskLeaserWithProjectRoot(s.DB(), "holder", "/root", []string{"codex", "engine"})
				now := time.Date(2040, 1, 2, 3, 4, 5, 0, time.UTC)
				if err := l.ConfigureLeaseClock(time.Second, func() time.Time { return now }); err != nil {
					t.Fatal(err)
				}
				if err := l.Enqueue(t.Context(), QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: "task", ProjectRoot: "/root", RawPayload: []byte(`{"required_engine":"engine"}`)}); err != nil {
					t.Fatal(err)
				}
				grant, err := l.LeaseTask(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				ref := executor.LeaseRef{Token: grant.RowID, Generation: grant.LeaseGeneration}
				cp := executor.BuildGateCheckpoint(executor.GateCheckpointParams{TaskID: "task", LeaseToken: ref.Token, LeaseGeneration: ref.Generation, ExecutionID: "execution", WorkspacePath: t.TempDir(), GateNames: []string{"inspect"}})
				if err := NewSQLiteCheckpointStore(s.DB()).SaveCheckpoint(t.Context(), cp); err != nil {
					t.Fatal(err)
				}
				if reason, err := l.CheckLeaseRef(t.Context(), ref); err != nil || reason != "" {
					t.Fatalf("positive authority refused: %s %v", reason, err)
				}
				if _, err := s.DB().Exec(tc.change); err != nil {
					t.Fatal(err)
				}
				switch operation {
				case "rebind":
					if _, _, err := l.RebindLease(t.Context(), ref, "execution"); err == nil {
						t.Fatal("unauthorized authority admitted by rebind")
					}
				case "checkpoint":
					bound := executor.WithLeaseBinding(t.Context(), executor.LeaseBinding{TaskID: "task", ExecutionID: "execution", Lease: ref})
					if err := NewLeaseCheckpointStore(l).SaveCheckpoint(bound, cp); err == nil {
						t.Fatal("unauthorized authority admitted by checkpoint")
					}
				case "mutation":
					bound := executor.WithLeaseBinding(t.Context(), executor.LeaseBinding{TaskID: "task", ExecutionID: "execution", Lease: ref})
					if err := l.WithLeaseMutation(bound, s, false, func(context.Context, storage.Store) error { return nil }); err == nil {
						t.Fatal("unauthorized authority admitted by transactional mutation")
					}
				case "check":
					reason, err := l.CheckLeaseRef(t.Context(), ref)
					if err == nil && reason == "" {
						t.Fatal("unauthorized authority admitted by check")
					}
				case "renew":
					if _, err := l.RenewLease(t.Context(), ref); err == nil {
						t.Fatal("unauthorized authority admitted by renewal")
					}
				case "decline":
					if err := l.DeclineLease(t.Context(), ref); err == nil {
						t.Fatal("unauthorized authority admitted by decline")
					}
				}
			})
		}
	}
}

func TestLeaseAuthorityPredicateSingleDefinition(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	sources := map[string]string{}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		raw, err := os.ReadFile(entry.Name())
		if err != nil {
			t.Fatal(err)
		}
		sources[entry.Name()] = string(raw)
	}
	if err := authoritySourceGuard(sources); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile("queue_authority.go")
	if err != nil {
		t.Fatal("missing shared authority definition: ", err)
	}
	if strings.Count(string(body), "func leaseAuthorityPredicate(") != 1 {
		t.Fatal("shared authority definition is not unique")
	}
	if strings.Count(string(body), "leaseLivenessPredicate(") != 2 {
		t.Fatal("authority does not consume the single liveness definition")
	}
	consumers, err := os.ReadFile("queue_renewal.go")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(consumers), "boundLeaseAuthorityPredicate(") != 3 {
		t.Fatal("renewal/decline/ref check do not share authority predicate")
	}
	for _, filename := range []string{"queue_resume.go", "queue_mutation.go"} {
		source, err := os.ReadFile(filename)
		if err != nil || !strings.Contains(string(source), "boundLeaseAuthorityPredicate(") {
			t.Fatal("active resolver does not consume shared predicate:", filename, err)
		}
	}
	if strings.Contains(string(consumers), "AND leased_by=?") {
		t.Fatal("second active authority SQL copy")
	}
}

func authoritySourceGuard(sources map[string]string) error {
	definitions, livenessDefinitions := 0, 0
	definition := regexp.MustCompile(`func\s+leaseAuthorityPredicate\s*\(`)
	livenessDefinition := regexp.MustCompile(`func\s+leaseLivenessPredicate\s*\(`)
	leasedStatus := regexp.MustCompile(`status\s*=\s*'leased'`)
	generation := regexp.MustCompile(`lease_generation\s*=\s*\?`)
	owner := regexp.MustCompile(`leased_by\s*=\s*\?`)
	for name, body := range sources {
		definitions += len(definition.FindAllString(body, -1))
		livenessDefinitions += len(livenessDefinition.FindAllString(body, -1))
		activeBody := regexp.MustCompile("`[^`]*`").ReplaceAllStringFunc(body, func(sql string) string {
			if strings.Contains(sql, "status IN ('completed','failed')") {
				return ""
			}
			return sql
		})
		if name != "queue_authority.go" && generation.MatchString(activeBody) && (owner.MatchString(activeBody) || leasedStatus.MatchString(activeBody)) {
			return fmt.Errorf("second active authority SQL copy in %s", name)
		}
	}
	if definitions != 1 {
		return fmt.Errorf("expected one active authority definition, got %d", definitions)
	}
	if livenessDefinitions != 1 {
		return fmt.Errorf("expected one active liveness definition, got %d", livenessDefinitions)
	}
	return nil
}

func TestLeaseAuthorityGuardRejectsSecondCopy(t *testing.T) {
	sources := map[string]string{"queue_authority.go": "func leaseAuthorityPredicate(ref executor.LeaseRef) {}\nfunc leaseLivenessPredicate() {}", "second.go": "WHERE lease_generation=? AND leased_by=?"}
	if err := authoritySourceGuard(sources); err == nil || !strings.Contains(err.Error(), "second active authority SQL copy") {
		t.Fatalf("single-definition guard missed a second active authority SQL copy: %v", err)
	}
}

func TestLeaseLivenessGuardRejectsSecondCopy(t *testing.T) {
	for _, tc := range []struct{ name, copy string }{
		{"ownerless-clause", "WHERE status='leased' AND lease_generation=?"},
		{"duplicate-definition", "func leaseLivenessPredicate() {}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sources := map[string]string{
				"queue_authority.go": "func leaseAuthorityPredicate() {}\nfunc leaseLivenessPredicate() {}",
				"second.go":          tc.copy,
			}
			if err := authoritySourceGuard(sources); err == nil {
				t.Fatal("single-definition guard missed a second liveness copy")
			}
		})
	}
}

func TestLeaseLivenessPredicate(t *testing.T) {
	for _, tc := range []struct {
		name, change, root string
		wrongToken         bool
		live, authority    bool
	}{
		{name: "holder", root: "/root", live: true, authority: true},
		{name: "any-owner", change: "UPDATE task_queue SET leased_by='other'", root: "/root", live: true},
		{name: "terminal-null-expiry", change: "UPDATE task_queue SET status='completed', lease_expires_at=NULL", root: "/root"},
		{name: "reaped-null-expiry", change: "UPDATE task_queue SET status='failed', lease_expires_at=NULL", root: "/root"},
		{name: "leased-null-expiry", change: "UPDATE task_queue SET lease_expires_at=NULL", root: "/root"},
		{name: "expired", change: "UPDATE task_queue SET lease_expires_at='2040-01-02T03:04:04.000000000Z'", root: "/root"},
		{name: "expiry-equal-now", change: "UPDATE task_queue SET lease_expires_at='2040-01-02T03:04:05.000000000Z'", root: "/root"},
		{name: "generation", change: "UPDATE task_queue SET lease_generation=2", root: "/root"},
		{name: "token", wrongToken: true, root: "/root"},
		{name: "status", change: "UPDATE task_queue SET status='pending'", root: "/root"},
		{name: "root", change: "UPDATE task_queue SET project_root='/other'", root: "/root"},
		{name: "rooted-unscoped", change: "UPDATE task_queue SET project_root=''", root: "/root", live: true, authority: true},
		{name: "unrooted-scoped", change: "UPDATE task_queue SET project_root='/other'", live: true, authority: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestStore(t)
			l := NewSQLiteTaskLeaserWithProjectRoot(s.DB(), "holder", "/root", []string{"codex", "engine"})
			now := time.Date(2040, 1, 2, 3, 4, 5, 0, time.UTC)
			if err := l.ConfigureLeaseClock(time.Second, func() time.Time { return now }); err != nil {
				t.Fatal(err)
			}
			if err := l.Enqueue(t.Context(), QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: "task", ProjectRoot: "/root", RawPayload: []byte(`{"required_engine":"engine"}`)}); err != nil {
				t.Fatal(err)
			}
			grant, err := l.LeaseTask(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			ref := executor.LeaseRef{Token: grant.RowID, Generation: grant.LeaseGeneration}
			generation, err := parseLeaseGeneration(ref)
			if err != nil {
				t.Fatal(err)
			}
			if tc.wrongToken {
				ref.Token = "another-row"
			}
			if tc.change != "" {
				if _, err := s.DB().ExecContext(t.Context(), tc.change); err != nil {
					t.Fatal(err)
				}
			}
			tx, err := s.DB().BeginTx(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback() }()
			liveSQL, liveArgs := leaseLivenessPredicate(ref, generation, tc.root, now)
			authoritySQL, authorityArgs := leaseAuthorityPredicate(ref, generation, "holder", tc.root, now)
			for _, check := range []struct {
				name, sql string
				args      []any
				want      bool
			}{
				{"liveness", liveSQL, liveArgs, tc.live},
				{"authority", authoritySQL, authorityArgs, tc.authority},
			} {
				var count int
				if err := tx.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM task_queue WHERE "+check.sql, check.args...).Scan(&count); err != nil {
					t.Fatal(err)
				}
				if (count == 1) != check.want {
					t.Errorf("%s matched %d rows, want match=%t", check.name, count, check.want)
				}
			}
		})
	}
}

func TestLeasePredicateArgumentOrder(t *testing.T) {
	ref := executor.LeaseRef{Token: "token", Generation: "7"}
	now := time.Date(2040, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, root := range []string{"", "/root"} {
		t.Run("root="+root, func(t *testing.T) {
			_, liveArgs := leaseLivenessPredicate(ref, 7, root, now)
			want := []any{ref.Token, int64(7), timefmt.Format(now)}
			if root != "" {
				want = append(want, root)
			}
			if !reflect.DeepEqual(liveArgs, want) {
				t.Fatalf("liveness args=%v, want %v", liveArgs, want)
			}
			_, authorityArgs := leaseAuthorityPredicate(ref, 7, "holder", root, now)
			want = append(want, "holder")
			if !reflect.DeepEqual(authorityArgs, want) {
				t.Fatalf("authority args=%v, want %v", authorityArgs, want)
			}
		})
	}
}

func TestLeaseAuthorityGuardAcceptsSharedDefinitions(t *testing.T) {
	sources := map[string]string{
		"queue_authority.go": "func leaseAuthorityPredicate() {}\nfunc leaseLivenessPredicate() {}",
		"queue_mutation.go":  "`id=? AND lease_generation=? AND leased_by=? AND status IN ('completed','failed')`",
	}
	if err := authoritySourceGuard(sources); err != nil {
		t.Fatal(err)
	}
}
