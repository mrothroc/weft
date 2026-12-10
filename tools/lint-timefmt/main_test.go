package main

import (
	"os"
	"path/filepath"
	"testing"
)

func fixtureConfig() config {
	return config{waiverMarker: "timefmt-format-allow:"}
}

func writeFixture(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for rel, source := range files {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(source), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestRealRepositoryPassesAndIsNonVacuous(t *testing.T) {
	root := filepath.Join("..", "..")
	report, err := scan(root, productionConfig)
	if err != nil {
		t.Fatalf("scan real repository: %v", err)
	}
	if report.filesParsed == 0 || report.formatCalls == 0 {
		t.Fatalf("real scan is vacuous: %+v", report)
	}
	if code := run(root, productionConfig); code != 0 {
		t.Fatalf("real repository guard exit = %d, want 0; report = %+v", code, report)
	}
}

func TestFiresOnRawRFC3339NanoFormat(t *testing.T) {
	root := writeFixture(t, map[string]string{
		"store.go": `package store
import "time"
func f(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }
`,
	})
	if code := run(root, fixtureConfig()); code != 1 {
		t.Fatalf("guard exit = %d, want violation exit 1", code)
	}
}

func TestFiresOnRawRFC3339Format(t *testing.T) {
	root := writeFixture(t, map[string]string{
		"store.go": `package store
import "time"
func f(t time.Time) string { return t.UTC().Format(time.RFC3339) }
`,
	})
	if code := run(root, fixtureConfig()); code != 1 {
		t.Fatalf("guard exit = %d, want violation exit 1", code)
	}
}

func TestFiresOnNonCanonicalRawLayout(t *testing.T) {
	root := writeFixture(t, map[string]string{
		"store.go": `package store
import "time"
func f(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05Z07:00") }
`,
	})
	if code := run(root, fixtureConfig()); code != 1 {
		t.Fatalf("guard exit = %d, want violation exit 1", code)
	}
}

func TestAcceptsCanonicalRawLayout(t *testing.T) {
	root := writeFixture(t, map[string]string{
		"store.go": `package store
import "time"
func f(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000000000Z07:00") }
`,
	})
	if code := run(root, fixtureConfig()); code != 0 {
		t.Fatalf("guard exit = %d, want 0", code)
	}
}

func TestAcceptsTimefmtFormat(t *testing.T) {
	root := writeFixture(t, map[string]string{
		"store.go": `package store
import "time"
func Format(t time.Time) string { return "" }
type formatter struct{}
func (formatter) Format(string) string { return "" }
func f(t time.Time, someLayoutVar string) {
	_ = Format(t)
	var foo formatter
	_ = foo.Format(someLayoutVar)
}
`,
	})
	if code := run(root, fixtureConfig()); code != 0 {
		t.Fatalf("guard exit = %d, want 0", code)
	}
}

func TestAcceptsParseNotFlagged(t *testing.T) {
	root := writeFixture(t, map[string]string{
		"store.go": `package store
import "time"
func f(t time.Time, layout, s string) {
	_, _ = time.Parse(time.RFC3339Nano, s)
	_ = t.Format(layout)
}
`,
	})
	if code := run(root, fixtureConfig()); code != 0 {
		t.Fatalf("guard exit = %d, want 0", code)
	}
}

func TestWaiverSuppresses(t *testing.T) {
	root := writeFixture(t, map[string]string{
		"store.go": `package store
import "time"
func f(t time.Time) string {
	// timefmt-format-allow: wire ping payload parsed back
	return t.UTC().Format(time.RFC3339Nano)
}
`,
	})
	if code := run(root, fixtureConfig()); code != 0 {
		t.Fatalf("guard exit = %d, want 0", code)
	}
}

func TestWaiverRequiresReason(t *testing.T) {
	root := writeFixture(t, map[string]string{
		"store.go": `package store
import "time"
func f(t time.Time) string {
	// timefmt-format-allow:
	return t.UTC().Format(time.RFC3339Nano)
}
`,
	})
	if code := run(root, fixtureConfig()); code != 2 {
		t.Fatalf("guard exit = %d, want invalid-waiver exit 2", code)
	}
}

// --- False-negative gap closures (release review batch 4) ---

// Gap 1: an aliased time import. The offender writes t.RFC3339Nano where t is a
// rename of the time package; a matcher keyed on the literal "time" misses it.
func TestFiresOnAliasedTimeImport(t *testing.T) {
	root := writeFixture(t, map[string]string{
		"store.go": `package store
import t "time"
func f(x t.Time) string { return x.UTC().Format(t.RFC3339Nano) }
`,
	})
	if code := run(root, fixtureConfig()); code != 1 {
		t.Fatalf("guard exit = %d, want violation exit 1 (aliased time import)", code)
	}
}

// Gap 2: variable indirection. The layout is bound to a local before use, so the
// argument at the Format call site is an identifier, not a selector/literal.
func TestFiresOnVariableIndirection(t *testing.T) {
	root := writeFixture(t, map[string]string{
		"store.go": `package store
import "time"
func f(x time.Time) string {
	layout := time.RFC3339Nano
	return x.UTC().Format(layout)
}
`,
	})
	if code := run(root, fixtureConfig()); code != 1 {
		t.Fatalf("guard exit = %d, want violation exit 1 (variable indirection)", code)
	}
}

// Gap 2 (const, package scope): the layout is a package-level const referenced
// from inside a function.
func TestFiresOnPackageConstIndirection(t *testing.T) {
	root := writeFixture(t, map[string]string{
		"store.go": `package store
import "time"
const layout = time.RFC3339
func f(x time.Time) string { return x.UTC().Format(layout) }
`,
	})
	if code := run(root, fixtureConfig()); code != 1 {
		t.Fatalf("guard exit = %d, want violation exit 1 (package-const indirection)", code)
	}
}

// Both gaps combined, plus a chained binding (b := a), exercising the fixpoint.
func TestFiresOnAliasedChainedIndirection(t *testing.T) {
	root := writeFixture(t, map[string]string{
		"store.go": `package store
import clock "time"
func f(x clock.Time) string {
	a := clock.RFC3339
	b := a
	return x.UTC().Format(b)
}
`,
	})
	if code := run(root, fixtureConfig()); code != 1 {
		t.Fatalf("guard exit = %d, want violation exit 1 (aliased chained indirection)", code)
	}
}

// No false positive: an aliased time import used on the READ path (Parse) is
// safe and must stay clean. The Format(layout) call (layout is a parameter, not
// a bound layout) also keeps the scan non-vacuous and must itself stay clean.
func TestAcceptsAliasedParse(t *testing.T) {
	root := writeFixture(t, map[string]string{
		"store.go": `package store
import t "time"
func f(s string, x t.Time, layout string) (t.Time, error) {
	_ = x.Format(layout)
	return t.Parse(t.RFC3339Nano, s)
}
`,
	})
	if code := run(root, fixtureConfig()); code != 0 {
		t.Fatalf("guard exit = %d, want 0 (aliased Parse is the read path)", code)
	}
}

// No false positive: a local bound to a NON-layout runtime value and passed to
// Format must not be flagged by the indirection logic.
func TestAcceptsIndirectionToNonLayout(t *testing.T) {
	root := writeFixture(t, map[string]string{
		"store.go": `package store
import "time"
func chooseLayout() string { return "" }
func f(x time.Time) string {
	layout := chooseLayout()
	return x.UTC().Format(layout)
}
`,
	})
	if code := run(root, fixtureConfig()); code != 0 {
		t.Fatalf("guard exit = %d, want 0 (indirection to a non-layout value)", code)
	}
}

// A waiver still suppresses an aliased/indirected offender.
func TestWaiverSuppressesIndirectedOffender(t *testing.T) {
	root := writeFixture(t, map[string]string{
		"store.go": `package store
import t "time"
func f(x t.Time) string {
	layout := t.RFC3339Nano
	// timefmt-format-allow: wire token parsed back, not lexically compared
	return x.UTC().Format(layout)
}
`,
	})
	if code := run(root, fixtureConfig()); code != 0 {
		t.Fatalf("guard exit = %d, want 0 (waiver suppresses indirected offender)", code)
	}
}
