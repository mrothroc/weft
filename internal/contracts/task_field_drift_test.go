package contracts

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"
)

type goField struct {
	GoName   string
	JSONName string
}

type driftAllowance struct {
	Check  string
	Field  string
	Reason string
}

const (
	checkModelNotInMCP       = "model_not_in_mcp_schema"
	checkMCPNotInModel       = "mcp_schema_not_in_model"
	checkSQLiteNotInModel    = "sqlite_not_in_model"
	checkModelNotInSQLite    = "model_not_in_sqlite"
	checkGateInputNotInModel = "gate_input_not_in_model"
)

var acceptedTaskFieldDrift = []driftAllowance{
	{Check: checkModelNotInMCP, Field: "title", Reason: "storage title maps to tool name"},
	{Check: checkModelNotInMCP, Field: "assigned_to", Reason: "stored assignee maps to tool assigned_agent"},
	{Check: checkMCPNotInModel, Field: "name", Reason: "tool task name maps to stored title"},
	{Check: checkMCPNotInModel, Field: "assigned_agent", Reason: "tool assignee maps to stored assigned_to"},
	{Check: checkModelNotInMCP, Field: "claimed_at", Reason: "lifecycle timestamp managed by task claim/release handlers, not an MCP input"},
	{Check: checkModelNotInMCP, Field: "claimed_by", Reason: "lifecycle owner managed by task claim/release handlers, not an MCP input"},
	{Check: checkModelNotInMCP, Field: "wsjf", Reason: "WSJF score derived on read from the stored factors; output only, never an input"},
	{Check: checkModelNotInMCP, Field: "completed_by_run", Reason: "completion-history run identity derived on read from the newest status-history row; output only, never an input"},
	{Check: checkModelNotInMCP, Field: "wsjf_scored_at", Reason: "scorecard timestamp set from the server clock when factors are written; output only"},
	{Check: checkModelNotInMCP, Field: "wsjf_scored_by", Reason: "scorecard attribution taken from the caller agent_id when factors are written; output only"},
	{Check: checkModelNotInSQLite, Field: "wsjf", Reason: "WSJF score is computed on read from the stored factors and deliberately never stored"},
	{Check: checkModelNotInSQLite, Field: "completed_by_run", Reason: "derived on read from the newest status-history action_audit row and deliberately never stored as a task column"},
	{Check: checkModelNotInMCP, Field: "completed_at", Reason: "lifecycle timestamp managed by task completion handlers, not an MCP input"},
	{Check: checkModelNotInMCP, Field: "created_at", Reason: "storage-managed output field, not an MCP input"},
	{Check: checkModelNotInMCP, Field: "locked_by", Reason: "worker-runtime lock managed internally, not exposed through the MCP task schema"},
	{Check: checkModelNotInMCP, Field: "updated_at", Reason: "storage-managed output field, not an MCP input"},
	{Check: checkModelNotInMCP, Field: "id", Reason: "the Task's own id is addressed through the entity-qualified task_id per the id-flag naming convention; `id` remains an accepted CLI alias / legacy wire key but no bare `id` property is declared in the tasks schema"},

	{Check: checkMCPNotInModel, Field: "action", Reason: "MCP dispatcher argument"},
	{Check: checkMCPNotInModel, Field: "all_projects", Reason: "list scope override (plugin-owned), not a Task field"},
	{Check: checkMCPNotInModel, Field: "agent_id", Reason: "lifecycle actor argument used by claim/release/progress/complete operations"},
	{Check: checkMCPNotInModel, Field: "agent_name", Reason: "list_work_logs filter that selects work-log rows by agent, not a Task field"},
	{Check: checkMCPNotInModel, Field: "answer", Reason: "escalation-resolution argument on the tasks tool"},
	{Check: checkMCPNotInModel, Field: "claim_waiver_approved_by", Reason: "one-action audited release-state claim waiver approver, recorded in status history, not persisted on the Task row"},
	{Check: checkMCPNotInModel, Field: "claim_waiver_reason", Reason: "one-action audited release-state claim waiver reason, recorded in status history, not persisted on the Task row"},
	{Check: checkMCPNotInModel, Field: "clear_fields", Reason: "update operation input naming the free-text fields to clear explicitly (a blank value is refused); the clear is recorded in status history, not persisted under this name on the Task row"},
	{Check: checkMCPNotInModel, Field: "clear_wsjf", Reason: "update operation flag that removes the whole scorecard, not a Task field"},
	{Check: checkMCPNotInModel, Field: "escalation_id", Reason: "resolve_escalation addressing argument (canonical id-flag name, with `id` as the legacy alias); identifies an escalation row, not a Task field"},
	{Check: checkMCPNotInModel, Field: "dependency_id", Reason: "dependency-management argument on the tasks tool"},
	{Check: checkMCPNotInModel, Field: "depends_on_task_id", Reason: "dependency-management argument on the tasks tool"},
	{Check: checkMCPNotInModel, Field: "design_cleared_by", Reason: "claim-time audited authorship-handoff actor, not persisted on the Task row"},
	{Check: checkMCPNotInModel, Field: "design_cleared_reason", Reason: "claim-time audited authorship-handoff reason, not persisted on the Task row"},
	{Check: checkMCPNotInModel, Field: "direction", Reason: "dependency-listing argument on the tasks tool"},
	// Legacy recovery holder and operator are ACTION INPUTS, not Task fields.
	{Check: checkMCPNotInModel, Field: "expected_holder", Reason: "legacy completion-lock recovery comparison input, not a Task field"},
	{Check: checkMCPNotInModel, Field: "operator", Reason: "self-asserted legacy recovery audit identity input, not a Task field"},
	{Check: checkMCPNotInModel, Field: "release_addition_approved_by", Reason: "one-action audited approver for adding a task to an in-progress release, recorded in status history, not persisted on the Task row"},
	{Check: checkMCPNotInModel, Field: "release_addition_reason", Reason: "one-action audited reason for adding a task to an in-progress release, recorded in status history, not persisted on the Task row"},
	{Check: checkMCPNotInModel, Field: "order_by", Reason: "list ordering selector (created_at or wsjf), not a Task field"},
	{Check: checkMCPNotInModel, Field: "filter", Reason: "batch/list wrapper object, not a Task field"},
	{Check: checkMCPNotInModel, Field: "force", Reason: "transition validation override flag, not a Task field"},
	{Check: checkMCPNotInModel, Field: "limit", Reason: "pagination argument"},
	{Check: checkMCPNotInModel, Field: "needs_design", Reason: "convenience input that maps to task status transitions"},
	{Check: checkMCPNotInModel, Field: "notes", Reason: "task-progress argument"},
	{Check: checkMCPNotInModel, Field: "offset", Reason: "pagination argument"},
	{Check: checkMCPNotInModel, Field: "percentage", Reason: "task-progress argument"},
	{Check: checkMCPNotInModel, Field: "reason", Reason: "release/reclaim reason argument"},
	{Check: checkMCPNotInModel, Field: "state", Reason: "list_queue filter on the queue row's public state (queued|leased|terminal), not a Task field"},
	{Check: checkMCPNotInModel, Field: "summary", Reason: "completion/work-log argument"},
	{Check: checkMCPNotInModel, Field: "target_status", Reason: "completion operation target selector; the selected outcome persists as status, not a separate Task field"},
	{Check: checkMCPNotInModel, Field: "task_id", Reason: "related-resource foreign key argument for progress/dependency operations"},
	{Check: checkMCPNotInModel, Field: "update_fields", Reason: "batch wrapper object, not a Task field"},

	{Check: checkGateInputNotInModel, Field: "DependsOn", Reason: "derived from task_dependencies via the release plan dependency map"},
	{Check: checkGateInputNotInModel, Field: "WSJFFactors", Reason: "plan input embeds the scorecard factors as one value; the model holds the same factors inside its TaskWSJF scorecard"},
}

func TestTaskFieldInventoryDoesNotDrift(t *testing.T) {
	root := repoRoot(t)

	// The canonical Task struct declaration was moved to the weft-local plugin.
	// The host's internal/model/task.go now re-exports
	// `type Task = weftlocalmodel.Task`, so the struct AST no longer lives at
	// the host path — the drift test follows the alias chain to the plugin's
	// canonical declaration.
	modelFields, err := goStructFields(filepath.Join(root, "plugins/weft-local/internal/model/task.go"), "Task")
	if err != nil {
		t.Fatal(err)
	}
	modelJSON := jsonFieldSet(modelFields)
	modelGo := goFieldSet(modelFields)

	// The host internal/storage/sqlite/ was deleted; canonical schema lives
	// in the plugin tree.
	sqliteColumns, err := sqliteTableColumns(filepath.Join(root, "plugins/weft-local/internal/storage/sqlite/schema.go"), "tasks")
	if err != nil {
		t.Fatal(err)
	}

	mcpFields, err := jsonSchemaProperties(filepath.Join(root, "plugins/weft-local/schemas/tasks.json"))
	if err != nil {
		t.Fatal(err)
	}

	planFields, err := goStructFields(filepath.Join(root, "plugins/weft-local/internal/gates/plan/types.go"), "PlanTask")
	if err != nil {
		t.Fatal(err)
	}
	planGo := goFieldSet(planFields)

	t.Logf("Task field inventory:\n  model JSON tags: %v\n  SQLite columns: %v\n  MCP schema properties: %v\n  gate PlanTask fields: %v",
		sortedKeys(modelJSON), sortedKeys(sqliteColumns), sortedKeys(mcpFields), sortedKeys(planGo))

	allowances := allowanceMap(acceptedTaskFieldDrift)
	usedAllowances := make(map[string]bool)
	var drift []string

	drift = append(drift, unexpectedDrift(checkModelNotInMCP, modelJSON, mcpFields, allowances, usedAllowances)...)
	drift = append(drift, unexpectedDrift(checkMCPNotInModel, mcpFields, modelJSON, allowances, usedAllowances)...)
	drift = append(drift, unexpectedDrift(checkSQLiteNotInModel, sqliteColumns, modelJSON, allowances, usedAllowances)...)
	drift = append(drift, unexpectedDrift(checkModelNotInSQLite, modelJSON, sqliteColumns, allowances, usedAllowances)...)
	drift = append(drift, unexpectedDrift(checkGateInputNotInModel, planGo, modelGo, allowances, usedAllowances)...)

	for _, allowance := range acceptedTaskFieldDrift {
		key := allowanceKey(allowance.Check, allowance.Field)
		if !usedAllowances[key] {
			drift = append(drift, fmt.Sprintf("%s: allowance for %q is stale; remove it or update the drift check (%s)", allowance.Check, allowance.Field, allowance.Reason))
		}
	}

	if len(drift) > 0 {
		sort.Strings(drift)
		t.Fatalf("Task field/API drift detected:\n  - %s", strings.Join(drift, "\n  - "))
	}
}

func repoRoot(t *testing.T) string {
	t.Helper()

	_, filename, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("resolve test file path")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(filename), "..", ".."))
}

// goStructFields lists the JSON fields of structName, declared in path. Like
// encoding/json, it promotes the fields of an untagged embedded struct declared
// in the same package; a tagged embedded struct stays one named field. An
// embedded type from another package is listed under its own name.
func goStructFields(path string, structName string) ([]goField, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if packageStruct(file, structName) == nil {
		return nil, fmt.Errorf("%s: struct %s not found", path, structName)
	}

	files := []*ast.File{file}
	matches, err := filepath.Glob(filepath.Join(filepath.Dir(path), "*.go"))
	if err != nil {
		return nil, err
	}
	for _, sibling := range matches {
		if sibling == path || strings.HasSuffix(sibling, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(fset, sibling, nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", sibling, err)
		}
		files = append(files, parsed)
	}
	lookup := func(name string) *ast.StructType {
		for _, f := range files {
			if s := packageStruct(f, name); s != nil {
				return s
			}
		}
		return nil
	}

	var collect func(name string, seen map[string]bool) ([]goField, error)
	collect = func(name string, seen map[string]bool) ([]goField, error) {
		structType := lookup(name)
		if structType == nil {
			return nil, fmt.Errorf("%s: struct %s not found", path, name)
		}
		if seen[name] {
			return nil, fmt.Errorf("%s: struct %s embeds itself", path, name)
		}
		seen[name] = true
		defer delete(seen, name)

		var fields []goField
		for _, field := range structType.Fields.List {
			jsonTag := ""
			if field.Tag != nil {
				tag, err := strconv.Unquote(field.Tag.Value)
				if err != nil {
					return nil, fmt.Errorf("%s: unquote tag in %s: %w", path, name, err)
				}
				jsonTag = reflect.StructTag(tag).Get("json")
			}
			if jsonTag == "-" {
				continue
			}
			tagName := strings.Split(jsonTag, ",")[0]

			if len(field.Names) == 0 {
				embedded := field.Type
				if star, ok := embedded.(*ast.StarExpr); ok {
					embedded = star.X
				}
				ident, local := embedded.(*ast.Ident)
				if local && tagName == "" && lookup(ident.Name) != nil {
					promoted, err := collect(ident.Name, seen)
					if err != nil {
						return nil, err
					}
					fields = append(fields, promoted...)
					continue
				}
				goName := typeName(embedded)
				jsonName := goName
				if tagName != "" {
					jsonName = tagName
				}
				fields = append(fields, goField{GoName: goName, JSONName: jsonName})
				continue
			}

			for _, fieldName := range field.Names {
				jsonName := fieldName.Name
				if tagName != "" {
					jsonName = tagName
				}
				fields = append(fields, goField{GoName: fieldName.Name, JSONName: jsonName})
			}
		}
		return fields, nil
	}
	return collect(structName, map[string]bool{})
}

func packageStruct(file *ast.File, name string) *ast.StructType {
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.TYPE {
			continue
		}
		for _, spec := range gen.Specs {
			if typeSpec, ok := spec.(*ast.TypeSpec); ok && typeSpec.Name.Name == name {
				structType, _ := typeSpec.Type.(*ast.StructType)
				return structType
			}
		}
	}
	return nil
}

func typeName(expr ast.Expr) string {
	switch e := expr.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		return e.Sel.Name
	}
	return fmt.Sprintf("%T", expr)
}

// sqliteTableColumns returns the columns of table as the SQLite schema in
// path declares it. Besides the formatted designs table, DDL is inline or composed by
// concatenating one of the package's Go string constants after
// "CREATE TABLE IF NOT EXISTS t". The task table is composed that way so the
// active lifecycle repair shares one current definition.
func sqliteTableColumns(path string, table string) (map[string]bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}

	needle := "CREATE TABLE IF NOT EXISTS " + table + " "
	start := strings.Index(string(data), needle)
	if start < 0 {
		return nil, fmt.Errorf("%s: table %s not found", path, table)
	}
	rest := string(data)[start+len(needle):]

	var body string
	switch {
	case table == "designs" && strings.HasPrefix(rest, "%s;"):
		// The fresh schema inserts the same formatted column list as the
		// history rebuild. Only status values may vary inside that list.
		var ok bool
		body, ok = designTableBody(string(data), start)
		if !ok {
			return nil, fmt.Errorf("%s: table %s has an unrecognised definition", path, table)
		}
	case strings.HasPrefix(rest, "("):
		body = rest
	case strings.HasPrefix(rest, "`"):
		ident := strings.TrimLeft(rest, "` +")
		if end := strings.IndexFunc(ident, func(r rune) bool { return r != '_' && !isIdentRune(r) }); end >= 0 {
			ident = ident[:end]
		}
		values, err := packageStringValues(filepath.Dir(path))
		if err != nil {
			return nil, err
		}
		value, ok := values[ident]
		if !ok {
			return nil, fmt.Errorf("%s: table %s definition %q is not a string constant", path, table, ident)
		}
		body = value
	default:
		return nil, fmt.Errorf("%s: table %s has an unrecognised definition", path, table)
	}

	columns, err := tableBodyColumns(body)
	if err != nil {
		return nil, fmt.Errorf("%s: table %s: %w", path, table, err)
	}
	if len(columns) == 0 {
		return nil, fmt.Errorf("%s: table %s declares no columns", path, table)
	}
	return columns, nil
}

func designTableBody(source string, start int) (string, bool) {
	// Require the designs placeholder to be the third and final argument.
	before, prefix, ok := strings.Cut(source[:start], "var schema = fmt.Sprintf(`")
	if !ok || strings.Count(prefix, "%") != 2 || strings.Count(prefix, "%s") != 2 {
		return "", false
	}
	suffix, _, ok := strings.Cut(source[start:], "`, releaseStatusDefaultSQL, releaseStatusCheckSQL, designTableDefinition)")
	if !ok || strings.Count(suffix, "%") != 1 {
		return "", false
	}
	_, definition, ok := strings.Cut(before, "var designTableDefinition = fmt.Sprintf(`")
	if !ok {
		return "", false
	}
	body, _, ok := strings.Cut(definition, "`, designStatusDefaultSQL, designStatusCheckSQL)")
	return body, ok && !strings.Contains(body, "`") && strings.Count(body, "%") == 2 &&
		strings.Contains(body, "DEFAULT %s") && strings.Contains(body, "CHECK(status IN (%s))")
}

func isIdentRune(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9'
}

// tableBodyColumns reads the column names from a parenthesised column list.
// Definitions are split on top-level commas, so a multi-line CHECK is part of
// its column, never a column of its own. `-- ...` comments are ignored.
func tableBodyColumns(body string) (map[string]bool, error) {
	var stripped strings.Builder
	for _, line := range strings.Split(body, "\n") {
		if i := strings.Index(line, "--"); i >= 0 {
			line = line[:i]
		}
		stripped.WriteString(line)
		stripped.WriteByte('\n')
	}
	text := strings.TrimSpace(stripped.String())
	if !strings.HasPrefix(text, "(") {
		return nil, fmt.Errorf("column list does not start with (")
	}

	var definitions []string
	depth, quoted, from := 0, false, 1
	closed := false
	for i := 1; i < len(text) && !closed; i++ {
		switch c := text[i]; {
		case c == '\'':
			quoted = !quoted
		case quoted:
		case c == '(':
			depth++
		case c == ')' && depth > 0:
			depth--
		case c == ')':
			definitions = append(definitions, text[from:i])
			closed = true
		case c == ',' && depth == 0:
			definitions = append(definitions, text[from:i])
			from = i + 1
		}
	}
	if !closed {
		return nil, fmt.Errorf("unterminated column list")
	}

	columns := make(map[string]bool)
	for _, definition := range definitions {
		definition = strings.TrimSpace(definition)
		upper := strings.ToUpper(definition)
		if definition == "" ||
			strings.HasPrefix(upper, "CHECK") ||
			strings.HasPrefix(upper, "UNIQUE") ||
			strings.HasPrefix(upper, "PRIMARY KEY") ||
			strings.HasPrefix(upper, "FOREIGN KEY") ||
			strings.HasPrefix(upper, "CONSTRAINT") {
			continue
		}
		columns[strings.Trim(strings.Fields(definition)[0], "`\"[]")] = true
	}
	return columns, nil
}

// packageStringValues evaluates the string constants and variables of the
// non-test Go files in dir that are built only from string literals,
// references to each other, and +.
func packageStringValues(dir string) (map[string]string, error) {
	matches, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		return nil, err
	}
	exprs := make(map[string]ast.Expr)
	fset := token.NewFileSet()
	for _, file := range matches {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(fset, file, nil, 0)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", file, err)
		}
		for _, decl := range parsed.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || (gen.Tok != token.CONST && gen.Tok != token.VAR) {
				continue
			}
			for _, spec := range gen.Specs {
				value, ok := spec.(*ast.ValueSpec)
				if !ok || len(value.Names) != len(value.Values) {
					continue
				}
				for i, name := range value.Names {
					exprs[name.Name] = value.Values[i]
				}
			}
		}
	}

	values := make(map[string]string)
	visiting := make(map[string]bool)
	var eval func(ast.Expr) (string, bool)
	eval = func(expr ast.Expr) (string, bool) {
		switch e := expr.(type) {
		case *ast.BasicLit:
			if e.Kind != token.STRING {
				return "", false
			}
			s, err := strconv.Unquote(e.Value)
			return s, err == nil
		case *ast.ParenExpr:
			return eval(e.X)
		case *ast.BinaryExpr:
			if e.Op != token.ADD {
				return "", false
			}
			left, ok := eval(e.X)
			if !ok {
				return "", false
			}
			right, ok := eval(e.Y)
			return left + right, ok
		case *ast.Ident:
			if v, ok := values[e.Name]; ok {
				return v, true
			}
			ref, ok := exprs[e.Name]
			if !ok || visiting[e.Name] {
				return "", false
			}
			visiting[e.Name] = true
			v, ok := eval(ref)
			visiting[e.Name] = false
			if ok {
				values[e.Name] = v
			}
			return v, ok
		}
		return "", false
	}
	for name := range exprs {
		eval(&ast.Ident{Name: name})
	}
	return values, nil
}

func jsonSchemaProperties(path string) (map[string]bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}

	fields := make(map[string]bool)
	if err := collectSchemaProperties(data, fields); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	return fields, nil
}

func collectSchemaProperties(data []byte, fields map[string]bool) error {
	var node struct {
		Properties map[string]json.RawMessage `json:"properties"`
		OneOf      []json.RawMessage          `json:"oneOf"`
		AnyOf      []json.RawMessage          `json:"anyOf"`
		AllOf      []json.RawMessage          `json:"allOf"`
		Items      json.RawMessage            `json:"items"`
	}
	if err := json.Unmarshal(data, &node); err != nil {
		return err
	}

	for name, raw := range node.Properties {
		fields[name] = true
		if err := collectSchemaProperties(raw, fields); err != nil {
			return err
		}
	}

	for _, group := range [][]json.RawMessage{node.OneOf, node.AnyOf, node.AllOf} {
		for _, raw := range group {
			if err := collectSchemaProperties(raw, fields); err != nil {
				return err
			}
		}
	}
	if len(node.Items) > 0 {
		if err := collectSchemaProperties(node.Items, fields); err != nil {
			return err
		}
	}

	return nil
}

func jsonFieldSet(fields []goField) map[string]bool {
	out := make(map[string]bool, len(fields))
	for _, field := range fields {
		out[field.JSONName] = true
	}
	return out
}

func goFieldSet(fields []goField) map[string]bool {
	out := make(map[string]bool, len(fields))
	for _, field := range fields {
		out[field.GoName] = true
	}
	return out
}

func allowanceMap(allowances []driftAllowance) map[string]driftAllowance {
	out := make(map[string]driftAllowance, len(allowances))
	for _, allowance := range allowances {
		out[allowanceKey(allowance.Check, allowance.Field)] = allowance
	}
	return out
}

func unexpectedDrift(check string, source map[string]bool, target map[string]bool, allowances map[string]driftAllowance, used map[string]bool) []string {
	var drift []string
	for field := range source {
		if target[field] {
			continue
		}
		key := allowanceKey(check, field)
		if _, ok := allowances[key]; ok {
			used[key] = true
			continue
		}
		drift = append(drift, fmt.Sprintf("%s: %q is undocumented", check, field))
	}
	return drift
}

func allowanceKey(check string, field string) string {
	return check + "\x00" + field
}

func sortedKeys(fields map[string]bool) []string {
	keys := make([]string, 0, len(fields))
	for key := range fields {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
