package escalation_test

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	sqlite "modernc.org/sqlite"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/daemon/sqliteuri"
	"wefthq.dev/weft/internal/sqliteguard"
)

func TestM0NativePlanClosedProfile(t *testing.T) {
	root := t.TempDir()
	mappings := []sqliteguard.Mapping{{SourceIdentity: "source", SourceRoot: root, ProviderNamespace: "provider", RepoRoot: root}}
	digest, err := sqliteguard.MappingDigest(mappings)
	if err != nil {
		t.Fatal(err)
	}
	plan := sqliteguard.Plan{ID: "plan", MappingDigest: digest, SourceFingerprint: public.MaintenanceBytesDigest(nil), ProviderNamespace: "provider", RepoRoot: root, Mappings: mappings}
	raw, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	payload := public.MaintenancePayload{Format: "native-maintenance-m0-plan-v2", Data: raw, Digest: public.MaintenanceBytesDigest(raw)}
	if _, err = escalation.DecodeM0Plan(payload); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"old", "digest", "unknown", "session"} {
		t.Run(kind, func(t *testing.T) {
			bad := payload
			switch kind {
			case "old":
				bad.Format = "native-maintenance-m0-plan-v1"
			case "digest":
				bad.Digest = public.MaintenanceBytesDigest([]byte("other"))
			case "unknown":
				bad.Data = append(append([]byte{}, raw[:len(raw)-1]...), []byte(`,"unknown":1}`)...)
				bad.Digest = public.MaintenanceBytesDigest(bad.Data)
			case "session":
				copy := plan
				copy.Maintenance = &public.MaintenanceRequest{}
				bad.Data, err = json.Marshal(copy)
				if err != nil {
					t.Fatal(err)
				}
				bad.Digest = public.MaintenanceBytesDigest(bad.Data)
			}
			if _, err = escalation.DecodeM0Plan(bad); err == nil {
				t.Fatal("invalid native complete profile accepted", kind)
			}
		})
	}
}

type m0SourceInput struct {
	Path string
	Data []byte
}
type m0SourceDefinition struct{ Path, Symbol, Platform, Digest, BodyDigest string }
type m0SourceDisposition struct{ Path, Symbol, Platform, Digest, BodyDigest, Class, ProofRevision, ExclusionReason string }

const m0ReviewedPath = "internal/daemon/escalation/testdata/m0-source-reviewed.json"

var (
	m0RefreshOutput = flag.String("update-m0-digests", "", "write refreshed M0 digests to this output file")
	m0AllowBodies   = flag.Bool("m0-allow-body", false, "also refresh reviewed exclusions after body changes")
)

func m0Repository(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, "../../..")
}

func readM0SourceInputs(root string) ([]m0SourceInput, error) {
	// The pre-push hook uses this same manifest. Entries ending in / describe
	// immediate non-test Go files. Other entries are hook inputs only.
	manifest, err := os.ReadFile(filepath.Join(root, "internal/daemon/escalation/testdata/m0-source-inputs.txt"))
	if err != nil {
		return nil, err
	}
	directories := []string{}
	for _, line := range strings.Split(string(manifest), "\n") {
		if strings.HasSuffix(line, "/") {
			directories = append(directories, line)
		}
	}
	if len(directories) == 0 {
		return nil, errors.New("M0 input manifest has no source directories")
	}
	out := []m0SourceInput{}
	for _, dir := range directories {
		entries, err := os.ReadDir(filepath.Join(root, dir))
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
				continue
			}
			path := filepath.ToSlash(filepath.Join(dir, entry.Name()))
			data, err := os.ReadFile(filepath.Join(root, path))
			if err != nil {
				return nil, err
			}
			out = append(out, m0SourceInput{path, data})
		}
	}
	return out, nil
}

var m0PositionType = reflect.TypeFor[token.Pos]()

func m0CanonicalAST(v reflect.Value) any {
	if !v.IsValid() {
		return nil
	}
	if v.Type() == m0PositionType {
		return nil
	}
	if v.Kind() == reflect.Interface || v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return nil
		}
		return m0CanonicalAST(v.Elem())
	}
	switch v.Kind() {
	case reflect.Struct:
		out := map[string]any{"@": v.Type().String()}
		for i := 0; i < v.NumField(); i++ {
			name := v.Type().Field(i).Name
			if name == "Obj" || name == "Scope" || name == "Unresolved" || name == "Doc" || name == "Comment" || name == "Comments" || v.Field(i).Type() == m0PositionType {
				continue
			}
			out[name] = m0CanonicalAST(v.Field(i))
		}
		return out
	case reflect.Slice:
		out := []any{}
		for i := 0; i < v.Len(); i++ {
			out = append(out, m0CanonicalAST(v.Index(i)))
		}
		return out
	default:
		return v.Interface()
	}
}
func deriveM0SourceInventory(inputs []m0SourceInput) ([]m0SourceDefinition, error) {
	out := []m0SourceDefinition{}
	for _, input := range inputs {
		file, err := parser.ParseFile(token.NewFileSet(), input.Path, input.Data, parser.ParseComments)
		if err != nil {
			return nil, err
		}
		conditions := []string{}
		for _, group := range file.Comments {
			for _, comment := range group.List {
				if strings.HasPrefix(comment.Text, "//go:build ") {
					conditions = append(conditions, comment.Text)
				}
			}
		}
		platform := filepath.Base(input.Path) + ":" + strings.Join(conditions, ";")
		imports := []any{}
		for _, spec := range file.Imports {
			imports = append(imports, m0CanonicalAST(reflect.ValueOf(spec)))
		}
		initIndex := 0
		duplicateSymbols := map[string]int{}
		add := func(symbol string, node any) {
			if symbol == "_" || strings.Contains(symbol, "_,") {
				i := duplicateSymbols[symbol]
				duplicateSymbols[symbol] = i + 1
				symbol += "/" + strconv.Itoa(i)
			}
			canonical := m0CanonicalAST(reflect.ValueOf(node))
			data, _ := json.Marshal([]any{file.Name.Name, imports, platform, canonical})
			body, _ := json.Marshal([]any{file.Name.Name, canonical})
			out = append(out, m0SourceDefinition{input.Path, symbol, platform, public.MaintenanceBytesDigest(data), public.MaintenanceBytesDigest(body)})
		}
		for _, decl := range file.Decls {
			switch node := decl.(type) {
			case *ast.FuncDecl:
				symbol := node.Name.Name
				if node.Recv != nil {
					data, _ := json.Marshal(m0CanonicalAST(reflect.ValueOf(node.Recv.List[0].Type)))
					symbol = string(data) + "." + symbol
				}
				if symbol == "init" {
					symbol += "/" + strconv.Itoa(initIndex)
					initIndex++
				}
				add(symbol, node)
			case *ast.GenDecl:
				if node.Tok == token.IMPORT {
					continue
				}
				for _, spec := range node.Specs {
					switch spec := spec.(type) {
					case *ast.TypeSpec:
						add(spec.Name.Name, spec)
					case *ast.ValueSpec:
						copy := *spec
						for _, name := range spec.Names {
							if name.Name == "m0NativeCoverageSites" || name.Name == "m0ProviderCoverageSites" {
								if len(spec.Values) != 1 {
									return nil, fmt.Errorf("invalid coverage data initializer")
								}
								literal, ok := spec.Values[0].(*ast.CompositeLit)
								if !ok {
									return nil, fmt.Errorf("coverage initializer is not inert")
								}
								for _, element := range literal.Elts {
									record, ok := element.(*ast.CompositeLit)
									if !ok {
										return nil, fmt.Errorf("coverage record is not inert")
									}
									fields := map[string]bool{}
									for _, value := range record.Elts {
										keyed, ok := value.(*ast.KeyValueExpr)
										if !ok {
											return nil, fmt.Errorf("unkeyed coverage initializer")
										}
										key, ok := keyed.Key.(*ast.Ident)
										if !ok || fields[key.Name] || !slices.Contains([]string{"Class", "Path", "Symbol", "Platform", "DefinitionDigest", "ProofRevision"}, key.Name) {
											return nil, fmt.Errorf("invalid coverage field")
										}
										fields[key.Name] = true
										value = keyed.Value
										basic, ok := value.(*ast.BasicLit)
										if !ok || basic.Kind != token.STRING {
											return nil, fmt.Errorf("coverage record contains executable initializer")
										}
									}
									if len(fields) != 6 {
										return nil, fmt.Errorf("missing coverage field")
									}
								}
								empty := *literal
								empty.Elts = nil
								copy.Values = []ast.Expr{&empty}
							}
						}
						names := []string{}
						for _, name := range spec.Names {
							names = append(names, name.Name)
						}
						add(strings.Join(names, ","), &copy)
					}
				}
			}
		}
	}
	slices.SortFunc(out, func(a, b m0SourceDefinition) int { return strings.Compare(a.Path+":"+a.Symbol, b.Path+":"+b.Symbol) })
	return out, nil
}
func compareM0SourceCoverage(actual []m0SourceDefinition, reviewed []m0SourceDisposition) error {
	_, err := reconcileM0SourceCoverage(actual, reviewed, false, false)
	return err
}

func refreshM0SourceCoverage(actual []m0SourceDefinition, reviewed []m0SourceDisposition, allowBodies bool) ([]m0SourceDisposition, error) {
	return reconcileM0SourceCoverage(actual, reviewed, true, allowBodies)
}

func (def m0SourceDefinition) reviewCandidate() string {
	return fmt.Sprintf("\n  Candidate Platform=%q Digest=%s BodyDigest=%s", def.Platform, def.Digest, def.BodyDigest)
}

func reconcileM0SourceCoverage(actual []m0SourceDefinition, reviewed []m0SourceDisposition, refresh, allowBodies bool) ([]m0SourceDisposition, error) {
	known := map[string]int{}
	out := slices.Clone(reviewed)
	for i, record := range reviewed {
		key := record.Path + ":" + record.Symbol
		if _, ok := known[key]; ok {
			return nil, fmt.Errorf("duplicate source proof: %s", key)
		}
		known[key] = i
	}

	var newSymbols, bodyChanges, importChanges, other []string
	for _, definition := range actual {
		key := definition.Path + ":" + definition.Symbol
		i, ok := known[key]
		if !ok {
			newSymbols = append(newSymbols, "NEW unregistered migration-source creator: "+key+definition.reviewCandidate())
			continue
		}
		delete(known, key)
		record := &out[i]
		if record.Class == "" && record.ExclusionReason == "" || record.Class != "" && record.ProofRevision == "" {
			other = append(other, "missing source proof/disposition: "+key)
			continue
		}

		// Classified full digests also bind production coverage and its proof.
		label := key
		if record.Class != "" {
			label += " (" + record.Class + " requires manual review of production coverage and proof)" + definition.reviewCandidate()
		}
		switch {
		case record.Platform != definition.Platform:
			if record.Class == "" {
				label += definition.reviewCandidate()
			}
			other = append(other, "PLATFORM changed migration-source definition: "+label)
			continue
		case record.Digest == definition.Digest:
			// The original full digest proves an exact match for the one-time backfill.
			if record.BodyDigest == "" && refresh {
				record.BodyDigest = definition.BodyDigest
			}
			if record.BodyDigest != definition.BodyDigest {
				other = append(other, "BODY digest missing or inconsistent with the matching full digest: "+label)
			}
			continue
		case record.BodyDigest != "" && record.BodyDigest == definition.BodyDigest:
			if !refresh || record.Class != "" {
				importChanges = append(importChanges, "IMPORT-ONLY digest change: "+label)
				continue
			}
		default:
			if !refresh || !allowBodies || record.Class != "" || record.BodyDigest == "" {
				bodyChanges = append(bodyChanges, "BODY changed migration-source definition: "+label)
				continue
			}
		}
		record.Digest, record.BodyDigest = definition.Digest, definition.BodyDigest
	}

	var removed []string
	for key := range known {
		removed = append(removed, "REMOVED inventoried definition: "+key)
	}
	slices.Sort(removed)
	if problems := slices.Concat(newSymbols, bodyChanges, importChanges, other, removed); len(problems) > 0 {
		return nil, fmt.Errorf("%s\nRun make refresh-m0-source-inventory to refresh import-only digests for reviewed exclusions. After reviewing body changes to exclusions, use make refresh-m0-source-inventory M0_ALLOW_BODY=1", strings.Join(problems, "\n"))
	}
	return out, nil
}

func writeM0Reviewed(path string, reviewed []m0SourceDisposition) error {
	var data bytes.Buffer
	data.WriteString("[\n")
	for i, record := range reviewed {
		line, err := json.Marshal(record)
		if err != nil {
			return err
		}
		data.WriteString("  ")
		data.Write(line)
		if i+1 < len(reviewed) {
			data.WriteByte(',')
		}
		data.WriteByte('\n')
	}
	data.WriteString("]\n")
	return os.WriteFile(path, data.Bytes(), 0600)
}

func checkM0ProductionCoverageRecords(inputs []m0SourceInput, reviewed []m0SourceDisposition) error {
	expected := map[string]m0SourceDisposition{}
	for _, record := range reviewed {
		if record.Class != "" {
			expected[record.Path+":"+record.Symbol] = record
		}
	}
	for _, input := range inputs {
		if input.Path != "internal/daemon/escalation/maintenance_sources.go" && input.Path != "plugins/weft-local/internal/storage/sqlite/maintenance_sources.go" {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), input.Path, input.Data, 0)
		if err != nil {
			return err
		}
		found := false
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok {
				continue
			}
			for _, spec := range gen.Specs {
				value, ok := spec.(*ast.ValueSpec)
				if !ok || len(value.Names) != 1 || value.Names[0].Name != "m0NativeCoverageSites" && value.Names[0].Name != "m0ProviderCoverageSites" {
					continue
				}
				found = true
				literal, ok := value.Values[0].(*ast.CompositeLit)
				if !ok {
					return fmt.Errorf("coverage literal missing")
				}
				for _, element := range literal.Elts {
					record := element.(*ast.CompositeLit)
					fields := map[string]string{}
					for _, entry := range record.Elts {
						kv, ok := entry.(*ast.KeyValueExpr)
						if !ok {
							return fmt.Errorf("unkeyed coverage record")
						}
						key := kv.Key.(*ast.Ident).Name
						text, err := strconv.Unquote(kv.Value.(*ast.BasicLit).Value)
						if err != nil {
							return err
						}
						fields[key] = text
					}
					key := fields["Path"] + ":" + fields["Symbol"]
					subject, ok := expected[key]
					if !ok || subject.Digest != fields["DefinitionDigest"] || subject.Class != fields["Class"] || subject.ProofRevision != fields["ProofRevision"] {
						return fmt.Errorf("production coverage/proof mismatch: %s", key)
					}
					delete(expected, key)
				}
			}
		}
		if !found {
			return fmt.Errorf("native coverage records missing")
		}
	}
	if len(expected) != 0 {
		return fmt.Errorf("production coverage omits native site")
	}
	return nil
}
func loadM0Reviewed(path string) ([]m0SourceDisposition, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("m0 source reviewed: read failed: %w", err)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, errors.New("m0 source reviewed: empty file")
	}
	var records []json.RawMessage
	decoder := json.NewDecoder(bytes.NewReader(data))
	if err = decoder.Decode(&records); err != nil {
		return nil, fmt.Errorf("m0 source reviewed: malformed JSON: %w", err)
	}
	if err = decoder.Decode(new(any)); err != io.EOF {
		return nil, errors.New("m0 source reviewed: trailing JSON")
	}
	if len(records) == 0 {
		return nil, errors.New("m0 source reviewed: empty set")
	}
	out := make([]m0SourceDisposition, 0, len(records))
	identities := map[string]bool{}
	for _, raw := range records {
		fields := json.NewDecoder(bytes.NewReader(raw))
		opening, _ := fields.Token()
		if opening != json.Delim('{') {
			return nil, errors.New("m0 source reviewed: record is not an object")
		}
		seen := map[string]bool{}
		for fields.More() {
			token, _ := fields.Token()
			key := token.(string)
			if seen[key] {
				return nil, fmt.Errorf("m0 source reviewed: duplicate field %q", key)
			}
			seen[key] = true
			switch key {
			case "Path", "Symbol", "Platform", "Digest", "BodyDigest", "Class", "ProofRevision", "ExclusionReason":
			default:
				return nil, fmt.Errorf("m0 source reviewed: unknown field %q", key)
			}
			var value json.RawMessage
			if err = fields.Decode(&value); err != nil {
				return nil, fmt.Errorf("m0 source reviewed: malformed field: %w", err)
			}
		}
		var record m0SourceDisposition
		strict := json.NewDecoder(bytes.NewReader(raw))
		strict.DisallowUnknownFields()
		if err = strict.Decode(&record); err != nil {
			return nil, fmt.Errorf("m0 source reviewed: invalid record: %w", err)
		}
		key := record.Path + ":" + record.Symbol
		if identities[key] {
			return nil, fmt.Errorf("m0 source reviewed: duplicate identity: %s", key)
		}
		identities[key] = true
		out = append(out, record)
	}
	return out, nil
}
func m0Reviewed(t *testing.T) []m0SourceDisposition {
	t.Helper()
	out, err := loadM0Reviewed(filepath.Join(m0Repository(t), m0ReviewedPath))
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestM0ReviewedFileFailsClosed(t *testing.T) {
	for _, tc := range []struct{ name, data, message string }{
		{"empty", "", "m0 source reviewed: empty file"},
		{"malformed", "[", "m0 source reviewed: malformed JSON:"},
		{"empty-set", "[]", "m0 source reviewed: empty set"},
		{"null", "null", "m0 source reviewed: empty set"},
		{"trailing", "[{}] []", "m0 source reviewed: trailing JSON"},
		{"not-object", "[null]", "m0 source reviewed: record is not an object"},
		{"duplicate-field", `[{"Path":"a","Path":"b"}]`, `m0 source reviewed: duplicate field "Path"`},
		{"unknown-field", `[{"Other":"a"}]`, `m0 source reviewed: unknown field "Other"`},
		{"duplicate-identity", `[{"Path":"a","Symbol":"b"},{"Path":"a","Symbol":"b"}]`, "m0 source reviewed: duplicate identity: a:b"},
		{"invalid-record", `[{"Path":1}]`, "m0 source reviewed: invalid record:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "reviewed.json")
			if err := os.WriteFile(path, []byte(tc.data), 0600); err != nil {
				t.Fatal(err)
			}
			if out, err := loadM0Reviewed(path); err == nil || !strings.HasPrefix(err.Error(), tc.message) || out != nil {
				t.Fatalf("reviewed loader admitted %s: %v %v", tc.name, out, err)
			}
		})
	}
	for _, name := range []string{"missing", "unreadable"} {
		t.Run(name, func(t *testing.T) {
			path := t.TempDir()
			if name == "missing" {
				path = filepath.Join(path, "missing.json")
			}
			// A directory deterministically refuses ReadFile even for privileged users.
			if out, err := loadM0Reviewed(path); err == nil || !strings.HasPrefix(err.Error(), "m0 source reviewed: read failed:") || out != nil {
				t.Fatalf("reviewed loader admitted %s input: %v %v", name, out, err)
			}
		})
	}
}
func TestM0SourceCoverageInventory(t *testing.T) {
	inputs, err := readM0SourceInputs(m0Repository(t))
	if err != nil {
		t.Fatal(err)
	}
	actual, err := deriveM0SourceInventory(inputs)
	if err != nil {
		t.Fatal(err)
	}
	reviewed := m0Reviewed(t)
	if *m0RefreshOutput != "" {
		reviewed, err = refreshM0SourceCoverage(actual, reviewed, *m0AllowBodies)
	} else {
		err = compareM0SourceCoverage(actual, reviewed)
	}
	if err != nil {
		t.Fatal(err)
	}
	if err = checkM0ProductionCoverageRecords(inputs, reviewed); err != nil {
		t.Fatal(err)
	}
	if *m0RefreshOutput != "" {
		if err := writeM0Reviewed(*m0RefreshOutput, reviewed); err != nil {
			t.Fatal(err)
		}
	}
}
func TestM0SourceInventoryReportsAllDrift(t *testing.T) {
	const path = "fixture/source.go"
	before, err := deriveM0SourceInventory([]m0SourceInput{{path, []byte(`package fixture
import "os"
func body() int { return 1 }
func imports() string { return os.DevNull }
`)}})
	if err != nil {
		t.Fatal(err)
	}
	reviewed := make([]m0SourceDisposition, 0, len(before))
	for _, def := range before {
		reviewed = append(reviewed, m0SourceDisposition{
			Path: def.Path, Symbol: def.Symbol, Platform: def.Platform, Digest: def.Digest, BodyDigest: def.BodyDigest,
			ExclusionReason: "fixture exclusion",
		})
	}
	after, err := deriveM0SourceInventory([]m0SourceInput{{path, []byte(`package fixture
import os "os"
func body() int { return 2 }
func imports() string { return os.DevNull }
func newCreator(path string) error { return os.MkdirAll(path, 0700) }
`)}})
	if err != nil {
		t.Fatal(err)
	}
	err = compareM0SourceCoverage(after, reviewed)
	t.Logf("drift sample:\n%v", err)
	for _, want := range []string{
		"NEW unregistered migration-source creator: fixture/source.go:newCreator",
		"BODY changed migration-source definition: fixture/source.go:body",
		"IMPORT-ONLY digest change: fixture/source.go:imports",
		"make refresh-m0-source-inventory",
	} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q", want)
		}
	}
}

func TestM0SourceInventoryRefreshPreservesReview(t *testing.T) {
	const path = "fixture/source.go"
	definitions := func(source string) []m0SourceDefinition {
		t.Helper()
		defs, err := deriveM0SourceInventory([]m0SourceInput{{path, []byte(source)}})
		if err != nil {
			t.Fatal(err)
		}
		return defs
	}
	const source = `package fixture
import "os"
func body() int { return 1 }
func imports() string { return os.DevNull }
`
	before := definitions(source)
	reviewed := []m0SourceDisposition{
		{Path: path, Symbol: "body", Platform: before[0].Platform, Digest: before[0].Digest,
			BodyDigest: before[0].BodyDigest, ExclusionReason: "reviewed body exclusion"},
		{Path: path, Symbol: "imports", Platform: before[1].Platform, Digest: before[1].Digest,
			BodyDigest: before[1].BodyDigest, ExclusionReason: "reviewed import exclusion"},
	}
	importEdit := strings.Replace(source, `import "os"`, `import os "os"`, 1)
	bodyEdit := strings.Replace(source, "return 1", "return 2", 1)
	for _, tc := range []struct {
		name, source, wantError string
		allowBodies, classified bool
	}{
		{name: "imports", source: importEdit},
		{name: "body requires opt-in", source: bodyEdit, wantError: "BODY"},
		{name: "explicit body", source: bodyEdit, allowBodies: true},
		{name: "classified body", source: bodyEdit, allowBodies: true, classified: true, wantError: "E29"},
		{name: "classified imports", source: importEdit, classified: true, wantError: "E29"},
		{name: "new creator", source: importEdit + "func newCreator() {}\n", allowBodies: true, wantError: "NEW unregistered migration-source creator: " + path + ":newCreator"},
		{name: "platform", source: "//go:build linux\n\n" + source, allowBodies: true, wantError: "PLATFORM"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prior := slices.Clone(reviewed)
			if tc.classified {
				prior[0].Class, prior[0].ProofRevision, prior[0].ExclusionReason = "E29", "proof-v1", ""
			}
			saved := slices.Clone(prior)
			actual := definitions(tc.source)
			out, err := refreshM0SourceCoverage(actual, prior, tc.allowBodies)
			if !slices.Equal(prior, saved) {
				t.Fatal("refresh modified its input")
			}
			if tc.wantError != "" {
				if out != nil || err == nil || !strings.Contains(err.Error(), tc.wantError) {
					t.Fatalf("refresh should refuse %q: %v, %v", tc.wantError, out, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			want := slices.Clone(saved)
			for i, def := range actual {
				want[i].Digest, want[i].BodyDigest = def.Digest, def.BodyDigest
			}
			if !slices.Equal(out, want) {
				t.Fatalf("refresh changed reviewed dispositions or left stale digests: %v, want %v", out, want)
			}
		})
	}
}

func TestM0SourceInventoryRejectsAddedCreator(t *testing.T) {
	inputs, err := readM0SourceInputs(m0Repository(t))
	if err != nil {
		t.Fatal(err)
	}
	for i := range inputs {
		if inputs[i].Path == "internal/daemon/escalation/maintenance_sources.go" {
			inputs[i].Data = append(bytes.Clone(inputs[i].Data), []byte("\nfunc m0UnregisteredCreator(path string) error { return os.MkdirAll(path,0700) }\n")...)
			call := []byte("func m0NativeCoverage() (sqliteguard.CoverageDeclaration, string, error) {")
			if bytes.Count(inputs[i].Data, call) != 1 {
				t.Fatal("added-creator call site is not unique")
			}
			inputs[i].Data = bytes.Replace(inputs[i].Data, call, append(bytes.Clone(call), []byte("\n_ = m0UnregisteredCreator(\"\")")...), 1)
		}
	}
	actual, err := deriveM0SourceInventory(inputs)
	if err != nil {
		t.Fatal(err)
	}
	if err = compareM0SourceCoverage(actual, m0Reviewed(t)); err == nil || !strings.Contains(err.Error(), "unregistered migration-source creator") {
		t.Fatalf("unregistered migration-source creator accepted: %v", err)
	}
}
func TestM0SourceInventoryRejectsChangedDefinition(t *testing.T) {
	inputs, err := readM0SourceInputs(m0Repository(t))
	if err != nil {
		t.Fatal(err)
	}
	changed := false
	for i := range inputs {
		if inputs[i].Path == "internal/daemon/escalation/maintenance_sources.go" {
			needle := []byte("len(covered) == 0")
			if bytes.Count(inputs[i].Data, needle) != 1 {
				t.Fatal("changed-definition fixture site is not unique")
			}
			inputs[i].Data = bytes.Replace(inputs[i].Data, needle, []byte("len(covered) < 0"), 1)
			changed = true
		}
	}
	if !changed {
		t.Fatal("definition fixture absent")
	}
	actual, err := deriveM0SourceInventory(inputs)
	if err != nil {
		t.Fatal(err)
	}
	if err = compareM0SourceCoverage(actual, m0Reviewed(t)); err == nil || !strings.Contains(err.Error(), "changed migration-source definition") {
		t.Fatalf("changed migration-source definition accepted: %v", err)
	}
}

func TestM0NativeCompleteSupportBeforeOpen(t *testing.T) {
	root := t.TempDir()
	mappings := []sqliteguard.Mapping{{SourceIdentity: "source", SourceRoot: root, ProviderNamespace: "provider", RepoRoot: root}}
	digest, err := sqliteguard.MappingDigest(mappings)
	if err != nil {
		t.Fatal(err)
	}
	plan := sqliteguard.Plan{ID: "plan", RepoRoot: root, ProviderNamespace: "provider", Mappings: mappings, MappingDigest: digest, SourceFingerprint: public.MaintenanceBytesDigest(nil)}
	raw, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	payload := public.MaintenancePayload{Format: "native-maintenance-m0-plan-v2", Data: raw, Digest: public.MaintenanceBytesDigest(raw)}
	request := public.MaintenanceRequest{Version: 1, Payload: payload, Prepare: true, Limit: 1, Session: public.MaintenanceSession{Target: public.MaintenanceTarget{OwnerID: "native-history", StoreID: "source", Root: root}, Plan: public.MaintenancePlanRef{PlanID: "plan", Digest: payload.Digest, ManifestDigest: public.MaintenanceBytesDigest(nil)}, SessionID: "session", Epoch: "0", PrincipalID: "operator"}, Sources: []public.MaintenanceSource{}, Targets: []public.MaintenanceTarget{}}
	path := filepath.Join(root, "missing-parent", "daemon.db")
	owner, err := escalation.OpenM0Owner(t.Context(), path, request, escalation.M0NativePorts{})
	if owner != nil || err == nil || !strings.Contains(err.Error(), "maintenance_profile_unsupported") {
		t.Fatalf("partial maintenance profile accepted before Begin: %v", err)
	}
	if _, err = os.Stat(filepath.Dir(path)); !os.IsNotExist(err) {
		t.Fatalf("partial profile created parent: %v", err)
	}
}

// The sole injected fault is at ReadSession's FIRST SQL query, after its real
// State codec. No copied conversion, replacement ReadSession or census bypass.
// Reaching this exact query proves the production conversion passed the codec;
// an expected fault then prevents any artifact/session completeness claim.
type witnessStateProbe struct {
	queries    int
	unexpected string
}
type witnessStateProbeDriver struct{ probe *witnessStateProbe }
type witnessStateProbeConn struct{ probe *witnessStateProbe }

var errWitnessStateProbe = &os.PathError{Op: "open", Path: "sensitive-unit-input", Err: errors.New("sensitive-unit-detail")}

func (d witnessStateProbeDriver) Open(string) (driver.Conn, error) {
	return &witnessStateProbeConn{d.probe}, nil
}
func (c *witnessStateProbeConn) Prepare(q string) (driver.Stmt, error) {
	c.probe.unexpected = "Prepare: " + q
	return nil, errWitnessStateProbe
}
func (c *witnessStateProbeConn) Close() error { return nil }
func (c *witnessStateProbeConn) Begin() (driver.Tx, error) {
	c.probe.unexpected = "Begin"
	return nil, errWitnessStateProbe
}
func (c *witnessStateProbeConn) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	if q != "PRAGMA database_list" {
		c.probe.unexpected = q
		return nil, errWitnessStateProbe
	}
	c.probe.queries++
	return nil, errWitnessStateProbe
}
func TestWitnessInventoryStateRequest(t *testing.T) {
	h, _, _, inventory := fixupPrepareWitness(t)
	original := h.Owner
	for _, limit := range []uint64{1, 64} {
		for _, cursor := range []string{"", "64"} {
			t.Run(fmt.Sprintf("limit-%d/cursor-%q", limit, cursor), func(t *testing.T) {
				p := inventory
				p.Limit = limit
				p.Cursor = cursor
				probe := &witnessStateProbe{}
				name := fmt.Sprintf("witness-state-probe-%p", probe)
				sql.Register(name, witnessStateProbeDriver{probe})
				db, err := sql.Open(name, "")
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = db.Close() }()
				// Complete owner Operate resolves its existing owner port at call time. Rebind
				// that public composition field for this bounded read-error unit only; the
				// original owner's real Inventory/heads/source validation still executes.
				h.Owner = sqliteguard.NewOwner(db, sqliteguard.Config{})
				defer func() { h.Owner = original }()
				_, err = original.ReadInventory(t.Context(), p)
				if !errors.Is(err, sqliteguard.ErrConflict) {
					t.Fatalf("expected mapped reader failure: %v", err)
				}
				if probe.unexpected != "" || probe.queries != 1 {
					t.Fatalf("witness State conversion did not reach ReadSession SQL: queries=%d unexpected=%q err=%v", probe.queries, probe.unexpected, err)
				}
				if !errors.Is(err, errWitnessStateProbe) {
					t.Fatalf("witness state cause lost: %v", err)
				}
				var site *os.PathError
				if !errors.As(err, &site) || site.Op != "witnessM0Transport.ReadSession" || site.Path != "<redacted>" || strings.Contains(site.Error(), "sensitive-unit") {
					t.Fatalf("witness state cause is not attributable/redacted: %v", err)
				}
				var protocol *transport.ProtocolError
				expected := public.MaintenanceError("INTERNAL_ERROR", "maintenance_storage_unavailable", public.MethodMaintenanceSourceInventory, p.OperationID, p.Session.SessionID)
				if !errors.As(err, &protocol) || !reflect.DeepEqual(protocol, expected) || err.Error() != sqliteguard.ErrConflict.Error() {
					t.Fatalf("witness public refusal changed: %v", err)
				}

			})
		}
	}
}

// Owner-metadata unit fixture only: no public Begin, census, observation success,
// complete profile or physical-backup claim. All reads/fences/receipt decoding
// below use the real implementations and the same real guarded SQLite handle.
func TestWitnessReadM0ViewsOwnerContext(t *testing.T) {
	for _, populated := range []bool{false, true} {
		t.Run(fmt.Sprintf("populated-%v", populated), func(t *testing.T) {
			ctx := t.Context()
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(root, "owner.db")
			if err = os.WriteFile(path, nil, 0600); err != nil {
				t.Fatal(err)
			}
			db, boundary, err := sqliteguard.Open(sqliteuri.File(path, "mode=rw"), "escalation_owner_control", nil)
			if err != nil {
				t.Fatal(err)
			}
			db.SetMaxOpenConns(1)
			t.Cleanup(func() {
				if err := db.Close(); err != nil {
					t.Error(err)
				}
			})
			initialized, err := escalation.NewStore(path)
			if err != nil {
				t.Fatal(err)
			}
			if err = initialized.Close(); err != nil {
				t.Fatal(err)
			}
			identity, err := sqliteguard.FileIdentity(path)
			if err != nil {
				t.Fatal(err)
			}
			digest := public.MaintenanceBytesDigest(nil)
			payload := public.MaintenancePayload{Format: "unit-source-v1", Data: []byte{}, Digest: digest}
			inventory, err := maintenance.EncodeSourceQuery(maintenance.SourceQuery{Version: 1, SourceID: "history:" + identity, Representation: "rows"})
			if err != nil {
				t.Fatal(err)
			}
			snapshot, err := maintenance.EncodeSourceQuery(maintenance.SourceQuery{Version: 1, SourceID: "history:" + identity, Representation: "image"})
			if err != nil {
				t.Fatal(err)
			}
			source := public.MaintenanceSource{SourceID: "history:" + identity, OwnerID: "native-history", StoreID: identity, Root: root, Identity: identity, Aliases: []string{}, SchemaDigest: digest, LogicalDigest: digest, ExportDigest: digest, PreconditionDigest: digest, PreconditionsClear: true, Payload: payload, InventoryRequest: inventory, SnapshotRequest: snapshot}
			target := public.MaintenanceTarget{OwnerID: "native-history", StoreID: identity, Root: root}
			mappings := []sqliteguard.Mapping{{SourceIdentity: identity, SourceRoot: root, ProviderNamespace: "provider", RepoRoot: root}}
			mappingDigest, err := sqliteguard.MappingDigest(mappings)
			if err != nil {
				t.Fatal(err)
			}
			plan := sqliteguard.Plan{ID: "unit-plan", SourceFingerprint: digest, MappingDigest: mappingDigest, ProviderNamespace: "provider", RepoRoot: root, Mappings: mappings}
			intentBytes, err := json.Marshal(plan)
			if err != nil {
				t.Fatal(err)
			}
			intent := public.MaintenancePayload{Format: "native-maintenance-m0-plan-v2", Data: intentBytes, Digest: public.MaintenanceBytesDigest(intentBytes)}
			manifest, err := public.MaintenanceManifestDigest(plan.ID, []public.MaintenanceSource{source}, []public.MaintenanceTarget{target})
			if err != nil {
				t.Fatal(err)
			}
			session := public.MaintenanceSession{Target: target, Plan: public.MaintenancePlanRef{PlanID: plan.ID, Digest: intent.Digest, ManifestDigest: manifest}, SessionID: "unit-session", Epoch: "1", PrincipalID: "operator"}
			plan.Maintenance = &public.MaintenanceRequest{Version: 1, Session: session, Sources: []public.MaintenanceSource{source}, Targets: []public.MaintenanceTarget{target}, OperationID: "unit-begin", Payload: intent}
			plan.Maintenance.Session.Epoch = "0"
			if _, err = public.EncodeMaintenanceParams(public.MethodMaintenanceSessionBegin, *plan.Maintenance); err != nil {
				t.Fatal("unit frozen Begin shape malformed", err)
			}
			frozen, err := json.Marshal(plan)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = db.ExecContext(ctx, "UPDATE escalation_owner_control SET phase='maintenance',epoch=1,migration_id=?,source_fingerprint=?,mapping_digest=?,provider_namespace=?,repo_root=?,plan=? WHERE singleton=1", plan.ID, plan.SourceFingerprint, plan.MappingDigest, plan.ProviderNamespace, plan.RepoRoot, frozen); err != nil {
				t.Fatal(err)
			}
			state := sqliteguard.State{Phase: "maintenance", Epoch: 1, Plan: plan}
			image := ""
			if populated {
				image = seedWitnessViewOperation(t, db, root, state, source)
			}
			unexpected := func() error {
				t.Error("read-only view discovery invoked an effect/source callback")
				return errors.New("unexpected callback")
			}
			ports := escalation.M0NativePorts{Admission: func(context.Context, string, sqliteguard.Plan) (escalation.M0Observation, error) {
				return escalation.M0Observation{}, unexpected()
			}, Adhoc: func(context.Context, sqliteguard.Plan) (escalation.M0Observation, error) {
				return escalation.M0Observation{}, unexpected()
			}, Quiescence: func(method string, _ public.MaintenanceRequest) error {
				if method != public.MethodMaintenanceSessionState {
					return unexpected()
				}
				return nil
			}}
			h := fixupOpenNative(t, root, path, intent, session, ports)
			boundary.Enable()
			checked, err := h.State(ctx)
			if err != nil || !reflect.DeepEqual(checked, state) {
				t.Fatal("unit fixture has inconsistent maintenance state", checked, err)
			}
			ordinaryRefuses := func() {
				t.Helper()
				var n int
				err := db.QueryRowContext(ctx, "SELECT singleton FROM escalation_owner_control").Scan(&n)
				var refusal *sqliteguard.MaintenanceError
				if !errors.As(err, &refusal) || refusal.Reason != "owner_unavailable" {
					t.Fatal("ordinary reader escaped maintenance fence", err)
				}
			}
			ordinaryRefuses()
			before := witnessViewMetadata(t, db)
			query := public.MaintenanceRequest{Version: 1, Session: session, Sources: []public.MaintenanceSource{}, Targets: []public.MaintenanceTarget{}, Limit: 1, Payload: public.MaintenancePayload{Format: "maintenance-state-v1", Data: []byte{}, Digest: digest}}
			if _, err = public.EncodeMaintenanceParams(public.MethodMaintenanceSessionState, query); err != nil {
				t.Fatal(err)
			}
			count := 0
			for {
				result, err := h.ReadM0Views(ctx, query)
				if err != nil {
					t.Fatalf("owner metadata view read refused from ordinary caller context: populated=%v cursor=%q: %v", populated, query.Cursor, err)
				}
				wire, err := public.EncodeMaintenanceResult(public.MethodMaintenanceSessionState, result)
				if err != nil {
					t.Fatal(err)
				}
				if _, err = public.DecodeMaintenanceResponse(public.MethodMaintenanceSessionState, query, wire); err != nil {
					t.Fatal(err)
				}
				if !populated {
					if len(result.Sources) != 0 || result.NextCursor != "" || result.SnapshotID != "" {
						t.Fatal("empty retained index changed", result)
					}
					break
				}
				if len(result.Sources) != 1 {
					t.Fatal("populated retained index lost source", result)
				}
				tag := "data"
				if count == 1 {
					tag = "session-proof"
				}
				if count > 1 || result.SnapshotID != fixupView(source.SourceID, tag, image) {
					t.Fatal("populated view binding changed", count, result.SnapshotID)
				}
				q, err := maintenance.DecodeSourceQuery(result.Sources[0].InventoryRequest)
				if err != nil {
					t.Fatal(err)
				}
				expected := source.SourceID
				if count == 1 {
					expected = "session-proof:" + expected
				}
				if q.SourceID != expected || q.Representation != "rows" {
					t.Fatal("nested receipt view query changed", q)
				}
				count++
				if result.NextCursor == "" {
					break
				}
				query.Cursor = result.NextCursor
			}
			if populated && count != 2 {
				t.Fatal("populated retained image did not yield data and proof views", count)
			}
			ordinaryRefuses()
			if after := witnessViewMetadata(t, db); before != after {
				t.Fatal("owner view read changed frozen metadata/receipts")
			}
			t.Log("real guarded owner read succeeded; ordinary reads still fenced; metadata unchanged")
		})
	}
}
func witnessViewMetadata(t *testing.T, db *sql.DB) string {
	t.Helper()
	ctx := sqliteguard.OwnerReadContext(t.Context())
	var phase string
	var epoch, permit int64
	var plan string
	if err := db.QueryRowContext(ctx, "SELECT phase,epoch,permit_active,CAST(plan AS TEXT) FROM escalation_owner_control").Scan(&phase, &epoch, &permit, &plan); err != nil {
		t.Fatal(err)
	}
	rows, err := db.QueryContext(ctx, "SELECT migration_id,step_id,epoch,kind,target_id,command_digest,CAST(original AS TEXT) FROM escalation_owner_receipts ORDER BY step_id")
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s/%d/%d/%s\n", phase, epoch, permit, plan)
	for rows.Next() {
		var id, step, kind, target, command, original string
		var e int64
		if err := rows.Scan(&id, &step, &e, &kind, &target, &command, &original); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&b, "%s/%s/%d/%s/%s/%s/%s\n", id, step, e, kind, target, command, original)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		t.Fatal(err)
	}
	return b.String()
}
func seedWitnessViewOperation(t *testing.T, db *sql.DB, root string, state sqliteguard.State, source public.MaintenanceSource) string {
	t.Helper()
	ctx := t.Context()
	session := state.Plan.Maintenance.Session
	session.Epoch = "1"
	digest := public.MaintenanceBytesDigest(nil)
	req := public.MaintenanceRequest{Version: 1, Session: session, OperationID: "unit-history-snapshot", Payload: source.SnapshotRequest, MaxBytes: 1024}
	request, err := public.EncodeMaintenanceParams(public.MethodMaintenanceSnapshot, req)
	if err != nil {
		t.Fatal(err)
	}
	command, err := public.MaintenanceRequestDigest(public.MethodMaintenanceSnapshot, req)
	if err != nil {
		t.Fatal(err)
	}
	head := public.MaintenanceCheckpoint{Target: session.Target, Plan: session.Plan, SourceID: source.SourceID, SourceIdentity: source.Identity, SourceDigest: digest, ExportDigest: digest, SchemaDigest: digest, CauseReceiptID: "unit-receipt"}
	head.Digest, err = public.MaintenanceCheckpointDigest(head)
	if err != nil {
		t.Fatal(err)
	}
	artifact := public.MaintenanceArtifact{ArtifactID: "unit-image", SourceID: source.SourceID, SourceIdentity: source.Identity, Format: "sqlite-image-v1", SchemaDigest: digest, LogicalDigest: digest, ContentDigest: digest, Data: []byte{}, Complete: true}
	image := fixupImage(session, artifact)
	result := fixupResult(req, state)
	result.SnapshotID = fixupView(source.SourceID, "image", image)
	result.Artifacts = []public.MaintenanceArtifact{artifact}
	result.Checkpoints = []public.MaintenanceCheckpoint{head}
	exported := fixupExport(req, source, head, result.SnapshotID, "snapshot", req.Payload)
	exported.ArtifactID = artifact.ArtifactID
	exported.ArtifactDigest = digest
	result.Exports = []public.MaintenanceExport{exported}
	result.Receipts = []public.MaintenanceReceipt{{ReceiptID: "unit-receipt", OperationID: req.OperationID, CommandDigest: command, Epoch: "1", AcknowledgedAt: timefmt.Format(time.Unix(1700000000, 0)), PayloadDigest: req.Payload.Digest, BeforeCheckpoints: []public.MaintenanceCheckpoint{}, AfterCheckpoints: []public.MaintenanceCheckpoint{head}}}
	result.Receipts[0].ResultDigest, err = public.MaintenanceResultDigest(public.MethodMaintenanceSnapshot, result)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := public.EncodeMaintenanceResult(public.MethodMaintenanceSnapshot, result)
	if err != nil {
		t.Fatal("unit original result malformed", err)
	}
	if _, err = public.DecodeMaintenanceResponse(public.MethodMaintenanceSnapshot, req, encoded); err != nil {
		t.Fatal(err)
	}
	stored, err := json.Marshal(fixupOperation{Version: 1, Method: public.MethodMaintenanceSnapshot, Fingerprint: state.Plan.SourceFingerprint, Request: request, Result: encoded})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.ExecContext(ctx, "INSERT INTO escalation_owner_receipts VALUES(?,?,?,?,?,?,?)", state.Plan.ID, "maintenance:operation:"+public.MaintenanceBytesDigest([]byte(req.OperationID)), 1, "inventory", state.Plan.ID, command, stored); err != nil {
		t.Fatal(err)
	}
	key := public.MaintenanceBytesDigest([]byte("unit-artifact-key"))
	path := filepath.Join(root, "maintenance", key, "snapshot")
	if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, []byte{}, 0600); err != nil {
		t.Fatal(err)
	}
	identity, err := sqliteguard.FileIdentity(path)
	if err != nil {
		t.Fatal(err)
	}
	a, err := json.Marshal(sqliteguard.SnapshotArtifact{Path: path, Fingerprint: digest, Digest: digest, Identity: identity})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.ExecContext(ctx, "INSERT INTO escalation_owner_receipts VALUES(?,?,?,?,?,?,?)", state.Plan.ID, "maintenance:artifact:"+public.MaintenanceBytesDigest([]byte(req.OperationID)), 1, "inventory", state.Plan.ID, key, a); err != nil {
		t.Fatal(err)
	}
	return image
}

// These are deterministic owner-metadata unit fixtures, not a native census or
// a successful public Begin. Production effect/source ports are not bypassed by
// a new hook: tests compose the already-existing owner constructors/ports only.
func fixupHash(v any) string { b, _ := json.Marshal(v); return public.MaintenanceBytesDigest(b) }
func fixupImage(s public.MaintenanceSession, a public.MaintenanceArtifact) string {
	return fixupHash([]any{1, s.Target, s.Plan.PlanID, s.Plan.ManifestDigest, a.SourceIdentity, a.ArtifactID, a.ContentDigest})
}
func fixupView(source, tag, image string) string {
	return "m0v:" + fixupHash([]any{1, source, tag, image})
}
func fixupResult(p public.MaintenanceRequest, s sqliteguard.State) public.MaintenanceResult {
	return public.MaintenanceResult{Version: 1, Session: p.Session, Phase: s.Phase, Sources: []public.MaintenanceSource{}, Receipts: []public.MaintenanceReceipt{}, Checkpoints: []public.MaintenanceCheckpoint{}, Commands: []public.MaintenanceCommand{}, RequiredSources: []string{}, Artifacts: []public.MaintenanceArtifact{}, Exports: []public.MaintenanceExport{}, Payload: p.Payload}
}

type fixupOperation struct {
	Version     int             `json:"version"`
	Method      string          `json:"method"`
	Fingerprint string          `json:"fingerprint"`
	Request     json.RawMessage `json:"request"`
	Result      json.RawMessage `json:"result"`
}

func fixupExport(p public.MaintenanceRequest, s public.MaintenanceSource, h public.MaintenanceCheckpoint, v, kind string, payload public.MaintenancePayload) public.MaintenanceExport {
	return public.MaintenanceExport{Issuer: public.MaintenanceTarget{OwnerID: s.OwnerID, StoreID: s.StoreID, Root: s.Root}, PlanID: p.Session.Plan.PlanID, ManifestDigest: p.Session.Plan.ManifestDigest, SourceID: s.SourceID, SourceIdentity: s.Identity, SnapshotID: v, Kind: kind, DatasetDigest: public.MaintenanceBytesDigest(nil), Complete: true, Checkpoint: h, Payload: payload}
}
func fixupOpenNative(t *testing.T, root, path string, intent public.MaintenancePayload, session public.MaintenanceSession, ports escalation.M0NativePorts) *escalation.M0NativeOwner {
	t.Helper()
	p := public.MaintenanceRequest{Version: 1, Session: session, Sources: []public.MaintenanceSource{}, Targets: []public.MaintenanceTarget{}, Prepare: true, Limit: 1, Payload: intent}
	p.Session.Epoch = "0"
	h, err := escalation.OpenM0Owner(t.Context(), path, p, ports)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := h.Close(); err != nil {
			t.Error(err)
		}
	})
	return h
}
func fixupPrepareWitness(t *testing.T) (*escalation.M0NativeOwner, *sql.DB, sqliteguard.State, public.MaintenanceRequest) {
	t.Helper()
	ctx := t.Context()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "daemon.db")
	s, err := escalation.NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	identity, err := sqliteguard.FileIdentity(path)
	if err != nil {
		t.Fatal(err)
	}
	digest := public.MaintenanceBytesDigest(nil)
	mappings := []sqliteguard.Mapping{{SourceIdentity: identity, SourceRoot: root, ProviderNamespace: "provider", RepoRoot: root}}
	md, err := sqliteguard.MappingDigest(mappings)
	if err != nil {
		t.Fatal(err)
	}
	plan := sqliteguard.Plan{ID: "unit-plan", SourceFingerprint: digest, MappingDigest: md, ProviderNamespace: "provider", RepoRoot: root, Mappings: mappings}
	raw, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	intent := public.MaintenancePayload{Format: "native-maintenance-m0-plan-v2", Data: raw, Digest: public.MaintenanceBytesDigest(raw)}
	session := public.MaintenanceSession{Target: public.MaintenanceTarget{OwnerID: "native-history", StoreID: identity, Root: root}, Plan: public.MaintenancePlanRef{PlanID: plan.ID, ManifestDigest: digest, Digest: intent.Digest}, SessionID: "unit-session", Epoch: "0", PrincipalID: "operator"}
	observe := func(id string, witness bool) escalation.M0Observation {
		rows := maintenance.SourceRows{Version: 1, SourceID: id, SchemaDigest: digest, RecordFormats: []string{}, RecordIDs: []string{}, Ordinals: []uint64{}, Records: [][]byte{}}
		if witness {
			rows.RecordFormats = []string{"adhoc-provenance-v1", "adhoc-witness-v1"}
			rows.RecordIDs = []string{"provenance", "witness"}
			rows.Ordinals = []uint64{0, 1}
			rows.Records = [][]byte{[]byte("unit-provenance"), []byte("unit-witness")}
		}
		payload, err := maintenance.EncodeSourceRows(rows)
		if err != nil {
			t.Fatal(err)
		}
		return escalation.M0Observation{Source: public.MaintenanceSource{SourceID: id, SchemaDigest: digest, LogicalDigest: digest, PreconditionsClear: true}, Pages: []public.MaintenancePayload{payload}, EvidenceDigest: digest, Total: uint64(len(rows.Records))}
	}
	ports := escalation.M0NativePorts{Admission: func(context.Context, string, sqliteguard.Plan) (escalation.M0Observation, error) {
		return observe("admission:"+identity, false), nil
	}, Adhoc: func(context.Context, sqliteguard.Plan) (escalation.M0Observation, error) {
		return observe("adhoc:"+identity, true), nil
	}, Quiescence: func(method string, _ public.MaintenanceRequest) error {
		if method == public.MethodMaintenanceSessionBegin {
			t.Fatal("metadata unit attempted public Begin")
		}
		return nil
	}}
	h := fixupOpenNative(t, root, path, intent, session, ports)
	prepare := public.MaintenanceRequest{Version: 1, Session: session, Prepare: true, Limit: 1, Sources: []public.MaintenanceSource{}, Targets: []public.MaintenanceTarget{}, Payload: intent}
	prepared, err := h.Prepare(ctx, prepare)
	if err != nil {
		t.Fatal(err)
	}
	begin := prepare
	begin.Prepare = false
	begin.Limit = 0
	begin.OperationID = "unit-begin"
	begin.Payload = prepared.Payload
	begin.Session.Plan.Digest = prepared.Payload.Digest
	begin.Sources = prepared.Sources
	begin.Targets = []public.MaintenanceTarget{session.Target}
	begin.Session.Plan.ManifestDigest, err = public.MaintenanceManifestDigest(plan.ID, begin.Sources, begin.Targets)
	if err != nil {
		t.Fatal(err)
	}
	plan, err = escalation.DecodeM0Plan(prepared.Payload)
	if err != nil {
		t.Fatal(err)
	}
	plan.Maintenance = &begin
	frozen, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.ExecContext(ctx, "UPDATE escalation_owner_control SET phase='maintenance',epoch=1,migration_id=?,source_fingerprint=?,mapping_digest=?,provider_namespace=?,repo_root=?,plan=? WHERE singleton=1", plan.ID, plan.SourceFingerprint, plan.MappingDigest, plan.ProviderNamespace, plan.RepoRoot, frozen); err != nil {
		t.Fatal(err)
	}
	state := sqliteguard.State{Phase: "maintenance", Epoch: 1, Plan: plan}
	current := begin
	current.Session.Epoch = "1"
	result := fixupResult(current, state)
	for _, source := range begin.Sources {
		head := public.MaintenanceCheckpoint{Target: current.Session.Target, Plan: current.Session.Plan, SourceID: source.SourceID, SourceIdentity: source.Identity, SourceDigest: source.LogicalDigest, ExportDigest: source.ExportDigest, SchemaDigest: source.SchemaDigest, CauseReceiptID: "unit-begin-receipt"}
		head.Digest, err = public.MaintenanceCheckpointDigest(head)
		if err != nil {
			t.Fatal(err)
		}
		result.Checkpoints = append(result.Checkpoints, head)
		record, err := json.Marshal(struct {
			Version    int                          `json:"version"`
			Checkpoint public.MaintenanceCheckpoint `json:"checkpoint"`
		}{1, head})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = db.ExecContext(ctx, "INSERT INTO escalation_owner_receipts VALUES(?,?,?,?,?,?,?)", plan.ID, "maintenance:checkpoint:"+public.MaintenanceBytesDigest([]byte(source.SourceID))+":0", 1, "inventory", source.SourceID, head.Digest, record); err != nil {
			t.Fatal(err)
		}
	}
	fixupStoreOperation(t, db, state, public.MethodMaintenanceSessionBegin, begin, &result, "unit-begin-receipt")
	var history, witness public.MaintenanceSource
	for _, source := range begin.Sources {
		if strings.HasPrefix(source.SourceID, "history:") {
			history = source
		}
		if strings.HasPrefix(source.SourceID, "adhoc:") {
			witness = source
		}
	}
	image := seedWitnessViewOperation(t, db, root, state, history)
	inventory := public.MaintenanceRequest{Version: 1, Session: current.Session, Payload: witness.InventoryRequest, SnapshotID: fixupView(witness.SourceID, "witness-transport", image), Limit: 64}
	if _, err = public.EncodeMaintenanceParams(public.MethodMaintenanceSourceInventory, inventory); err != nil {
		t.Fatal(err)
	}
	return h, db, state, inventory
}
func fixupStoreOperation(t *testing.T, db *sql.DB, state sqliteguard.State, method string, request public.MaintenanceRequest, result *public.MaintenanceResult, receiptID string) {
	t.Helper()
	wire, err := public.EncodeMaintenanceParams(method, request)
	if err != nil {
		t.Fatal(err)
	}
	command, err := public.MaintenanceRequestDigest(method, request)
	if err != nil {
		t.Fatal(err)
	}
	result.Receipts = []public.MaintenanceReceipt{{ReceiptID: receiptID, OperationID: request.OperationID, CommandDigest: command, Epoch: "1", AcknowledgedAt: timefmt.Format(time.Unix(1700000000, 0)), PayloadDigest: result.Payload.Digest, BeforeCheckpoints: []public.MaintenanceCheckpoint{}, AfterCheckpoints: result.Checkpoints}}
	result.Receipts[0].ResultDigest, err = public.MaintenanceResultDigest(method, *result)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := public.EncodeMaintenanceResult(method, *result)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = public.DecodeMaintenanceResponse(method, request, encoded); err != nil {
		t.Fatal(err)
	}
	record, err := json.Marshal(fixupOperation{Version: 1, Method: method, Fingerprint: state.Plan.SourceFingerprint, Request: wire, Result: encoded})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.ExecContext(t.Context(), "INSERT INTO escalation_owner_receipts VALUES(?,?,?,?,?,?,?)", state.Plan.ID, "maintenance:operation:"+public.MaintenanceBytesDigest([]byte(request.OperationID)), 1, "inventory", state.Plan.ID, command, record); err != nil {
		t.Fatal(err)
	}
}

func TestWitnessFenceCauseAttribution(t *testing.T) {
	path := filepath.Join(t.TempDir(), "owner.db")
	db, boundary, err := sqliteguard.Open(path, "control", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	_, err = db.Exec(`CREATE TABLE control(singleton INTEGER PRIMARY KEY,phase TEXT,epoch INTEGER,permit_active INTEGER,migration_id TEXT,source_fingerprint TEXT,mapping_digest TEXT,provider_namespace TEXT,repo_root TEXT,plan TEXT);INSERT INTO control VALUES(1,'maintenance',1,0,'','','','','','{}');`)
	if err != nil {
		t.Fatal(err)
	}
	boundary.Enable()
	var n int
	err = db.QueryRowContext(t.Context(), "SELECT singleton FROM control").Scan(&n)
	var stable *sqliteguard.MaintenanceError
	if !errors.As(err, &stable) || stable.Reason != "owner_unavailable" || err.Error() != "store maintenance refused: owner_unavailable" {
		t.Fatal("fence public refusal changed", err)
	}
	var branches interface{ Unwrap() []error }
	if !errors.As(err, &branches) || len(branches.Unwrap()) != 2 {
		t.Fatal("owner fence cause lost", err)
	}
	var detail *sqliteguard.MaintenanceError
	if !errors.As(branches.Unwrap()[1], &detail) || detail.Reason != "read_fence_nonlegacy" || !errors.Is(err, detail) {
		t.Fatal("owner fence typed cause lost", err)
	}
}
func TestWitnessStateRequestProjection(t *testing.T) {
	input, err := os.ReadFile(filepath.Join(m0Repository(t), "internal/daemon/escalation/maintenance_sources.go"))
	if err != nil {
		t.Fatal(err)
	}
	file, err := parser.ParseFile(token.NewFileSet(), "maintenance_sources.go", input, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "witnessM0Transport" {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			a, ok := n.(*ast.AssignStmt)
			if !ok || len(a.Lhs) != 1 {
				return true
			}
			id, ok := a.Lhs[0].(*ast.Ident)
			if !ok || id.Name != "stateRequest" || a.Tok != token.DEFINE {
				return true
			}
			found = true
			if len(a.Rhs) != 1 {
				t.Fatal("witness State request must be explicit")
			}
			lit, ok := a.Rhs[0].(*ast.CompositeLit)
			if !ok {
				t.Fatal("witness State request must be explicit; Inventory copy restored")
			}
			allowed := map[string]bool{"Version": true, "Session": true, "OperationID": true, "Sources": true, "Targets": true, "Limit": true, "Cursor": true, "Prepare": true, "Payload": true}
			for _, elt := range lit.Elts {
				kv, ok := elt.(*ast.KeyValueExpr)
				if !ok {
					t.Fatal("witness State request must use named State fields")
				}
				key := kv.Key.(*ast.Ident).Name
				if !allowed[key] {
					t.Fatal("Inventory-only field in State projection", key)
				}
			}
			return true
		})
	}
	if !found {
		t.Fatal("witness State request projection missing")
	}
}

func TestWitnessOwnerReadCauseAttribution(t *testing.T) {
	path := filepath.Join(t.TempDir(), "owner.db")
	db, boundary, err := sqliteguard.Open(path, "control", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	boundary.Enable()
	var n int
	err = db.QueryRowContext(t.Context(), "SELECT 1").Scan(&n)
	var stable *sqliteguard.MaintenanceError
	if !errors.As(err, &stable) || stable.Reason != "state_unavailable" || err.Error() != "store maintenance refused: state_unavailable" {
		t.Fatal("owner-read public refusal changed", err)
	}
	var branches interface{ Unwrap() []error }
	if !errors.As(err, &branches) || len(branches.Unwrap()) != 2 {
		t.Fatal("owner read cause lost", err)
	}
	detail := branches.Unwrap()[1]
	var native *sqlite.Error
	if !errors.As(detail, &native) || !errors.Is(err, native) || detail.Error() != "sqliteguard.ownerReadError: owner evidence read failed" || strings.Contains(detail.Error(), "control") {
		t.Fatal("owner-read cause is not typed/redacted", err)
	}
}
