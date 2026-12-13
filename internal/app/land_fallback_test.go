package app

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/process/embedded"
	"wefthq.dev/weft/internal/process"
)

// landFallbackProvider is a minimal in-memory process.PatternProvider fixture.
// It mirrors the shape used by internal/process/loader_plugin_test.go.
type landFallbackProvider struct {
	patterns map[string][]byte
}

func (p landFallbackProvider) ListPatterns(context.Context) ([]string, error) {
	names := make([]string, 0, len(p.patterns))
	for name := range p.patterns {
		names = append(names, name)
	}
	return names, nil
}

func (p landFallbackProvider) GetPattern(_ context.Context, name string) ([]byte, error) {
	data, ok := p.patterns[name]
	if !ok {
		return nil, process.ErrPatternNotFound
	}
	return data, nil
}

// renameWorkflow returns a copy of the embedded default workflow with its
// process name changed, which keeps the fixture structurally valid.
func renameWorkflow(name string) []byte {
	out := bytes.Replace(embedded.DefaultProcessYAML, []byte("name: default"), []byte("name: "+name), 1)
	if bytes.Equal(out, embedded.DefaultProcessYAML) {
		panic("fixture rename did not match the embedded workflow")
	}
	return out
}

func TestLandFallbackMatchesDispatchResolverWithoutDefaultPattern(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	provider := landFallbackProvider{patterns: map[string][]byte{
		"other": renameWorkflow("other"),
	}}

	wantResolver, err := process.NewProcessResolver(ctx, root, provider)
	if err != nil {
		t.Fatalf("NewProcessResolver: %v", err)
	}
	want, err := wantResolver.Resolve("")
	if err != nil {
		t.Fatalf("Resolve(\"\"): %v", err)
	}
	if !bytes.Equal(want.RawYAML, embedded.DefaultProcessYAML) {
		t.Fatalf("resolver did not fall back to the embedded core default")
	}

	for _, requested := range []string{"", "true", "false"} {
		got, err := landVerificationFallback(ctx, root, provider, requested)
		if err != nil {
			t.Fatalf("landVerificationFallback(%q): %v", requested, err)
		}
		if got == "" {
			t.Fatalf("landVerificationFallback(%q) returned an empty fallback; the provider publishes no default pattern", requested)
		}
		if got != string(want.RawYAML) {
			t.Fatalf("landVerificationFallback(%q) = %q, want resolver bytes %q", requested, got, want.RawYAML)
		}
	}

	def, err := process.ParseAndValidate([]byte(mustFallback(t, ctx, root, provider, "")), "land fallback")
	if err != nil {
		t.Fatalf("fallback is not a usable workflow: %v", err)
	}
	if def.Name != "default" {
		t.Fatalf("parsed fallback name = %q, want default", def.Name)
	}
}

func TestLandFallbackUsesPublishedDefaultPattern(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	custom := bytes.Replace(embedded.DefaultProcessYAML, []byte("Minimal task tracking"), []byte("Custom default from provider"), 1)
	provider := landFallbackProvider{patterns: map[string][]byte{"default": custom}}

	got, err := landVerificationFallback(ctx, root, provider, "")
	if err != nil {
		t.Fatalf("landVerificationFallback: %v", err)
	}
	if got != string(custom) {
		t.Fatalf("landVerificationFallback did not return the provider's default bytes")
	}
}

func TestLandFallbackReturnsRequestedPublishedPattern(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	other := renameWorkflow("other")
	provider := landFallbackProvider{patterns: map[string][]byte{
		"other": other,
	}}

	got, err := landVerificationFallback(ctx, root, provider, "other")
	if err != nil {
		t.Fatalf("landVerificationFallback(\"other\"): %v", err)
	}
	if got != string(other) {
		t.Fatalf("landVerificationFallback(\"other\") = %q, want the requested pattern bytes", got)
	}
}

func TestLandFallbackFailsClosedOnUnknownName(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	provider := landFallbackProvider{patterns: map[string][]byte{"other": renameWorkflow("other")}}

	_, err := landVerificationFallback(ctx, root, provider, "no-such-workflow")
	if err == nil {
		t.Fatal("landVerificationFallback accepted an unknown process name")
	}
	if !strings.Contains(err.Error(), "no-such-workflow") {
		t.Fatalf("error does not name the requested process: %v", err)
	}
}

func TestLandFallbackFailsClosedOnInvalidProjectFile(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".weft"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".weft", "process.yaml"), []byte("process: [unclosed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	provider := landFallbackProvider{patterns: map[string][]byte{"other": renameWorkflow("other")}}

	if _, err := landVerificationFallback(ctx, root, provider, ""); err == nil {
		t.Fatal("landVerificationFallback accepted an invalid project workflow file")
	}
}

func TestLandFallbackUsesProjectFileWhenPresent(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".weft"), 0o755); err != nil {
		t.Fatal(err)
	}
	fileYAML := renameWorkflow("file-process")
	if err := os.WriteFile(filepath.Join(root, ".weft", "process.yaml"), fileYAML, 0o644); err != nil {
		t.Fatal(err)
	}
	provider := landFallbackProvider{patterns: map[string][]byte{"other": renameWorkflow("other")}}

	wantResolver, err := process.NewProcessResolver(ctx, root, provider)
	if err != nil {
		t.Fatalf("NewProcessResolver: %v", err)
	}
	want, err := wantResolver.Resolve("")
	if err != nil {
		t.Fatalf("Resolve(\"\"): %v", err)
	}
	got, err := landVerificationFallback(ctx, root, provider, "")
	if err != nil {
		t.Fatalf("landVerificationFallback: %v", err)
	}
	if got != string(want.RawYAML) || got != string(fileYAML) {
		t.Fatalf("landVerificationFallback did not return the project workflow file bytes")
	}
}

func mustFallback(t *testing.T, ctx context.Context, root string, provider process.PatternProvider, requested string) string {
	t.Helper()
	got, err := landVerificationFallback(ctx, root, provider, requested)
	if err != nil {
		t.Fatalf("landVerificationFallback(%q): %v", requested, err)
	}
	return got
}
