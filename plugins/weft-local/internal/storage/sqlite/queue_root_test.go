package sqlite

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestQueueLeaseAcrossSymlinkRoots(t *testing.T) {
	physical, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "checkout")
	if err := os.Symlink(physical, alias); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, enqueue, worker string
		legacy                bool
	}{
		{"alias_to_physical", alias, physical, false},
		{"physical_to_alias", physical, alias, false},
		{"legacy_alias_to_physical", alias, physical, true},
		{"legacy_alias_to_alias", alias, alias, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestStore(t)
			leaser := NewSQLiteTaskLeaserWithProjectRoot(s.db, "worker", tc.worker, []string{"engine"})
			run := poolidentity.Admission()
			task := QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: run, TaskID: "task", ProjectRoot: tc.enqueue, RawPayload: []byte(`{"required_engine":"engine"}`)}
			if err := leaser.Enqueue(t.Context(), task); err != nil {
				t.Fatal(err)
			}
			if tc.legacy {
				if _, err := s.db.ExecContext(t.Context(), "UPDATE task_queue SET project_root=? WHERE run_id=?", alias, run.RunID); err != nil {
					t.Fatal(err)
				}
			}
			count, err := leaser.PendingMismatchedProjectRoots(t.Context())
			if err != nil || count != 0 {
				t.Errorf("pending root mismatch count = %d, %v", count, err)
			}
			grant, err := leaser.LeaseTask(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if grant.Run.RunID != run.RunID {
				t.Fatalf("leased run %q, want %q", grant.Run.RunID, run.RunID)
			}
			if err := leaser.UpdateStatus(t.Context(), grant.LeaseToken, queueStatusCompleted); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func leaseRootSourceGuard(sources map[string]string) error {
	definitions := 0
	rootClause := regexp.MustCompile(`\bproject_root\s*(?:[=!<>]|(?i:IS\b|IN\b))`)
	consumers := map[string]bool{"LeaseTask": false, "LeaseTaskPrepared": false, "acquirePrepared": false, "LeaseTaskPreparedVersion": false, "acquirePreparedVersion": false, "leaseLivenessPredicate": false, "WithLeaseMutation": false}
	for filename, source := range sources {
		file, err := parser.ParseFile(token.NewFileSet(), filename, source, 0)
		if err != nil {
			return err
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			if fn.Name.Name == "leaseRootAdmission" {
				definitions++
			}
			if _, ok := consumers[fn.Name.Name]; !ok {
				continue
			}
			target := "leaseRootAdmission"
			if fn.Name.Name == "LeaseTask" || fn.Name.Name == "LeaseTaskPrepared" {
				target = "acquirePrepared"
			}
			if fn.Name.Name == "acquirePrepared" || fn.Name.Name == "LeaseTaskPreparedVersion" {
				target = "acquirePreparedVersion"
			}
			calls := 0
			localPolicy := false
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if call, ok := n.(*ast.CallExpr); ok {
					switch callee := call.Fun.(type) {
					case *ast.Ident:
						if callee.Name == target {
							calls++
						}
					case *ast.SelectorExpr:
						if callee.Sel.Name == target {
							calls++
						}
					}
				}
				if literal, ok := n.(*ast.BasicLit); ok && literal.Kind == token.STRING {
					value, err := strconv.Unquote(literal.Value)
					if err == nil && rootClause.MatchString(value) {
						localPolicy = true
					}
				}
				// Fragment-presence composition is legal; branching on the caller's
				// registration root at these sites is a second admission definition.
				if conditional, ok := n.(*ast.IfStmt); ok {
					ast.Inspect(conditional.Cond, func(n ast.Node) bool {
						if id, ok := n.(*ast.Ident); ok && (id.Name == "projectRoot" || id.Name == "root") {
							localPolicy = true
						}
						return true
					})
				}
				return true
			})
			if calls != 1 || localPolicy {
				return fmt.Errorf("root admission site %s has local policy or lacks one shared call", fn.Name.Name)
			}
			consumers[fn.Name.Name] = true
		}
	}
	if definitions != 1 {
		return fmt.Errorf("expected one root admission definition, got %d", definitions)
	}
	for name, found := range consumers {
		if !found {
			return fmt.Errorf("missing root admission consumer %s", name)
		}
	}
	return nil
}

func TestLeaseRootAdmissionSingleDefinition(t *testing.T) {
	sources := map[string]string{}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".go") && !strings.HasSuffix(entry.Name(), "_test.go") {
			data, err := os.ReadFile(entry.Name())
			if err != nil {
				t.Fatal(err)
			}
			sources[entry.Name()] = string(data)
		}
	}
	if err = leaseRootSourceGuard(sources); err != nil {
		t.Fatal(err)
	}
	// Positive-control both discovery and rejection using independently parsed
	// copies. Each consumer must reject its own local clause, not only copies
	// in the definition's file.
	for _, site := range []struct{ file, old string }{{"queue.go", "l.acquirePrepared(ctx, nil, nil)"}, {"queue_prepared.go", "l.acquirePrepared(ctx, store, prepare)"}, {"queue_prepared.go", "leaseRootAdmission(l.queueRoot)"}, {"queue_authority.go", "leaseRootAdmission(root)"}, {"queue_mutation.go", "leaseRootAdmission(l.queueRoot)"}} {
		t.Run(site.file, func(t *testing.T) {
			clone := map[string]string{}
			for k, v := range sources {
				clone[k] = v
			}
			if strings.Count(clone[site.file], site.old) != 1 {
				t.Fatal("root guard positive control missed known consumer")
			}
			// A retained shared call plus a local override must fail too.
			override := map[string]string{}
			for k, v := range sources {
				override[k] = v
			}
			override[site.file] = strings.Replace(override[site.file], site.old, site.old+`; _ = "project_root=''"`, 1)
			if err := leaseRootSourceGuard(override); err == nil {
				t.Fatal("root guard missed local override after shared call")
			}
			clone[site.file] = strings.Replace(clone[site.file], site.old, `localRootCopy("project_root=?")`, 1)
			if err := leaseRootSourceGuard(clone); err == nil {
				t.Fatal("root guard missed consumer-local admission copy")
			}
		})
	}
	duplicate := map[string]string{}
	for k, v := range sources {
		duplicate[k] = v
	}
	duplicate["second.go"] = "package sqlite; func leaseRootAdmission(root string) {}"
	if err = leaseRootSourceGuard(duplicate); err == nil {
		t.Fatal("root guard missed duplicate builder")
	}
}

func TestDeclineLeaseEvictsOnlyMatchingGeneration(t *testing.T) {
	for _, mode := range []string{"success", "refused", "unavailable", "cached-successor"} {
		t.Run(mode, func(t *testing.T) {
			s := newTestStore(t)
			l := NewSQLiteTaskLeaser(s.DB(), "holder", []string{"codex", "engine"})
			if err := l.Enqueue(t.Context(), QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: "task", RawPayload: []byte(`{"required_engine":"engine"}`)}); err != nil {
				t.Fatal(err)
			}
			grant, err := l.LeaseTask(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			ref := executor.LeaseRef{Token: grant.RowID, Generation: grant.LeaseGeneration}
			if mode == "refused" {
				ref.Generation = "2"
			}
			if mode == "unavailable" {
				if err = s.DB().Close(); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "cached-successor" {
				l.mu.Lock()
				l.activeRows[ref.Token] = "2"
				l.mu.Unlock()
			}
			err = l.DeclineLease(t.Context(), ref)
			if (mode == "success" || mode == "cached-successor") && err != nil {
				t.Fatal(err)
			}
			if (mode == "refused" || mode == "unavailable") && err == nil {
				t.Fatal("decline refusal accepted")
			}
			l.mu.Lock()
			cached, present := l.activeRows[ref.Token]
			l.mu.Unlock()
			if mode == "success" && present {
				t.Fatal("confirmed decline retained cached grant")
			}
			if mode != "success" && (!present || (mode == "cached-successor" && cached != "2")) {
				t.Fatal("decline evicted unmatched or unconfirmed grant")
			}
		})
	}
}

func TestLeaseRootAdmissionConsumers(t *testing.T) {
	for _, roots := range []struct{ name, registered, row string }{{"rooted-unscoped", "/root", ""}, {"unrooted-scoped", "", "/scoped"}, {"rooted-scoped", "/root", "/root"}} {
		for _, operation := range []string{"check", "renew", "decline", "mutation", "rebind", "checkpoint"} {
			t.Run(roots.name+"/"+operation, func(t *testing.T) {
				s := newTestStore(t)
				l := NewSQLiteTaskLeaserWithProjectRoot(s.DB(), "holder", roots.registered, []string{"codex", "engine"})
				if err := l.Enqueue(t.Context(), QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: "task", ProjectRoot: roots.row, RawPayload: []byte(`{"required_engine":"engine"}`)}); err != nil {
					t.Fatal(err)
				}
				grant, err := l.LeaseTask(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				ref := executor.LeaseRef{Token: grant.RowID, Generation: grant.LeaseGeneration}
				cp := executor.BuildGateCheckpoint(executor.GateCheckpointParams{TaskID: "task", LeaseToken: ref.Token, LeaseGeneration: ref.Generation, ExecutionID: "execution", WorkspacePath: t.TempDir(), GateNames: []string{"inspect"}})
				if err = NewSQLiteCheckpointStore(s.DB()).SaveCheckpoint(t.Context(), cp); err != nil {
					t.Fatal(err)
				}
				bound := executor.WithLeaseBinding(t.Context(), executor.LeaseBinding{TaskID: "task", ExecutionID: "execution", Lease: ref})
				switch operation {
				case "check":
					var reason executor.LeaseLossReason
					reason, err = l.CheckLeaseRef(bound, ref)
					if reason != "" {
						t.Fatalf("compatible root check refused: %s", reason)
					}
				case "renew":
					_, err = l.RenewLease(bound, ref)
				case "decline":
					err = l.DeclineLease(bound, ref)
				case "mutation":
					err = l.WithLeaseMutation(bound, s, false, func(context.Context, storage.Store) error { return nil })
				case "rebind":
					_, _, err = l.RebindLease(bound, ref, "execution")
				case "checkpoint":
					err = NewLeaseCheckpointStore(l).SaveCheckpoint(bound, cp)
				}
				if err != nil {
					t.Fatalf("compatible root %s refused: %v", operation, err)
				}
			})
		}
	}
}
