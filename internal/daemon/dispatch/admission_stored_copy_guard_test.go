package dispatch

import (
	"go/ast"
	"go/token"
	"path/filepath"
	"strconv"
)

const reservationRunSelect = "SELECT preparation_id,provider_namespace,session_id,ownership_token,state,run_id,abandon_effect_id,request_digest FROM dispatch_session_reservations WHERE preparation_id=? AND reservation_kind='work_session'"

// A nullable reservation run is a stored identity copy, not another mint. Admit
// only the known reader, exact SELECT and the matching positional Scan target.
func storedReservationRunCopy(path string, fn *ast.FuncDecl, expr ast.Expr) bool {
	if fn.Name.Name != "readDispatchReservation" || filepath.ToSlash(path) != "plugins/weft-local/internal/storage/sqlite/dispatch_reservations.go" {
		return false
	}
	pointer, ok := expr.(*ast.UnaryExpr)
	if !ok || pointer.Op != token.AND {
		return false
	}
	field, ok := pointer.X.(*ast.SelectorExpr)
	if !ok || field.Sel.Name != "String" {
		return false
	}
	variable, ok := field.X.(*ast.Ident)
	if !ok {
		return false
	}
	stored := false
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) != 8 {
			return true
		}
		scan, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || scan.Sel.Name != "Scan" {
			return true
		}
		query, ok := scan.X.(*ast.CallExpr)
		if !ok || len(query.Args) != 3 {
			return true
		}
		method, ok := query.Fun.(*ast.SelectorExpr)
		if !ok || method.Sel.Name != "QueryRowContext" {
			return true
		}
		literal, ok := query.Args[1].(*ast.BasicLit)
		if !ok {
			return true
		}
		text, err := strconv.Unquote(literal.Value)
		if err != nil || text != reservationRunSelect {
			return true
		}
		target, ok := call.Args[5].(*ast.UnaryExpr)
		if !ok || target.Op != token.AND {
			return true
		}
		name, ok := target.X.(*ast.Ident)
		if ok && name.Name == variable.Name {
			stored = true
		}
		return true
	})
	return stored
}
