package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/redaction"
)

func TestSecretEnvValues_RefusesShortValues(t *testing.T) {
	_, err := redaction.Environment([]string{"WEFT_TENANT_ID=1", "WEFT_API_TOKEN=long-redaction-token"})
	var unsafe *redaction.UnsafeSecretError
	if !errors.As(err, &unsafe) || unsafe.Reason != "too_short" {
		t.Fatalf("missing short-secret refusal: %v", err)
	}
}

func TestSecretEnvKeys_DriftGuard(t *testing.T) {
	_, currentFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	baseDir := filepath.Dir(currentFile)
	workerPath := filepath.Clean(filepath.Join(baseDir, "..", "worker", "credential.go"))

	if _, err := os.Stat(workerPath); err != nil {
		if os.IsNotExist(err) {
			t.Skipf("worker credential source not found: %s", workerPath)
		}
		t.Fatalf("stat worker credential source: %v", err)
	}

	expected := CredentialEnvKeys()
	expected = append(expected, extractStringConst(t, workerPath, "EnvCredentialVariable"))

	have := make(map[string]struct{}, len(secretEnvKeys))
	for _, key := range secretEnvKeys {
		have[key] = struct{}{}
	}
	for _, key := range expected {
		if _, ok := have[key]; !ok {
			t.Fatalf("secretEnvKeys missing %s from app/worker credential sources", key)
		}
	}
}

func extractStringConst(t *testing.T, path, constName string) string {
	t.Helper()
	file := parseGoFile(t, path)
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			valueSpec, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, name := range valueSpec.Names {
				if name.Name != constName || i >= len(valueSpec.Values) {
					continue
				}
				return unquoteStringLiteral(t, valueSpec.Values[i], path)
			}
		}
	}
	t.Fatalf("const %s not found in %s", constName, path)
	return ""
}

func parseGoFile(t *testing.T, path string) *ast.File {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	return file
}

func unquoteStringLiteral(t *testing.T, expr ast.Expr, path string) string {
	t.Helper()
	lit, ok := expr.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		t.Fatalf("non-string literal in %s: %T", path, expr)
	}
	value, err := strconv.Unquote(lit.Value)
	if err != nil {
		t.Fatalf("unquote string literal in %s: %v", path, err)
	}
	return value
}

func TestPluginIngressSanitizer(t *testing.T) {
	const canary = "synthetic-task-token-123"
	redactor := newSecretValueRedactor([]string{"WEFT_TASK_TOKEN=" + canary})
	original := &ProtocolError{Code: "NOT_FOUND", Message: "message " + canary, Details: map[string]any{canary: []any{canary, map[string]any{"value": canary}, float64(42), true, nil}, "error_kind": "scope_missing"}}
	response := &Response{Error: original, Result: json.RawMessage(`{"successful":"unchanged"}`)}
	got, err := sanitizePluginIngress(redactor, response, fmt.Errorf("outer %s: %w", canary, original))
	var pe *ProtocolError
	if !errors.As(err, &pe) || pe == original || pe.Code != "NOT_FOUND" || pe.ErrorKind() != "scope_missing" {
		t.Fatal("typed semantics lost")
	}
	data, _ := json.Marshal(pe)
	out, _ := json.Marshal(got)
	if strings.Contains(err.Error()+string(data)+string(out), canary) {
		t.Fatal("secret escaped ingress")
	}
	if original.Message != "message "+canary || got == response || got.Error == original {
		t.Fatal("input mutated")
	}
	if string(got.Result) != string(response.Result) {
		t.Fatal("success payload changed")
	}
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded, ErrTransportClosed, ErrPluginEOF, ErrVersionMismatch, ErrHandshakeTimeout, ErrStartupTimeout, io.EOF, os.ErrClosed, syscall.EPIPE, transport.ErrIncompatibleMajorVersion} {
		_, err := sanitizePluginIngress(redactor, nil, fmt.Errorf("%s: %w", canary, cause))
		if !errors.Is(err, cause) || strings.Contains(err.Error(), canary) {
			t.Fatalf("lost safe identity for %v", cause)
		}
	}
	evaluation := &gate.EvaluationError{Reason: "transport_failure", Class: gate.UnavailabilityUnavailable, Err: original}
	_, err = sanitizePluginIngress(redactor, nil, fmt.Errorf("wrap %s: %w", canary, evaluation))
	var evaluated *gate.EvaluationError
	if !errors.As(err, &evaluated) || evaluated.Reason != evaluation.Reason || evaluated.Class != evaluation.Class || !errors.As(err, &pe) || pe == original {
		t.Fatal("lost evaluation semantics or retained raw cause")
	}
}

type secretLogValuer string

func (v secretLogValuer) LogValue() slog.Value { return slog.StringValue(string(v)) }
func TestSecretLogHandler(t *testing.T) {
	const canary = "synthetic-task-token-123"
	for _, jsonFormat := range []bool{false, true} {
		var out bytes.Buffer
		var base slog.Handler = slog.NewTextHandler(&out, nil)
		if jsonFormat {
			base = slog.NewJSONHandler(&out, nil)
		}
		handler := NewSecretLogHandler(base, []string{"WEFT_TASK_TOKEN=" + canary})
		logger := slog.New(handler).With(slog.Group("group", slog.String(canary, canary))).WithGroup("nested")
		logger.Info(canary, "error", fmt.Errorf("error %s", canary), "valuer", secretLogValuer(canary))
		if strings.Contains(out.String(), canary) || !strings.Contains(out.String(), "REDACTED") {
			t.Fatalf("log leak: %s", out.String())
		}
	}
}

// Diagnostic providers are untrusted even when they execute in-process.
type panickingDiagnosticJSON struct{}

func (panickingDiagnosticJSON) MarshalJSON() ([]byte, error) {
	panic("synthetic-panic-canary-123")
}

type panickingDiagnosticError struct{}

func (*panickingDiagnosticError) Error() string { panic("synthetic-panic-canary-123") }

func TestDiagnosticPanicContainment(t *testing.T) {
	const canary = "synthetic-panic-canary-123"
	t.Setenv("WEFT_API_TOKEN", canary)
	t.Run("embedded-detail", func(t *testing.T) {
		defer func() {
			if recover() != nil {
				t.Error("diagnostic normalization panic escaped")
			}
		}()
		tr := NewEmbeddedTransport()
		if err := tr.RegisterHandler("tools", "handle", func(context.Context, json.RawMessage) (json.RawMessage, error) {
			return nil, &ProtocolError{Code: "FORBIDDEN", Message: canary, Details: map[string]any{"detail": panickingDiagnosticJSON{}}}
		}); err != nil {
			t.Fatal(err)
		}
		_, err := tr.Send(t.Context(), &Request{Component: "tools", Method: "handle"})
		var pe *ProtocolError
		if !errors.As(err, &pe) || pe.Message != "plugin diagnostic unavailable" || pe.Details != nil {
			t.Fatal("missing safe fixed diagnostic")
		}
	})
	for _, jsonFormat := range []bool{false, true} {
		for _, value := range []any{panickingDiagnosticJSON{}, (*ProtocolError)(nil), (*panickingDiagnosticError)(nil)} {
			t.Run(fmt.Sprintf("log-%v-%T", jsonFormat, value), func(t *testing.T) {
				defer func() {
					if recover() != nil {
						t.Error("log normalization panic escaped")
					}
				}()
				var out bytes.Buffer
				var base slog.Handler = slog.NewTextHandler(&out, nil)
				if jsonFormat {
					base = slog.NewJSONHandler(&out, nil)
				}
				logger := slog.New(NewSecretLogHandler(base, []string{"WEFT_API_TOKEN=" + canary}))
				logger.Info("diagnostic", "detail", value)
				logger.With("detail", value).Info("bound diagnostic")
				if strings.Contains(out.String(), canary) || !strings.Contains(out.String(), "diagnostic unavailable") {
					t.Fatal("log did not contain a safe fixed diagnostic")
				}
			})
		}
	}
}
