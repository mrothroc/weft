package cliartifact

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strconv"
	"strings"
	"testing"
)

type bFutureDestination struct{ id, file, name string }

var bFutureDestinations = []bFutureDestination{
	{"B001", "internal/cli/processtest/adhoc_enroll_wal_race_test.go", "TestAdhocEnrollConcurrentWALRecovery"},
	{"B005", "internal/cli/processtest/enrollment_shared_test.go", "buildEnrollmentOverlay"},
	{"B008", "internal/cli/processtest/enrollment_shared_test.go", "buildEnrollmentWALOverlay"},
	{"B010", "internal/cli/processtest/host_binary_fixture_test.go", "buildExecutionCredentialBinary"},
	{"B013", "internal/cli/processtest/process_drain_fixture_build_test.go", "buildProcessDrainStdioHelperAt"},
	{"B031", "internal/cli/processtest/host_binary_fixture_test.go", "buildExecutionCredentialBinary"},
}

func bCheckActivation(sources map[string][]byte, probe string, scenarios []string) error {
	active := map[string]bool{}
	tree, err := parser.ParseFile(token.NewFileSet(), "actual_probe.go", probe, parser.SkipObjectResolution)
	if err != nil {
		return err
	}
	for _, decl := range tree.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "TestPhase2BActualOwnerHelpers" {
			continue
		}
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			clause, ok := node.(*ast.CaseClause)
			if !ok {
				return true
			}
			for _, v := range clause.List {
				if lit, ok := v.(*ast.BasicLit); ok && lit.Kind == token.STRING {
					value, err := strconv.Unquote(lit.Value)
					if err == nil {
						active[value] = true
					}
				}
			}
			return true
		})
	}
	scheduled := map[string]bool{}
	for _, id := range scenarios {
		scheduled[id] = true
	}
	for _, d := range bFutureDestinations {
		present := false
		if raw, exists := sources[d.file]; exists {
			file, err := parser.ParseFile(token.NewFileSet(), d.file, raw, parser.SkipObjectResolution)
			if err != nil {
				return fmt.Errorf("activation source %s: %w", d.id, err)
			}
			for _, decl := range file.Decls {
				if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == d.name {
					present = true
				}
			}
		}
		if active[d.id] && !present {
			return fmt.Errorf("activation has no destination: %s", d.id)
		}
		if present && (!active[d.id] || !scheduled[d.id]) {
			return fmt.Errorf("activation required: %s destination %s:%s exists but case is inactive", d.id, d.file, d.name)
		}
	}
	return nil
}

func testBStructuralActivation(t *testing.T) {
	expected := []string{"B001", "B005", "B008", "B010", "B013", "B031"}
	if len(bFutureDestinations) != len(expected) {
		t.Fatal("activation guard requires all six destinations")
	}
	for i, id := range expected {
		if bFutureDestinations[i].id != id {
			t.Fatalf("missing activation destination %s", id)
		}
	}
	t.Run("real_tree", func(t *testing.T) {
		source := map[string][]byte{}
		for _, d := range bFutureDestinations {
			root, err := os.OpenRoot(RepositoryPath("."))
			if err != nil {
				t.Fatal(err)
			}
			raw, err := root.ReadFile(d.file)
			_ = root.Close()
			if os.IsNotExist(err) {
				continue
			}
			if err != nil {
				t.Fatal(err)
			}
			source[d.file] = raw
		}
		if err := bCheckActivation(source, bMergedOwnerProbe, bOwnerScenarios); err != nil {
			t.Fatal(err)
		}
	})
	for _, d := range bFutureDestinations {
		t.Run(d.id, func(t *testing.T) {
			sources := map[string][]byte{}
			for _, dst := range bFutureDestinations {
				text := string(sources[dst.file])
				if text == "" {
					text = "package processtest\n"
				}
				marker := "func " + dst.name + "("
				if !strings.Contains(text, marker) {
					text += marker + "){}\n"
				}
				sources[dst.file] = []byte(text)
			}
			cases := ""
			scenarios := []string{}
			for _, other := range bFutureDestinations {
				if other.id != d.id {
					cases += "case " + strconv.Quote(other.id) + ":return;\n"
					scenarios = append(scenarios, other.id)
				}
			}
			probe := "package processtest\nfunc TestPhase2BActualOwnerHelpers(){switch 0{\n" + cases + "}}"
			err := bCheckActivation(sources, probe, scenarios)
			if err == nil || !strings.Contains(err.Error(), "activation required: "+d.id+" ") {
				t.Fatalf("present inactive %s not refused: %v", d.id, err)
			}
			t.Logf("WATCHED refusal: %v", err)
			allProbe := strings.Replace(probe, "switch 0{", "switch 0{case "+strconv.Quote(d.id)+":return;", 1)
			err = bCheckActivation(sources, allProbe, scenarios)
			if err == nil || !strings.Contains(err.Error(), d.id) {
				t.Fatalf("unscheduled %s was admitted: %v", d.id, err)
			}
			if err := bCheckActivation(sources, allProbe, append(scenarios, d.id)); err != nil {
				t.Fatalf("active destination refused: %v", err)
			}
		})
	}
}
