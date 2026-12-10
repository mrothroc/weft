package weftlocal

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// Custom policy fixtures explicitly bind the same transaction-safe evaluator.
func b5TestPolicy(eval service.PreconditionEvaluator) service.TaskServiceOption {
	return func(s *service.TaskService) {
		service.WithPreconditionEvaluator(eval)(s)
		service.WithUpdateAndTransitionPolicyFactory(func(storage.Store) service.PreconditionEvaluator { return eval })(s)
	}
}

type b5HandlerOldSnapshot struct {
	storage.Store
	storage.TaskDataLifecycleStore
	old *model.Task
}

func (s *b5HandlerOldSnapshot) GetTask(ctx context.Context, id string) (*model.Task, error) {
	if s.old != nil && s.old.ID == id {
		row := *s.old
		s.old = nil
		return &row, nil
	}
	return s.Store.GetTask(ctx, id)
}

// A committed winner precedes the transaction; its first read returns an old
// clone. This avoids claiming a second connection commits during an active tx.
func (s *b4HandlerRaceStore) WithTx(ctx context.Context, fn func(storage.Store) error) error {
	base := s.SQLiteStore
	if s.nth == 0 {
		return base.WithTx(ctx, fn)
	}
	tasks, err := base.ListTasks(ctx, storage.TaskFilter{})
	if err != nil {
		return err
	}
	if len(tasks) != 1 {
		return errors.New("B4 combined fixture requires one task")
	}
	old := tasks[0]
	marker := "intervening winner"
	s.winner, err = base.UpdateTask(ctx, old.ID, model.UpdateTaskData{Description: &marker, ExpectedUpdatedAt: &old.UpdatedAt})
	if err != nil {
		return err
	}
	s.nth = 0
	return base.WithTx(ctx, func(tx storage.Store) error {
		return fn(&b5HandlerOldSnapshot{Store: tx, TaskDataLifecycleStore: tx.(storage.TaskDataLifecycleStore), old: &old})
	})
}
func TestB5TaskUpdate_AtomicRefusal(t *testing.T) {
	for _, wire := range []bool{false, true} {
		t.Run(map[bool]string{false: "direct", true: "wire"}[wire], func(t *testing.T) {
			s := b4HandlerStore(t)
			p := b4HandlerPlugin(t, s)
			before := b4HandlerTask(t, s, model.TaskStatusTodo)
			_, err := b5CharacterizationCall(t, p, before.ID, map[string]any{"name": "new", "description": "new description", "status": "completed"}, wire)
			b5CharacterizationError(t, err, model.ErrInvalid, wire, "cannot transition")
			b4HandlerUnchanged(t, before, b4HandlerGet(t, s, before.ID))
			if len(b5CharacterizationHistory(t, s, before.ID)) != 0 {
				t.Fatal("refusal wrote history")
			}
		})
	}
}
func TestB5TaskUpdate_AuditRollback(t *testing.T) {
	for _, wire := range []bool{false, true} {
		t.Run(map[bool]string{false: "direct", true: "wire"}[wire], func(t *testing.T) {
			s := b4HandlerStore(t)
			p := b4HandlerPlugin(t, s)
			before := b4HandlerTask(t, s, model.TaskStatusTodo)
			b5CharacterizationFailAudit(t, s)
			_, err := b5CharacterizationCall(t, p, before.ID, map[string]any{"name": "new", "description": "new description", "status": "blocked", "force": true}, wire)
			b5CharacterizationError(t, err, nil, wire, "B5 characterization audit rejected")
			b4HandlerUnchanged(t, before, b4HandlerGet(t, s, before.ID))
			if len(b5CharacterizationHistory(t, s, before.ID)) != 0 {
				t.Fatal("audit failure wrote history")
			}
		})
	}
}
func TestB5TaskUpdate_SingleVersion(t *testing.T) {
	s := b4HandlerStore(t)
	p := b4HandlerPlugin(t, s)
	before := b4HandlerTask(t, s, model.TaskStatusTodo)
	if _, err := s.DB().Exec(`CREATE TABLE b5_handler_updates(version TEXT); CREATE TRIGGER b5_handler_count AFTER UPDATE ON tasks BEGIN INSERT INTO b5_handler_updates VALUES(NEW.updated_at); END`); err != nil {
		t.Fatal(err)
	}
	_, err := b5CharacterizationCall(t, p, before.ID, map[string]any{"name": "new", "description": "new description", "status": "needs_design"}, true)
	if err != nil {
		t.Fatal(err)
	}
	after := b4HandlerGet(t, s, before.ID)
	var count int
	var version string
	if err := s.DB().QueryRow(`SELECT count(*),max(version) FROM b5_handler_updates`).Scan(&count, &version); err != nil {
		t.Fatal(err)
	}
	if count != 1 || version != timefmt.Format(after.UpdatedAt) || after.Title != "new" || after.Description != "new description" || after.Status != model.TaskStatusNeedsDesign {
		t.Fatalf("count=%d version=%s after=%+v", count, version, after)
	}
}
func TestB5TaskUpdate_NormalizationAndForce(t *testing.T) {
	// These characterize the stable wire contract after the explicit rollback flips.
	t.Run("normalization", TestB5Characterization_CombinedNormalization)
	t.Run("force_and_audit", TestB5Characterization_CombinedForceAndAudit)
	t.Run("golden", TestB5Characterization_CombinedResponseGolden)
}

const b5PolicyProcess = `process: {name: b5-policy}
initial: todo
states:
 - {name: todo}
 - {name: needs_design}
 - {name: completed, terminal: true, terminal_kind: success}
transitions:
 - {from: todo, to: [needs_design]}
 - {from: needs_design, to: [completed]}
preconditions:
 - transition: {from: todo, to: needs_design}
   check: release_in_progress
`

func TestB5TaskUpdate_ProductionPolicyTransaction(t *testing.T) {
	for _, refuse := range []bool{false, true} {
		t.Run(map[bool]string{false: "legal", true: "refused"}[refuse], func(t *testing.T) {
			s := b4HandlerStore(t)
			root := t.TempDir()
			if err := os.MkdirAll(filepath.Join(root, ".weft"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, ".weft", "process.yaml"), []byte(b5PolicyProcess), 0600); err != nil {
				t.Fatal(err)
			}
			p := b4HandlerPlugin(t, s, WithProjectRoot(root))
			before := b4HandlerTask(t, s, model.TaskStatusTodo)
			if refuse {
				planned := "planned"
				if _, err := s.UpdateRelease(context.Background(), before.ReleaseID, model.UpdateRelease{Status: &planned}); err != nil {
					t.Fatal(err)
				}
			}
			// The real single-connection SQLite transaction holds the sole connection.
			// Both the definition's project read and release precondition must use it.
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			title, description, status := "proposed", "proposed description", "needs_design"
			result, err := p.handleTaskUpdate(ctx, updateTaskParams{TaskID: before.ID, Name: &title, Description: &description, Status: &status})
			if ctx.Err() != nil {
				t.Fatalf("transaction policy timed out (root-store evaluator): %v; update error=%v", ctx.Err(), err)
			}
			after := b4HandlerGet(t, s, before.ID)
			if refuse {
				if err == nil || !strings.Contains(err.Error(), "release") {
					t.Fatalf("want release policy refusal, got %v", err)
				}
				b4HandlerUnchanged(t, before, after)
				if len(b5CharacterizationHistory(t, s, before.ID)) != 0 {
					t.Fatal("policy refusal wrote history")
				}
				return
			}
			if err != nil {
				t.Fatalf("legal transaction-bound policy refused: %v", err)
			}
			if after.Title != title || after.Description != description || after.Status != model.TaskStatusNeedsDesign || len(b5CharacterizationHistory(t, s, before.ID)) != 1 {
				t.Fatalf("success=%+v", after)
			}
			raw, err := result.encode(result.value)
			if err != nil || len(raw) == 0 {
				t.Fatalf("render err=%v response=%s", err, raw)
			}
		})
	}
}
func TestB5TaskUpdate_OneServiceCall(t *testing.T) {
	// Read-only structural evidence pairs with real handler behavior tests.
	file, err := parser.ParseFile(token.NewFileSet(), "handlers_core.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	found := false
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "handleTaskUpdate" {
			continue
		}
		found = true
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if sel.Sel.Name == "WithTx" || sel.Sel.Name == "Begin" || sel.Sel.Name == "BeginTx" {
				t.Errorf("handler opens a transaction: %s", sel.Sel.Name)
			}
			receiver, ok := sel.X.(*ast.SelectorExpr)
			if ok && receiver.Sel.Name == "Tasks" {
				calls++
				if sel.Sel.Name != "UpdateAndTransition" {
					t.Errorf("unexpected task service call %s", sel.Sel.Name)
				}
			}
			return true
		})
	}
	if !found || calls != 1 {
		t.Fatalf("handler found=%v task service calls=%d", found, calls)
	}
}
