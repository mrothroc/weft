package executor

import "testing"

// TestModelProvider pins the adapter-derived MODEL provider. A provider-qualified
// model wins; the single-vendor adapters fall back to their vendor; adapters
// without one provider notion stay empty.
func TestModelProvider(t *testing.T) {
	for _, tc := range []struct {
		adapter, model, want string
	}{
		{"pi", "openrouter/deepseek/deepseek-v4.1-flash:nitro", "openrouter"},
		{"pi", "bare-model", ""},
		{"codex", "gpt-5", "openai"},
		{"claude", "sonnet", "anthropic"},
		{"opencode", "alibaba/qwen3-coder", "alibaba"},
		{"opencode", "qwen3-coder", ""},
		{"stdio", "", ""},
	} {
		if got := ModelProvider(tc.adapter, tc.model); got != tc.want {
			t.Errorf("ModelProvider(%q, %q)=%q, want %q", tc.adapter, tc.model, got, tc.want)
		}
	}
}
