//go:build unix

package cliartifact

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

// This uses the public acquisition path and the same real source-delta fixture
// as actual_overlay. Coordinator-only: its compiler/attestation children run
// under the existing process-group and own-tree watchdog admission.
func testR27ActualAbsentHint(t *testing.T) {
	checkShimGroupKill(t)
	f := deltaProcessCommand(t, EnrollmentOverlay)
	cmd := ownedGoCommand(t.Context(), f.args...)
	cmd.Dir = f.context.Root
	cmd.Env = removeEnvironmentValue(CompilerEnvironment(), realGoEnv)
	_, err := RunCLICompileContext(t.Context(), cmd, EnrollmentOverlay)
	if err != nil {
		if err.Error() == unsupported("executed compiler recipe or executable mismatch").Error() {
			r27LogReceiptRefusal(t, f, cmd.Env)
		}
		t.Fatalf("absent-hint public compile: %v", err)
	}
	if err := verifyCLIOverride(f.context, f.output); err != nil {
		t.Fatal(err)
	}
	raw, err := readSelectedInput(f.output + ".verified.json")
	if err != nil {
		t.Fatal(err)
	}
	var v verifiedDriver
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	if v.Recipe.ProgramSHA != f.context.GoSHA || v.Recipe.ExecutableSHA != v.Attestation.ExecutableSHA {
		t.Fatal("independent receipt/executable binding differs")
	}
	if v.Recipe.Effective == nil {
		t.Fatal("missing executed effective inputs")
	}
	if err := verifyEffectiveDriverInputs(v.Inputs, *v.Recipe.Effective); err != nil {
		t.Fatal(err)
	}
	normalized, err := driverCommandEnvironment(t.Context(), f.context, cmd.Env)
	if err != nil {
		t.Fatal(err)
	}
	flags, _, err := classifyFlags(f.args[2 : len(f.args)-3])
	if err != nil {
		t.Fatal(err)
	}
	p, err := prepareDriverInputs(f.context, EnrollmentOverlay, flags, normalized)
	if err != nil {
		t.Fatal(err)
	}
	expected := replaceEnv(p.Environment, recipeEnv, v.ReceiptPath)
	if v.Recipe.EnvironmentSHA != environmentDigest(expected) {
		t.Fatal("executed environment digest differs from normalized expected environment")
	}
	t.Log("R27_RECEIPT_ATTESTATION_AGREE: absent hint; effective inputs and environment verified")
}

// After public acquisition returns, the existing successful compiler cache still
// identifies the recipe even if subsequent receipt verification refused. Match
// exactly one normalized/original request; do not invent another argv builder.
func r27LogReceiptRefusal(t *testing.T, f *driverProcessFixture, caller []string) {
	t.Helper()
	normalized, err := driverCommandEnvironment(t.Context(), f.context, caller)
	if err != nil {
		t.Fatal(err)
	}
	flags, _, err := classifyFlags(f.args[2 : len(f.args)-3])
	if err != nil {
		t.Fatal(err)
	}
	type candidate struct {
		plan           driverPlan
		recipe, binary string
	}
	found := []candidate{}
	artifacts.Lock()
	for _, env := range [][]string{caller, normalized} {
		p, e := prepareDriverInputs(f.context, EnrollmentOverlay, flags, env)
		if e != nil {
			artifacts.Unlock()
			t.Fatal(e)
		}
		key := artifactKeyEnvironment("./internal/cli", p.Flags, p.Overlay, nil, p.Environment)
		recipe := filepath.Join(artifacts.dir, "driver-recipe-"+key+".json")
		p.Environment = replaceEnv(p.Environment, recipeEnv, recipe)
		key = artifactKeyEnvironment("./internal/cli", p.Flags, p.Overlay, nil, p.Environment)
		if binary := artifacts.paths[key]; binary != "" {
			found = append(found, candidate{p, recipe, binary})
		}
	}
	artifacts.Unlock()
	if len(found) != 1 {
		t.Fatalf("r27_refused: ambiguous diagnostic compiler request: matches=%d", len(found))
	}
	x := found[0]
	r, _, err := readCompileReceipt(x.recipe)
	if err != nil {
		t.Fatal(err)
	}
	sha, err := fileDigest(x.binary)
	if err != nil {
		t.Fatal(err)
	}
	args := append(append([]string(nil), x.plan.Flags...), "-overlay", filepath.Join(filepath.Dir(x.binary), "overlay.json"), "-o", x.binary, "./internal/cli")
	// These are precisely the existing shim's only environment replacements on a
	// replay; the receipt hash independently confirms the reconstructed mapping.
	executed := replaceEnv(replaceEnv(x.plan.Environment, realGoEnv, f.context.Go), shimEnv, f.context.GoShim)
	d, err := r27DescribeReceipt(f.context, r, artifacts.root, x.plan.Environment, executed, args, sha)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	t.Log("R27_RECEIPT_DIFFERENCES " + string(raw))
	if len(d.Fields) == 0 {
		t.Fatal("r27_refused: receipt refusal without differing conjunct")
	}
	if !strings.Contains(string(raw), "EnvironmentSHA") {
		t.Log("R27_OTHER_CONJUNCT: environment is not the observed mismatch")
	}
}
