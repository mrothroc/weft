package weftlocal

import (
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"sort"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

func jsonFieldName(f reflect.StructField) string { return strings.Split(f.Tag.Get("json"), ",")[0] }

// Optional pointer inputs are update values; non-pointer strings are routing,
// identity, or audit context. Nested update structs contribute their leaf values.
func updateValueFields(typ reflect.Type) map[string]reflect.StructField {
	fields := map[string]reflect.StructField{}
	for _, f := range reflect.VisibleFields(typ) {
		if f.Type.Kind() != reflect.Pointer {
			continue
		}
		if f.Type.Elem().Kind() == reflect.Struct {
			for name, nested := range updateValueFields(f.Type.Elem()) {
				fields[name] = nested
			}
		} else if name := jsonFieldName(f); name != "" && name != "-" {
			fields[name] = f
		}
	}
	return fields
}

// Read the actual handler's model.CreateTask literal: comparing parameter
// structs alone misses values accepted by JSON but discarded during forwarding.
func taskCreateAssignments(t *testing.T) map[string]string {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "handlers_core.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	assignments := map[string]string{}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "registerTaskCRUDHandlers" {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			literal, ok := n.(*ast.CompositeLit)
			if !ok {
				return true
			}
			typ, ok := literal.Type.(*ast.SelectorExpr)
			if !ok || typ.Sel.Name != "CreateTask" {
				return true
			}
			for _, element := range literal.Elts {
				kv, ok := element.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				key, ok := kv.Key.(*ast.Ident)
				if !ok {
					continue
				}
				value, ok := kv.Value.(*ast.SelectorExpr)
				if !ok {
					continue
				}
				receiver, ok := value.X.(*ast.Ident)
				if ok && receiver.Name == "req" {
					assignments[key.Name] = value.Sel.Name
				}
			}
			return true
		})
	}
	if len(assignments) == 0 {
		t.Fatal("no create assignments found; update the structural guard for the handler shape")
	}
	return assignments
}

// Lifecycle exemption: the corresponding persisted entity field must have the
// exact generated lifecycle enum type. A string, name, or arbitrary marker tag
// cannot exempt an ordinary value. Currently this derives only "status".
func taskCreateConvergence(t *testing.T, update, entity reflect.Type) ([]string, []string) {
	t.Helper()
	lifecycle := map[string]bool{}
	for _, f := range reflect.VisibleFields(entity) {
		if f.Type == reflect.TypeOf(model.TaskStatus("")) {
			lifecycle[jsonFieldName(f)] = true
		}
	}
	params := reflect.TypeOf(taskParams{})
	create := reflect.TypeOf(model.CreateTask{})
	assignments := taskCreateAssignments(t)
	forwarded := map[string]bool{}
	for _, f := range reflect.VisibleFields(create) {
		if source, ok := assignments[f.Name]; ok {
			if param, exists := params.FieldByName(source); exists {
				name := jsonFieldName(f)
				switch name {
				case "title":
					name = "name"
				case "assigned_to":
					name = "assigned_agent"
				}
				if jsonFieldName(param) == name {
					forwarded[name] = true
				}
			}
		}
	}
	var missing, exempt []string
	for name := range updateValueFields(update) {
		if lifecycle[name] {
			exempt = append(exempt, name)
			if forwarded[name] {
				t.Errorf("lifecycle-governed %s must not be freely forwarded by create", name)
			}
		} else if !forwarded[name] {
			missing = append(missing, name)
		}
	}
	sort.Strings(missing)
	sort.Strings(exempt)
	return missing, exempt
}

func TestTaskCreateConvergence(t *testing.T) {
	missing, exempt := taskCreateConvergence(t, reflect.TypeOf(updateTaskParams{}), reflect.TypeOf(model.Task{}))
	t.Logf("derived lifecycle exemptions=%v", exempt)
	if len(missing) != 0 {
		t.Fatalf("update fields missing from create path: %v", missing)
	}
}

func TestTaskCreateConvergenceExemptionBoundary(t *testing.T) {
	// Synthetic future inputs exercise the same comparator without mutating the
	// production update handler owned by another task.
	update := reflect.StructOf([]reflect.StructField{{Name: "FutureValue", Type: reflect.TypeOf((*string)(nil)), Tag: `json:"future_value"`}})
	for _, tc := range []struct {
		name        string
		typ         reflect.Type
		wantMissing bool
	}{
		{"ordinary", reflect.TypeOf(""), true},
		{"lifecycle", reflect.TypeOf(model.TaskStatus("")), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entity := reflect.StructOf([]reflect.StructField{{Name: "FutureValue", Type: tc.typ, Tag: `json:"future_value" lifecycle:"true"`}})
			missing, exempt := taskCreateConvergence(t, update, entity)
			t.Logf("missing=%v exempt=%v", missing, exempt)
			if (len(missing) > 0) != tc.wantMissing {
				t.Fatalf("missing=%v, wantMissing=%v", missing, tc.wantMissing)
			}
		})
	}
}
