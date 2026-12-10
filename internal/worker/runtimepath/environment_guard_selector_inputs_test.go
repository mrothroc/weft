package runtimepath

import "testing"

func TestRuntimeSelectorInputGuardNegativeControls(t *testing.T) {
	for name, body := range map[string]string{
		"resolve":               `func f(){ _,_ = r.ResolveForProject(ctx, root) }`,
		"resolve-value":         `var resolve = r.ResolveForProject`,
		"resolve-alias-value":   `func f(){ resolve:=r.ResolveForProject; _,_=resolve(ctx,root) }`,
		"validate-ctx-only":     `func f(){ _=r.ValidateCurrentForProject(ctx) }`,
		"validate-value":        `var validate = r.ValidateCurrentForProject`,
		"validate-alias-value":  `func f(){ validate:=r.ValidateCurrentForProject; _=validate(ctx) }`,
		"validate-empty-spread": `func f(){ _=r.ValidateCurrentForProject(ctx, supplied...) }`,
		"validate-zero-input":   `func f(){ _=r.ValidateCurrentForProject(ctx, r.Inputs{}) }`,
	} {
		t.Run(name, func(t *testing.T) {
			source := `package p; import r "wefthq.dev/weft/internal/worker/runtimepath"; ` + body
			findings, err := scanRuntimeEnvironmentSource("internal/example/deep.go", []byte(source))
			if err != nil {
				t.Fatal(err)
			}
			if len(findings) == 0 {
				t.Fatal("runtime selector bypassed explicit-input guard")
			}
		})
	}
}

func TestRuntimeSelectorInputGuardPositiveControls(t *testing.T) {
	for name, body := range map[string]string{
		"validate-explicit":      `func f(){ _=r.ValidateCurrentForProject(ctx, inputs) }`,
		"captured-resolve":       `func f(){ _,_=inputs.ResolveForProject(ctx, root) }`,
		"captured-resolve-value": `func f(){ resolve:=inputs.ResolveForProject; _,_=resolve(ctx,root) }`,
	} {
		t.Run(name, func(t *testing.T) {
			source := `package p; import r "wefthq.dev/weft/internal/worker/runtimepath"; ` + body
			findings, err := scanRuntimeEnvironmentSource("internal/example/deep.go", []byte(source))
			if err != nil {
				t.Fatal(err)
			}
			if len(findings) != 0 {
				t.Fatalf("captured inputs rejected: %v", findings)
			}
		})
	}
}
