package weftlocal_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// unscopedCodeReviewResponse is the full on-the-wire DTO the unscoped
// code/review handler emits. The zero value of the new veto fields lets the
// test distinguish "producer omitted the field" from "producer set false".
type unscopedCodeReviewResponse struct {
	Status                string           `json:"status"`
	Disposition           string           `json:"disposition"`
	Findings              []map[string]any `json:"findings"`
	Source                string           `json:"source"`
	ReviewSource          map[string]any   `json:"review_source"`
	Provider              string           `json:"provider"`
	Mode                  string           `json:"mode"`
	Trust                 string           `json:"trust"`
	ReviewKind            string           `json:"review_kind"`
	PluginSource          string           `json:"plugin_source"`
	PathResolution        map[string]any   `json:"path_resolution"`
	ScopedWouldVeto       *bool            `json:"scoped_would_veto"`
	ScopedWouldVetoNotice string           `json:"scoped_would_veto_summary"`
}

// decodeUnscopedCodeReview decodes a handler result and fails loudly on
// malformed JSON so a shape regression is not mistaken for a behavior change.
func decodeUnscopedCodeReview(t *testing.T, raw json.RawMessage) unscopedCodeReviewResponse {
	t.Helper()
	var resp unscopedCodeReviewResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatalf("decode unscoped code review result: %v; %s", err, raw)
	}
	return resp
}

// TestCodeReviewScopedWouldVetoFlag is the user-report regression: an unscoped
// review that finds HIGH/CRITICAL defects must say a release-scoped review
// would be refused, even when the weighted score lands on APPROVED. A clean
// review must carry the field as false and no notice sentence.
func TestCodeReviewScopedWouldVetoFlag(t *testing.T) {
	rootDir := t.TempDir()
	cleanPath := filepath.Join(rootDir, "clean.txt")
	if err := os.WriteFile(cleanPath, []byte("Complete harmless text.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	riskyPath := filepath.Join(rootDir, "risky.txt")
	if err := os.WriteFile(riskyPath, []byte("password = \"FakeTestCredential9xQ7\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p := newCodeReviewPlugin(t, rootDir, nil)

	t.Run("clean review is not a scoped veto", func(t *testing.T) {
		raw, err := codeReview(t, p, map[string]any{"code_files": cleanPath, "root": rootDir, "guidance": "clean fixture"})
		if err != nil {
			t.Fatalf("clean review returned an error (would change the CLI exit code): %v", err)
		}
		resp := decodeUnscopedCodeReview(t, raw)
		if resp.ScopedWouldVeto == nil {
			t.Fatalf("scoped_would_veto must be present for an unscoped review; got: %s", raw)
		}
		if *resp.ScopedWouldVeto {
			t.Fatalf("clean review must not veto scoped approval: %s", raw)
		}
		if resp.ScopedWouldVetoNotice != "" {
			t.Fatalf("clean review must not carry a veto notice: %q", resp.ScopedWouldVetoNotice)
		}
	})

	t.Run("high or critical review would veto scoped approval", func(t *testing.T) {
		raw, err := codeReview(t, p, map[string]any{"code_files": riskyPath, "root": rootDir, "guidance": "risky fixture"})
		if err != nil {
			t.Fatalf("vetoing review returned an error (would change the CLI exit code): %v", err)
		}
		resp := decodeUnscopedCodeReview(t, raw)
		if resp.ScopedWouldVeto == nil || !*resp.ScopedWouldVeto {
			t.Fatalf("HIGH/CRITICAL review must set scoped_would_veto=true; got: %s", raw)
		}
		if resp.ScopedWouldVetoNotice == "" {
			t.Fatalf("HIGH/CRITICAL review must carry a scoped veto summary sentence; got: %s", raw)
		}
		if !containsAny(resp.ScopedWouldVetoNotice, "release-scoped", "refused") {
			t.Fatalf("veto summary must say a release-scoped review would be refused: %q", resp.ScopedWouldVetoNotice)
		}
		hasHighOrCritical := false
		for _, f := range resp.Findings {
			sev, _ := f["severity"].(string)
			if sev == "HIGH" || sev == "CRITICAL" {
				hasHighOrCritical = true
			}
		}
		if !hasHighOrCritical {
			t.Fatalf("fixture did not produce a HIGH/CRITICAL finding: %s", raw)
		}
	})
}

// The exact key set pins the diagnostic path for both a clean and a vetoing
// review. The status, disposition and findings keep their diagnostic meaning.
// A normal result in either case retains the CLI success exit.
func TestCodeReviewUnscopedResponseShape(t *testing.T) {
	rootDir := t.TempDir()
	cleanPath := filepath.Join(rootDir, "clean.txt")
	if err := os.WriteFile(cleanPath, []byte("Complete harmless text.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	riskyPath := filepath.Join(rootDir, "risky.txt")
	if err := os.WriteFile(riskyPath, []byte("password = \"FakeTestCredential9xQ7\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p := newCodeReviewPlugin(t, rootDir, nil)

	baseKeys := []string{
		"disposition", "findings", "mode", "path_resolution", "plugin_source",
		"provider", "review_kind", "review_source", "source", "status", "trust",
		"review_scope", "review_method", "checks_run", "check_results", "content_evaluated", "limitations", "summary",
	}

	cases := []struct {
		name       string
		file       string
		wantNotice bool
	}{
		{"clean", cleanPath, false},
		{"high-or-critical", riskyPath, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := codeReview(t, p, map[string]any{"code_files": tc.file, "root": rootDir, "guidance": tc.name})
			if err != nil {
				t.Fatalf("review returned an error, so the CLI success exit is not preserved: %v", err)
			}
			var obj map[string]any
			if err := json.Unmarshal(raw, &obj); err != nil {
				t.Fatalf("decode result object: %v; %s", err, raw)
			}

			// Both outcomes carry the same structural and diagnostic fields.
			for _, key := range baseKeys {
				if _, ok := obj[key]; !ok {
					t.Errorf("required key %q missing from the unscoped response: %s", key, raw)
				}
			}
			// The veto flag is always present, with a notice when it is true.
			// This non-Git fixture also produces a freshness warning.
			want := append([]string(nil), baseKeys...)
			want = append(want, "scoped_would_veto", "review_root_freshness")
			if tc.wantNotice {
				want = append(want, "scoped_would_veto_summary")
			}
			sort.Strings(want)
			got := make([]string, 0, len(obj))
			for key := range obj {
				got = append(got, key)
			}
			sort.Strings(got)
			if len(got) != len(want) {
				t.Fatalf("unscoped response key set changed\nwant: %v\ngot:  %v\nbody: %s", want, got, raw)
			}
			for i := range want {
				if got[i] != want[i] {
					t.Fatalf("unscoped response key set changed\nwant: %v\ngot:  %v", want, got)
				}
			}

			// Pre-change values keep their JSON types and contracts.
			if _, ok := obj["status"].(string); !ok {
				t.Errorf("status is no longer a string: %T", obj["status"])
			}
			if _, ok := obj["disposition"].(string); !ok {
				t.Errorf("disposition is no longer a string: %T", obj["disposition"])
			}
			if _, ok := obj["score"]; ok {
				t.Error("public diagnostic contains score")
			}
			// The pre-change type contract is preserved exactly: a review with
			// findings serializes an array; a clean review serializes nil findings
			// as JSON null (the plugin's historical nil-slice behavior).
			switch obj["findings"].(type) {
			case []any:
			case nil:
			default:
				t.Errorf("findings is neither an array nor null: %T", obj["findings"])
			}
		})
	}
}

func containsAny(s string, subs ...string) bool {
	lower := strings.ToLower(s)
	for _, sub := range subs {
		if sub != "" && strings.Contains(lower, strings.ToLower(sub)) {
			return true
		}
	}
	return false
}
