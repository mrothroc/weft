package sqlite

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// Parse every source file, independently of build tags. Capacity decisions have
// one owner; a timer/reaper must not gain an alternate SQL or operator entry.
func TestProcessDrainNoAutomaticReleaseGuard(t *testing.T) {
	for _, directory := range []string{".", "../../../pluginserver"} {
		entries, err := os.ReadDir(directory)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			name := entry.Name()
			if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				continue
			}
			raw, err := os.ReadFile(filepath.Join(directory, name))
			if err != nil {
				t.Fatal(err)
			}
			for _, diagnostic := range inspectProcessDrainGuard(t, name, string(raw)) {
				t.Error(diagnostic)
			}
		}
	}
}

func inspectProcessDrainGuard(t *testing.T, name, source string) []string {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), name, source, 0)
	if err != nil {
		t.Fatal(err)
	}
	var diagnostics []string
	for _, declaration := range file.Decls {
		fn, ok := declaration.(*ast.FuncDecl)
		if !ok {
			continue
		}
		owner := name + ":" + fn.Name.Name
		recovery := name == "queue_process_recovery.go" && fn.Name.Name == "ApplyProcessRecovery"
		release := name == "queue_process_hold_release.go" && fn.Name.Name == "ReleaseProcessHold"
		proof := name == "queue_process_hold_release.go" && fn.Name.Name == "compareAndSwapProcessHoldProof"
		checkReference := func(member string) {
			allowed, label := true, ""
			switch member {
			case "ReleaseProcessHold":
				allowed = name == "bridge_daemon_worker_release_hold.go" && fn.Name.Name == "handleReleaseHold"
				label = "operator release reference outside authenticated handler"
			case "processHoldReleaseEligibility":
				allowed, label = release || recovery, "release eligibility reference outside canonical decisions"
			case "compareAndSwapProcessHoldProof":
				allowed = recovery || name == "queue_process_hold_release.go" && fn.Name.Name == "SettleInitialProcessLossProof"
				label = "proof decision reference outside canonical decisions"
			case "handleReleaseHold", "handleProcessRecoveryApply":
				allowed = name == "bridge_daemon_worker.go" && fn.Name.Name == "RegisterDaemonWorkerHandlers"
				label = "operator handler wired outside explicit RPC"
			case "DiscardTmpdirRecoveryHold":
				allowed = name == "bridge_daemon_workspace_recovery_discard.go" && fn.Name.Name == "handleDiscardHeldTmpdirRecovery"
				label = "tmpdir recovery discard reference outside authenticated handler"
			case "handleDiscardHeldTmpdirRecovery":
				allowed = name == "bridge_daemon_worker.go" && fn.Name.Name == "RegisterDaemonWorkerHandlers"
				label = "operator handler wired outside explicit RPC"
			case "tmpdirDiscardLockKey":
				allowed = name == "queue_tmpdir_discard.go" && (fn.Name.Name == "releaseDiscardedTmpdirCustody" || fn.Name.Name == "tmpdirDiscardLockAuthorized")
				label = "tmpdir discard lock authority minted outside the audited discard"
			case "tmpdirDiscardLockAuthorized":
				allowed = name == "task_completion_lock.go" && fn.Name.Name == "RetireCompletionLock"
				label = "tmpdir discard lock authority consulted outside lock retirement"
			case "releaseOriginalGrantCustody":
				allowed = (name == "queue_process_hold_release.go" && fn.Name.Name == "processHoldReleaseEligibility") ||
					(name == "queue_tmpdir_discard.go" && fn.Name.Name == "releaseDiscardedTmpdirCustody")
				label = "original-grant custody release outside audited operator decisions"
			case "ApplyProcessRecovery":
				allowed = name == "bridge_daemon_worker_process_recovery.go" && fn.Name.Name == "handleProcessRecoveryApply"
				label = "census apply reference outside authenticated handler"
			}
			if !allowed {
				diagnostics = append(diagnostics, label+": "+owner)
			}
		}
		ast.Inspect(fn, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.SelectorExpr:
				checkReference(node.Sel.Name)
			case *ast.Ident:
				if node != fn.Name {
					checkReference(node.Name)
				}
			}
			expr, ok := n.(ast.Expr)
			if !ok {
				return true
			}
			text, ok := processDrainGuardString(expr, make(map[ast.Expr]bool))
			if !ok {
				return true
			}
			sql := strings.Join(strings.Fields(strings.ToLower(text)), " ")
			sql = strings.NewReplacer("\"", "", "`", "", "[", "", "]", "").Replace(sql)
			if !strings.Contains(sql, "worker_process_holds") {
				return true
			}
			if strings.HasPrefix(sql, "delete from ") {
				diagnostics = append(diagnostics, "unproven retirement SQL deletes retained hold: "+owner)
				return true
			}
			if !strings.HasPrefix(sql, "update ") {
				return true
			}
			_, assignments, found := strings.Cut(sql, " set ")
			if !found {
				return true
			}
			assignments, _, _ = strings.Cut(assignments, " where ")
			for _, assignment := range processDrainGuardAssignment.FindAllStringSubmatch(assignments, -1) {
				column := assignment[1]
				if strings.HasPrefix(column, "pending_census_") && !release && !recovery {
					diagnostics = append(diagnostics, "pending census reset outside canonical decisions: "+owner)
				}
				if (column == "capacity_state" || column == "material_state" || column == "retirement_proof_json" || strings.HasPrefix(column, "release_") || column == "released_at" || column == "recovered_at") && !release && !proof {
					diagnostics = append(diagnostics, "unproven retirement SQL outside canonical decisions: "+owner)
				}
			}
			return true
		})
	}
	return diagnostics
}

var processDrainGuardAssignment = regexp.MustCompile(`(?:^|,)\s*([a-z_][a-z_0-9]*)\s*=`)

// Resolve the literal/concatenation and local/file declaration forms used by
// this corpus. This is syntactic ownership, not arbitrary program dataflow.
func processDrainGuardString(expr ast.Expr, seen map[ast.Expr]bool) (string, bool) {
	if seen[expr] {
		return "", false
	}
	seen[expr] = true
	defer delete(seen, expr)
	switch node := expr.(type) {
	case *ast.BasicLit:
		if node.Kind != token.STRING {
			return "", false
		}
		value, err := strconv.Unquote(node.Value)
		return value, err == nil
	case *ast.ParenExpr:
		return processDrainGuardString(node.X, seen)
	case *ast.BinaryExpr:
		if node.Op != token.ADD {
			return "", false
		}
		left, ok := processDrainGuardString(node.X, seen)
		if !ok {
			return "", false
		}
		right, ok := processDrainGuardString(node.Y, seen)
		return left + right, ok
	case *ast.Ident:
		if node.Obj == nil {
			return "", false
		}
		switch decl := node.Obj.Decl.(type) {
		case *ast.ValueSpec:
			for i, name := range decl.Names {
				if name.Obj == node.Obj && i < len(decl.Values) {
					return processDrainGuardString(decl.Values[i], seen)
				}
			}
		case *ast.AssignStmt:
			for i, lhs := range decl.Lhs {
				if name, ok := lhs.(*ast.Ident); ok && name.Obj == node.Obj && i < len(decl.Rhs) {
					return processDrainGuardString(decl.Rhs[i], seen)
				}
			}
		}
	}
	return "", false
}
