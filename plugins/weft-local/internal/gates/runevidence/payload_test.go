package runevidence

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/jsonstrict"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/plugins/weft-local/internal/gatecatalog"
)

const validPayload = `{"version":1,"reason":"Already correct","checks":[{"name":"inspect","result":"observed"}]}`

func block(body string) string {
	return gatecatalog.NoChangeOpen + "\n" + body + "\n" + gatecatalog.NoChangeClose
}
func TestPayloadStrictBounds(t *testing.T) {
	for _, raw := range []string{
		validPayload, strings.Replace(validPayload, "Already correct", strings.Repeat("r", 4096), 1),
		strings.Replace(validPayload, "inspect", strings.Repeat("n", 256), 1),
		strings.Replace(validPayload, "observed", strings.Repeat("r", 2048), 1),
	} {
		if _, err := ParsePayload([]byte(raw)); err != nil {
			t.Errorf("valid payload refused: %v", err)
		}
	}
	for _, raw := range []string{
		`{}`, `null`, `[]`, validPayload + ` {}`,
		strings.Replace(validPayload, `"version":1`, `"Version":1`, 1),
		strings.Replace(validPayload, `"version":1`, `"version":0,"VERSION":1`, 1), strings.Replace(validPayload, `"version":1`, `"version":1.0`, 1),
		strings.Replace(validPayload, `"reason":"Already correct"`, `"reason":null`, 1),
		strings.Replace(validPayload, `"result":"observed"`, `"result":"observed","extra":1`, 1),
		strings.Replace(validPayload, `"result":"observed"`, `"result":"observed","result":"other"`, 1),
		strings.Replace(validPayload, `"checks":[`, `"checks":[null,`, 1),
		strings.Replace(validPayload, "inspect", strings.Repeat("n", 257), 1),
		strings.Replace(validPayload, "observed", strings.Repeat("r", 2049), 1),
		strings.Replace(validPayload, "Already correct", "\xff", 1),
	} {
		if _, err := ParsePayload([]byte(raw)); err == nil {
			t.Errorf("malformed payload accepted: %.100s", raw)
		}
	}
	checks := make([]string, 32)
	for i := range checks {
		b, err := json.Marshal(Check{Name: strings.Repeat("n", i+1), Result: "observed"})
		if err != nil {
			t.Fatal(err)
		}
		checks[i] = string(b)
	}
	raw := `{"version":1,"reason":"Already correct","checks":[` + strings.Join(checks, ",") + `]}`
	if _, err := ParsePayload([]byte(raw)); err != nil {
		t.Fatal(err)
	}
}

// TestParsePayloadNamesMalformedNoChangeBlock pins that a refused no-change
// payload is malformed engine evidence: the error names the block and, for a
// strict-json refusal, the rule, never the host/plugin upgrade guidance, and it
// does not expose a *jsonstrict.Error to the pluginserver boundary.
func TestParsePayloadNamesMalformedNoChangeBlock(t *testing.T) {
	for _, tc := range []struct{ name, raw, rule string }{
		{"empty", "", "syntax"},
		{"prose", "No changes were needed.", "syntax"},
		{"truncated", `{"version":`, "syntax"},
		{"wrong_type", `{"version":"1","reason":"x","checks":[{"name":"n","result":"r"}]}`, "conversion"},
		{"unknown_field", `{"version":1,"reason":"x","checks":[{"name":"n","result":"r"}],"extra":true}`, "unknown_field"},
		{"duplicate_key", `{"version":1,"version":1,"reason":"x","checks":[{"name":"n","result":"r"}]}`, "exact_duplicate"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, err := ParsePayload([]byte(tc.raw))
			if p != nil || err == nil {
				t.Fatalf("payload=%v err=%v, want a refusal", p, err)
			}
			var strict *jsonstrict.Error
			if errors.As(err, &strict) {
				t.Fatalf("malformed block payload leaked strict-json classification: %v", err)
			}
			if !strings.Contains(err.Error(), "<weft-no-change>") {
				t.Fatalf("malformed block error did not name the block: %v", err)
			}
			if strings.Contains(err.Error(), "strict-json-v1 upgrade required") {
				t.Fatalf("malformed block error kept the upgrade guidance: %v", err)
			}
			if tc.rule != "" && !strings.Contains(err.Error(), tc.rule) {
				t.Fatalf("malformed block error omitted strict rule %q: %v", tc.rule, err)
			}
		})
	}
}

func TestPayloadRefusesPlaceholderValues(t *testing.T) {
	placeholders := []string{"n/a", "na", "none", "null", "nil", "-", "--", "tbd", "todo", "unknown", "placeholder", "...", "."}
	for _, field := range []string{"reason", "name", "result"} {
		for _, placeholder := range placeholders {
			for _, variant := range []string{placeholder, strings.ToUpper(placeholder), "  " + placeholder + "  "} {
				p := Payload{Version: 1, Reason: "Investigated current behavior", Checks: []Check{{Name: "inspect answer", Result: "observed behavior"}}}
				switch field {
				case "reason":
					p.Reason = variant
				case "name":
					p.Checks[0].Name = variant
				case "result":
					p.Checks[0].Result = variant
				}
				raw, err := json.Marshal(p)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := ParsePayload(raw); err == nil || !strings.Contains(err.Error(), field) {
					t.Errorf("%s placeholder %q accepted or unnamed: %v", field, variant, err)
				}
			}
		}
	}
}

func TestArtifactChannelsAndWindow(t *testing.T) {
	for _, artifact := range []any{block(validPayload), "Investigated.\n" + block(validPayload) + "\n \t", json.RawMessage(`{"no_change":` + validPayload + `}`), map[string]any{"no_change": json.RawMessage(validPayload)}, strings.Repeat("x", 70000) + "\n" + block(validPayload)} {
		if p, err := ParseArtifact(artifact); err != nil || p == nil {
			t.Errorf("valid channel: payload=%v err=%v", p, err)
		}
	}
	for _, artifact := range []any{block(validPayload) + "\nmore", block(validPayload) + "\n" + block(validPayload), "inline " + block(validPayload), json.RawMessage(`{"no_change":null}`), json.RawMessage(`{"no_change":` + validPayload + `,"extra":1}`), json.RawMessage(`{"no_change":` + validPayload + `,"no_change":` + validPayload + `}`)} {
		if _, err := ParseArtifact(artifact); err == nil {
			t.Errorf("malformed artifact accepted: %.100v", artifact)
		}
	}
	for _, artifact := range []any{nil, "No output declaration", block(validPayload) + strings.Repeat("x", 70000)} {
		if p, err := ParseArtifact(artifact); err != nil || p != nil {
			t.Errorf("missing suffix declaration: payload=%v err=%v", p, err)
		}
	}
}
func TestManagedPrerequisiteCannotDowngrade(t *testing.T) {
	root := reviewRepo(t)
	base := reviewGit(t, root, "rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(root, "base.txt"), []byte("base\nnext\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	reviewGit(t, root, "add", ".")
	reviewGit(t, root, "commit", "-qm", "delta")
	delta := reviewGit(t, root, "rev-parse", "HEAD")
	snapshot := &executor.WorkspaceGateSnapshot{Managed: true, ResultRef: executor.WorkspaceResultRef{RepositoryCommonDir: filepath.Join(root, ".git"), Branch: "refs/heads/weft/lease/fixture", BaseCommit: base, HeadCommit: base}}
	input := coreworker.WorkflowGateInput{WorkspaceManaged: true, WorkspaceSnapshot: snapshot}
	if d, err := Evaluate(t.Context(), input); err != nil || !d.Missing {
		t.Fatalf("empty managed run: %+v %v", d, err)
	}
	input.Artifact = block(validPayload)
	if d, err := Evaluate(t.Context(), &input); err != nil || d.Missing || d.NoChange == nil {
		t.Fatalf("declared no change: %+v %v", d, err)
	}
	snapshot.Dirty = true
	if d, err := Evaluate(t.Context(), input); err != nil || !d.Missing {
		t.Fatalf("dirty payload waived production: %+v %v", d, err)
	}
	snapshot.Dirty = false
	snapshot.ResultRef.HeadCommit = delta
	input.Artifact = nil
	if d, err := Evaluate(t.Context(), input); err != nil || d.Missing {
		t.Fatalf("commit delta: %+v %v", d, err)
	}
	input.Artifact = block(`{}`)
	if d, err := Evaluate(t.Context(), input); err != nil || !d.Contradicted || d.Malformed == nil || d.Missing {
		t.Fatalf("malformed block beside commits was not a correctable contradiction: %+v %v", d, err)
	}
	for _, bad := range []coreworker.WorkflowGateInput{{WorkspaceManaged: true}, {WorkspaceSnapshot: snapshot}} {
		if _, err := Evaluate(t.Context(), bad); err == nil {
			t.Fatal("inconsistent acquisition downgraded")
		}
	}
	if d, err := Evaluate(t.Context(), coreworker.WorkflowGateInput{Artifact: block(`{}`)}); err != nil || d.Managed {
		t.Fatal("standalone policy changed")
	}
}

func TestPayloadByteLimitExcludesBlockFraming(t *testing.T) {
	p := Payload{Version: 1, Reason: "r"}
	for i := 0; i < 8; i++ {
		p.Checks = append(p.Checks, Check{Name: strings.Repeat("n", i+1), Result: strings.Repeat("r", 2000)})
	}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	padding := gatecatalog.NoChangePayloadBytes - len(raw)
	if padding < 0 {
		t.Fatal("invalid boundary fixture")
	}
	p.Reason += strings.Repeat("r", padding)
	raw, err = json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) != gatecatalog.NoChangePayloadBytes {
		t.Fatal("wrong boundary fixture")
	}
	if _, err := ParseArtifact(block(string(raw))); err != nil {
		t.Fatalf("maximum payload rejected by framing: %v", err)
	}
	if _, err := ParsePayload(append(raw, ' ')); err == nil {
		t.Fatal("oversized encoded payload accepted")
	}
	if _, err := ParseArtifact(block("")); err == nil {
		t.Fatal("empty block accepted")
	}
	// A truncated suffix cannot turn an inline opener into a standalone marker.
	inline := "x" + block(validPayload) + "\n"
	inline += strings.Repeat(" ", gatecatalog.NoChangeOutputWindowBytes-len(inline)+1)
	if _, err := ParseArtifact(inline); err == nil {
		t.Fatal("truncation promoted inline marker")
	}
}

func TestLegacyOpaqueLocalInputKeepsStandaloneMode(t *testing.T) {
	if decision, err := Evaluate(t.Context(), 42); err != nil || decision.Managed || decision.Missing {
		t.Fatalf("opaque legacy input changed: %+v %v", decision, err)
	}
}

func TestReviewNoChangeBlockAcceptsCRLF(t *testing.T) {
	crlf := strings.ReplaceAll(block(validPayload), "\n", "\r\n")
	got, err := ParseArtifact(crlf)
	if err != nil || got == nil || got.Reason != "Already correct" {
		t.Fatalf("CRLF block rejected: payload=%v err=%v", got, err)
	}
	if _, err := ParseArtifact(crlf + "\r\nTrailing answer."); err == nil {
		t.Fatal("CRLF block with trailing prose accepted")
	}
	lone := gatecatalog.NoChangeOpen + "\r" + validPayload + "\n" + gatecatalog.NoChangeClose
	if _, err := ParseArtifact(lone); err == nil {
		t.Fatal("lone CR after open tag accepted")
	}
}

func TestArtifactStandaloneMarkerLines(t *testing.T) {
	for _, tc := range []struct {
		name, output           string
		wantPayload, wantError bool
	}{
		{"inline prose", "No <weft-no-change> block was needed.", false, false},
		{"inline backticks", "No `<weft-no-change>` block was needed.", false, false},
		{"quoted markers", "`<weft-no-change>`\n`</weft-no-change>`", false, false},
		{"leading whitespace", " " + gatecatalog.NoChangeOpen + "\n\t" + gatecatalog.NoChangeClose, false, false},
		{"trailing whitespace", gatecatalog.NoChangeOpen + " \n" + gatecatalog.NoChangeClose + "\t", false, false},
		{"lone CR", gatecatalog.NoChangeOpen + "\r\n" + gatecatalog.NoChangeClose + "\r", false, true},
		{"unclosed", gatecatalog.NoChangeOpen + "\n" + validPayload, false, true},
		{"repeated", block(validPayload) + "\n" + block(validPayload), false, true},
		{"terminal", "Investigated.\n" + block(validPayload), true, false},
		{"window cuts marker line", "x" + gatecatalog.NoChangeOpen + "\n" + strings.Repeat("x", gatecatalog.NoChangeOutputWindowBytes-len(gatecatalog.NoChangeOpen)-1), false, false},
		{"window begins marker line", "x\n" + block(validPayload) + "\n" + strings.Repeat(" ", gatecatalog.NoChangeOutputWindowBytes-len(block(validPayload))-1), true, false},
		{"mentions before terminal", "Use `<weft-no-change>` and </weft-no-change> for evidence.\n" + block(validPayload), true, false},
		{"whitespace on closing line", block(validPayload) + " ", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, err := ParseArtifact(tc.output)
			if (err != nil) != tc.wantError || (p != nil) != tc.wantPayload {
				t.Fatalf("payload=%v err=%v; want payload=%t error=%t", p, err, tc.wantPayload, tc.wantError)
			}
		})
	}
}

func TestMalformedNoChangeBlockBesideChangedTreeIsCorrectable(t *testing.T) {
	root := reviewRepo(t)
	base := reviewGit(t, root, "rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(root, "base.txt"), []byte("changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	reviewGit(t, root, "add", ".")
	reviewGit(t, root, "commit", "-qm", "real change")
	head := reviewGit(t, root, "rev-parse", "HEAD")
	malformed := []struct{ name, body string }{
		{"unknown_field", strings.Replace(validPayload, `"checks":[`, `"extra":"ignore","checks":[`, 1)},
		{"placeholder_name", strings.Replace(validPayload, `"name":"inspect"`, `"name":"placeholder"`, 1)},
		{"placeholder_reason", strings.Replace(validPayload, `"reason":"Already correct"`, `"reason":"n/a"`, 1)},
		{"incomplete_block", `{"version":1`},
	}
	for _, tc := range malformed {
		t.Run(tc.name, func(t *testing.T) {
			changed := coreworker.WorkflowGateInput{WorkspaceManaged: true, WorkspaceSnapshot: reviewSnapshot(root, base, head), Artifact: block(tc.body)}
			d, err := Evaluate(t.Context(), changed)
			if err != nil {
				t.Fatalf("malformed block beside changed tree failed Evaluate: %v", err)
			}
			if !d.Contradicted || d.Missing || d.Malformed == nil {
				t.Fatalf("malformed block beside changed tree decision = %+v", d)
			}
			v := MissingViolation(d)
			if v.Type != "completion_evidence" || v.Severity != "HIGH" || !strings.Contains(v.Description, "malformed no-change block") {
				t.Fatalf("malformed contradiction violation = %+v", v)
			}
			unchanged := coreworker.WorkflowGateInput{WorkspaceManaged: true, WorkspaceSnapshot: reviewSnapshot(root, base, base), Artifact: block(tc.body)}
			if _, err := Evaluate(t.Context(), unchanged); err == nil {
				t.Fatal("malformed block beside unchanged tree was accepted")
			} else {
				var invalid *InvalidError
				if !errors.As(err, &invalid) {
					t.Fatalf("unchanged malformed block error = %T %v, want *InvalidError", err, err)
				}
			}
		})
	}
}
