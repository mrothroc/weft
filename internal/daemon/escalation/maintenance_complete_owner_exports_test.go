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
	"go/types"
	"maps"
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
	"wefthq.dev/weft/tools/m0source"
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

type m0SourceInput = m0source.Input
type m0SourceDefinition = m0source.Definition
type m0SourceDisposition = m0source.Disposition

const m0ReviewedPath = m0source.ReviewedPath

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
	inputs, _, err := m0source.ReadInputs(root)
	return inputs, err
}

func deriveM0SourceInventory(t *testing.T, inputs []m0SourceInput) ([]m0SourceDefinition, error) {
	return m0source.Derive(m0Repository(t), inputs)
}

func compareM0SourceCoverage(actual []m0SourceDefinition, reviewed []m0SourceDisposition) error {
	_, err := reconcileM0SourceCoverage(actual, reviewed, false, false)
	return err
}

func refreshM0SourceCoverage(actual []m0SourceDefinition, reviewed []m0SourceDisposition, allowBodies bool) ([]m0SourceDisposition, error) {
	return reconcileM0SourceCoverage(actual, reviewed, true, allowBodies)
}

func reviewCandidate(def m0SourceDefinition) string {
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
			newSymbols = append(newSymbols, "NEW unregistered migration-source creator: "+key+reviewCandidate(definition))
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
			label += " (" + record.Class + " requires manual review of production coverage and proof)" + reviewCandidate(definition)
		}
		switch {
		case record.Platform != definition.Platform:
			if record.Class == "" {
				label += reviewCandidate(definition)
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

// Generated declarations are deliberately outside the source inventory. Validate
// their shape and each reviewed field independently of the generator.
func checkM0ProductionCoverageRecords(root string, generated []string, reviewed []m0SourceDisposition) error {
	tables := []struct{ path, pkg, name, proof string }{
		{"internal/daemon/escalation/m0_coverage_sites_generated.go", "escalation", "m0NativeCoverageSites", "native-m0-session-artifact-v1"},
		{"plugins/weft-local/internal/storage/sqlite/m0_coverage_sites_generated.go", "sqlite", "m0ProviderCoverageSites", "provider-m0-existing-session-v1"},
	}
	// A new generated marker must not silently remove arbitrary code from review.
	slices.Sort(generated)
	if !slices.Equal(generated, []string{tables[0].path, tables[1].path}) {
		return fmt.Errorf("unexpected M0 generated file set: %v", generated)
	}
	expected := map[string]m0SourceDisposition{}
	for _, record := range reviewed {
		if record.Class != "" {
			expected[record.Path+":"+record.Symbol] = record
		}
	}
	for _, table := range tables {
		data, err := os.ReadFile(filepath.Join(root, table.path))
		if err != nil {
			return err
		}
		if err = checkM0Table(data, table.pkg, table.name, table.proof, expected); err != nil {
			return fmt.Errorf("%s: %w", table.path, err)
		}
	}
	if len(expected) != 0 {
		return fmt.Errorf("production coverage omits %d reviewed sites", len(expected))
	}
	return nil
}

func checkM0Table(data []byte, pkg, name, proof string, expected map[string]m0SourceDisposition) error {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, name, data, parser.ParseComments)
	if err != nil {
		return err
	}
	if !ast.IsGenerated(file) || !bytes.HasPrefix(data, []byte("// Code generated by gen-m0-coverage-tables; DO NOT EDIT.\n")) || file.Name.Name != pkg || len(file.Decls) != 1 {
		return fmt.Errorf("invalid generated header, package or declarations")
	}
	decl, ok := file.Decls[0].(*ast.GenDecl)
	if !ok || decl.Tok != token.VAR || len(decl.Specs) != 1 {
		return fmt.Errorf("expected one coverage variable")
	}
	value, ok := decl.Specs[0].(*ast.ValueSpec)
	if !ok || len(value.Names) != 1 || value.Names[0].Name != name || value.Type != nil || len(value.Values) != 1 {
		return fmt.Errorf("expected %s", name)
	}
	literal, ok := value.Values[0].(*ast.CompositeLit)
	if !ok || len(literal.Elts) == 0 || types.ExprString(literal.Type) != "[]m0CoverageSite" {
		return fmt.Errorf("expected nonempty []m0CoverageSite")
	}
	var previous []string
	lastLine := fset.Position(literal.Lbrace).Line
	for _, element := range literal.Elts {
		line := fset.Position(element.Pos()).Line
		record, ok := element.(*ast.CompositeLit)
		if !ok || record.Type != nil || len(record.Elts) != 6 || line <= lastLine || fset.Position(record.End()).Line != line {
			return fmt.Errorf("expected one six-field site on line %d", line)
		}
		lastLine = line
		fields := map[string]string{}
		for _, entry := range record.Elts {
			kv, ok := entry.(*ast.KeyValueExpr)
			if !ok {
				return fmt.Errorf("unkeyed coverage record on line %d", line)
			}
			key, named := kv.Key.(*ast.Ident)
			basic, inert := kv.Value.(*ast.BasicLit)
			if !named || !inert || basic.Kind != token.STRING {
				return fmt.Errorf("expected literal coverage field on line %d", line)
			}
			text, err := strconv.Unquote(basic.Value)
			if err != nil {
				return err
			}
			fields[key.Name] = text
		}
		order := []string{fields["Class"], fields["Path"], fields["Symbol"], fields["Platform"]}
		if slices.Compare(previous, order) >= 0 {
			return fmt.Errorf("unordered coverage on line %d", line)
		}
		previous = order
		key := fields["Path"] + ":" + fields["Symbol"]
		r, ok := expected[key]
		if !ok || r.ProofRevision != proof || !maps.Equal(fields, map[string]string{
			"Class": r.Class, "Path": r.Path, "Symbol": r.Symbol, "Platform": r.Platform, "DefinitionDigest": r.Digest, "ProofRevision": r.ProofRevision,
		}) {
			return fmt.Errorf("production coverage/proof mismatch: %s", key)
		}
		delete(expected, key)
	}
	return nil
}

func m0Reviewed(t *testing.T) []m0SourceDisposition {
	t.Helper()
	out, err := m0source.LoadReviewed(filepath.Join(m0Repository(t), m0ReviewedPath))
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
			if out, err := m0source.LoadReviewed(path); err == nil || !strings.HasPrefix(err.Error(), tc.message) || out != nil {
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
			if out, err := m0source.LoadReviewed(path); err == nil || !strings.HasPrefix(err.Error(), "m0 source reviewed: read failed:") || out != nil {
				t.Fatalf("reviewed loader admitted %s input: %v %v", name, out, err)
			}
		})
	}
}
func TestM0SourceCoverageInventory(t *testing.T) {
	inputs, generated, err := m0source.ReadInputs(m0Repository(t))
	if err != nil {
		t.Fatal(err)
	}
	actual, err := deriveM0SourceInventory(t, inputs)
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
	if err = checkM0ProductionCoverageRecords(m0Repository(t), generated, reviewed); err != nil {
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
	before, err := deriveM0SourceInventory(t, []m0SourceInput{{Path: path, Data: []byte(`package fixture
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
	after, err := deriveM0SourceInventory(t, []m0SourceInput{{Path: path, Data: []byte(`package fixture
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
		defs, err := deriveM0SourceInventory(t, []m0SourceInput{{Path: path, Data: []byte(source)}})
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
		allowBodies             bool
		classified              string
	}{
		{name: "imports", source: importEdit},
		{name: "unrelated classified", source: importEdit, classified: "body"},
		{name: "body requires opt-in", source: bodyEdit, wantError: "BODY"},
		{name: "explicit body", source: bodyEdit, allowBodies: true},
		{name: "classified body", source: bodyEdit, allowBodies: true, classified: "body", wantError: "E29"},
		{name: "classified imports", source: importEdit, classified: "imports", wantError: "E29"},
		{name: "new creator", source: importEdit + "func newCreator() {}\n", allowBodies: true, wantError: "NEW unregistered migration-source creator: " + path + ":newCreator"},
		{name: "platform", source: "//go:build linux\n\n" + source, allowBodies: true, wantError: "PLATFORM"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prior := slices.Clone(reviewed)
			for i := range prior {
				if prior[i].Symbol == tc.classified {
					prior[i].Class, prior[i].ProofRevision, prior[i].ExclusionReason = "E29", "proof-v1", ""
				}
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

// Resolve by declaration, so formatting and file moves do not change the fixture.
func nativeM0Function(t *testing.T, inputs []m0SourceInput, name string) (*m0SourceInput, *token.FileSet, *ast.FuncDecl) {
	t.Helper()
	fset := token.NewFileSet()
	var source *m0SourceInput
	var fn *ast.FuncDecl
	for i, input := range inputs {
		if filepath.ToSlash(filepath.Dir(input.Path)) != "internal/daemon/escalation" {
			continue
		}
		file, err := parser.ParseFile(fset, input.Path, input.Data, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			candidate, ok := decl.(*ast.FuncDecl)
			if !ok || candidate.Recv != nil || candidate.Name.Name != name {
				continue
			}
			if fn != nil {
				t.Fatalf("ambiguous declaration %s", name)
			}
			source, fn = &inputs[i], candidate
		}
	}
	if fn == nil || fn.Body == nil {
		t.Fatalf("missing function %s", name)
	}
	return source, fset, fn
}

func TestM0SourceInventoryRejectsAddedCreator(t *testing.T) {
	inputs, err := readM0SourceInputs(m0Repository(t))
	if err != nil {
		t.Fatal(err)
	}
	source, fset, fn := nativeM0Function(t, inputs, "m0NativeCoverage")
	start := fset.Position(fn.Body.Lbrace).Offset + 1
	source.Data = slices.Insert(source.Data, start, []byte("\n_ = m0UnregisteredCreator(\"\")\n")...)
	source.Data = append(source.Data, []byte("\nfunc m0UnregisteredCreator(path string) error { return os.MkdirAll(path,0700) }\n")...)
	actual, err := deriveM0SourceInventory(t, inputs)
	if err != nil {
		t.Fatal(err)
	}
	want := "NEW unregistered migration-source creator: " + source.Path + ":m0UnregisteredCreator"
	if err = compareM0SourceCoverage(actual, m0Reviewed(t)); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("unregistered migration-source creator accepted: %v", err)
	}
}

func TestM0SourceInventoryRejectsChangedDefinition(t *testing.T) {
	inputs, err := readM0SourceInputs(m0Repository(t))
	if err != nil {
		t.Fatal(err)
	}
	source, fset, fn := nativeM0Function(t, inputs, "m0NativeCoverage")
	var check *ast.BinaryExpr
	for node := range ast.Preorder(fn.Body) {
		expr, ok := node.(*ast.BinaryExpr)
		if ok && types.ExprString(expr.X) == "len(covered)" && types.ExprString(expr.Y) == "0" {
			if check != nil {
				t.Fatal("ambiguous empty coverage check")
			}
			check = expr
		}
	}
	if check == nil {
		t.Fatal("missing empty coverage check")
	}
	pos := fset.Position(check.OpPos).Offset
	replacement := token.LSS
	if check.Op == token.LSS {
		// Avoid restoring the reviewed equality during a real less-than mutation.
		replacement = token.GTR
	}
	source.Data = slices.Replace(source.Data, pos, pos+len(check.Op.String()), []byte(replacement.String())...)
	actual, err := deriveM0SourceInventory(t, inputs)
	if err != nil {
		t.Fatal(err)
	}
	reviewed := m0Reviewed(t)
	want := "BODY changed migration-source definition: " + source.Path + ":" + fn.Name.Name
	if err = compareM0SourceCoverage(actual, reviewed); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("changed migration-source definition accepted: %v", err)
	}
	if _, err = refreshM0SourceCoverage(actual, reviewed, true); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("classified change refreshed without review: %v", err)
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
	inputs, err := readM0SourceInputs(m0Repository(t))
	if err != nil {
		t.Fatal(err)
	}
	_, _, fn := nativeM0Function(t, inputs, "witnessM0Transport")
	found := false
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

func TestM0ScannerSkipsGeneratedTableFiles(t *testing.T) {
	root := t.TempDir()
	write := func(name, data string) {
		t.Helper()
		filename := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(filename), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filename, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("internal/daemon/escalation/testdata/m0-source-inputs.txt", "native/\nprovider/\n")
	live := m0SourceInput{Path: "native/live_generated.go", Data: []byte("package escalation\nfunc live() {}\n")}
	write(live.Path, string(live.Data))
	want, err := deriveM0SourceInventory(t, []m0SourceInput{live})
	if err != nil || len(want) != 1 {
		t.Fatalf("unmarked source: %v %v", want, err)
	}
	d := want[0]
	reviewed := []m0SourceDisposition{{Path: d.Path, Symbol: d.Symbol, Platform: d.Platform, Digest: d.Digest, BodyDigest: d.BodyDigest, ExclusionReason: "fixture"}}
	for _, digit := range []string{"a", "b"} {
		direct := []m0SourceInput{live}
		for _, table := range []struct{ dir, pkg, name string }{
			{"native", "escalation", "m0NativeCoverageSites"},
			{"provider", "sqlite", "m0ProviderCoverageSites"},
		} {
			name := table.dir + "/m0_coverage_sites_generated.go"
			data := fmt.Sprintf(`// Code generated by gen-m0-coverage-tables; DO NOT EDIT.
package %s
var %s = []m0CoverageSite{
 {Class:"E29",Path:"x",Symbol:"y",Platform:"z",DefinitionDigest:%q,ProofRevision:"proof"},
}
`, table.pkg, table.name, strings.Repeat(digit, 64))
			write(name, data)
			expected := map[string]m0SourceDisposition{
				"x:y": {Class: "E29", Path: "x", Symbol: "y", Platform: "z", Digest: strings.Repeat("a", 64), ProofRevision: "proof"},
			}
			err := checkM0Table([]byte(data), table.pkg, table.name, "proof", expected)
			if digit == "a" && err != nil {
				t.Fatal(err)
			}
			if digit == "b" && (err == nil || !strings.Contains(err.Error(), "production coverage/proof mismatch: x:y")) {
				t.Fatalf("edited table escaped independent check: %v", err)
			}
			direct = append(direct, m0SourceInput{Path: name, Data: []byte(data)})
		}
		inputs, err := readM0SourceInputs(root)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(inputs, []m0SourceInput{live}) {
			t.Errorf("reader included generated tables: got %d inputs, want 1", len(inputs))
		}
		for _, batch := range [][]m0SourceInput{inputs, direct} {
			actual, err := deriveM0SourceInventory(t, batch)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(actual, want) {
				t.Errorf("generated table changed inventory: %v", actual)
			}
			if err = compareM0SourceCoverage(actual, reviewed); err != nil {
				t.Errorf("unexpected inventory drift: %v", err)
			}
		}
	}
}
