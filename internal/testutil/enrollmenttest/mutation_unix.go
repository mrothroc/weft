//go:build unix

package enrollmenttest

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/testutil/cliartifact"
)

const mutationEnv = "WEFT_TEST_ENROLLMENT_MUTATION"

type mutationRequest struct {
	ID, Recipe, File, Before, After string
	Apply                           bool
}

// Original and Effective digest the mutated file before and after the edit.
// Compiled digests the file as finally compiled, after any later rewrite of
// the recipe, and is what the attested driver must contain.
type mutationProof struct {
	ID, Recipe, File, Original, Effective, Compiled, RecipeSHA string
	Applied                                                    bool
	key                                                        string
}

// Select and change one generated replacement before the real driver build.
// The harness owns the request outside the checkout. This code never changes
// the input sources or writes the request.
func mutateEnrollmentReplacement(kind cliartifact.DriverDelta, changes map[string][]byte) (*mutationProof, error) {
	return mutateEnrollmentStage(kind, changes, false)
}

// mutateEnrollmentStage applies the request to changes. With deferUnmatched, an
// anchor that does not occur yet is left for a later stage: it reports nil
// and no error, and the caller applies the request again after that stage.
func mutateEnrollmentStage(kind cliartifact.DriverDelta, changes map[string][]byte, deferUnmatched bool) (*mutationProof, error) {
	request := os.Getenv(mutationEnv)
	if request == "" {
		return nil, nil
	}
	if !filepath.IsAbs(request) {
		return nil, fmt.Errorf("%s requires an absolute request path", mutationEnv)
	}
	raw, err := ReadFixtureFile(request)
	if err != nil {
		return nil, err
	}
	var spec mutationRequest
	if err := json.Unmarshal(raw, &spec); err != nil {
		return nil, err
	}
	if spec.ID == "" || spec.File == "" || filepath.IsAbs(spec.File) || spec.Before == "" || spec.Before == spec.After ||
		(spec.Recipe != string(cliartifact.EnrollmentOverlay) && spec.Recipe != string(cliartifact.EnrollmentWAL)) {
		return nil, fmt.Errorf("invalid enrollment mutation request")
	}
	if spec.Recipe != string(kind) {
		return nil, nil
	}
	key := ""
	for name := range changes {
		file := filepath.ToSlash(name)
		if file == spec.File || strings.HasSuffix(file, "/"+spec.File) {
			if key != "" {
				return nil, fmt.Errorf("enrollment mutation %s has ambiguous source %s", spec.ID, spec.File)
			}
			key = name
		}
	}
	original := string(changes[key])
	if deferUnmatched && (key == "" || strings.Count(original, spec.Before) == 0) {
		return nil, nil
	}
	if count := strings.Count(original, spec.Before); key == "" || count != 1 {
		return nil, fmt.Errorf("enrollment mutation %s matches %d anchors in %s, want 1", spec.ID, count, spec.File)
	}
	effective := original
	if spec.Apply {
		effective = strings.Replace(original, spec.Before, spec.After, 1)
		changes[key] = []byte(effective)
	}
	absolute, err := cliartifact.AbsRepositoryPath(key)
	if filepath.IsAbs(key) {
		absolute, err = key, nil
	}
	if err != nil {
		return nil, err
	}
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(effective)))
	return &mutationProof{ID: spec.ID, Recipe: spec.Recipe, File: absolute,
		Original:  fmt.Sprintf("%x", sha256.Sum256([]byte(original))),
		Effective: digest, Compiled: digest, Applied: spec.Apply, key: key}, nil
}

// recompiled records the mutated file's final content after a later rewrite.
func (proof *mutationProof) recompiled(changes map[string][]byte) {
	if proof != nil {
		proof.Compiled = fmt.Sprintf("%x", sha256.Sum256(changes[proof.key]))
	}
}

func (proof *mutationProof) report(t *testing.T, binary string) error {
	t.Helper()
	if proof == nil {
		return nil
	}
	cliartifact.RequiredCLIOverride(t, binary)
	raw, err := ReadFixtureFile(binary + ".verified.json")
	if err != nil {
		return err
	}
	var receipt struct {
		RecipeSHA string
		Inputs    cliartifact.EffectiveDriverInputs
		Recipe    struct {
			Effective *cliartifact.EffectiveDriverInputs
		}
	}
	if err := json.Unmarshal(raw, &receipt); err != nil {
		return err
	}
	// The driver attests overlay sources by physical path; a private copy
	// under a symlinked temporary root (/var on Darwin) resolves differently.
	file := proof.File
	if physical, err := filepath.EvalSymlinks(file); err == nil {
		file = physical
	}
	if receipt.RecipeSHA == "" || receipt.Recipe.Effective == nil ||
		receipt.Inputs.Overlay[file] != proof.Compiled ||
		receipt.Recipe.Effective.Overlay[file] != proof.Compiled {
		var near []string
		for name := range receipt.Inputs.Overlay {
			if filepath.Base(name) == filepath.Base(file) {
				near = append(near, name)
			}
		}
		return fmt.Errorf("mutation %s source digest absent from attested driver for %s (attested %v)", proof.ID, file, near)
	}
	proof.RecipeSHA = receipt.RecipeSHA
	raw, err = json.Marshal(proof)
	if err != nil {
		return err
	}
	t.Logf("ENROLLMENT_MUTATION %s", raw)
	return nil
}
