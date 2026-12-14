package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

type targetArm struct{ name, path, expectedPath, need, forbid string }
type targetEdit struct {
	name, file         string
	original, mutation []byte
}

// Each path must independently appear in the target's refusal. A refusal for
// another edit in the same invocation cannot satisfy a missing-coverage arm.
func targetGroupVerdict(rc int, log string, arms []targetArm) error {
	for _, arm := range arms {
		if err := targetVerdict(rc, log, arm.need, arm.expectedPath, arm.forbid); err != nil {
			return fmt.Errorf("%s: %w", arm.name, err)
		}
	}
	return nil
}
func targetArmNames(arms []targetArm) string {
	names := make([]string, 0, len(arms))
	for _, arm := range arms {
		names = append(names, arm.name)
	}
	return strings.Join(names, " + ")
}
func applyTargetEdits(root string, arms []targetArm) ([]targetEdit, error) {
	var edits []targetEdit
	for _, arm := range arms {
		file := filepath.Join(root, arm.path)
		original, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		var mutation []byte
		if arm.name == "registered-region" {
			marker := []byte("<!-- weft:generated id=verify-generated-selftest-region -->")
			if bytes.Count(original, marker) != 1 {
				return nil, fmt.Errorf("region mutation marker missing or ambiguous")
			}
			mutation = bytes.Replace(original, marker, append(bytes.Clone(marker), []byte("\nstale selftest body")...), 1)
		} else if strings.HasPrefix(arm.name, "m0-") {
			const field = `DefinitionDigest: "`
			_, suffix, ok := bytes.Cut(original, []byte(field))
			if !ok || len(suffix) < 65 || suffix[64] != '"' {
				return nil, fmt.Errorf("%s: missing site digest", arm.name)
			}
			mutation = bytes.Clone(original)
			offset := len(original) - len(suffix)
			mutation[offset] = '0'
			if suffix[0] == '0' {
				mutation[offset] = '1'
			}
		} else {
			mutation = append(bytes.Clone(original), []byte("\n<!-- target selftest edit -->\n")...)
		}
		if bytes.Equal(original, mutation) {
			return nil, fmt.Errorf("%s: mutation did not apply", arm.name)
		}
		if err := os.WriteFile(file, mutation, 0644); err != nil {
			return nil, err
		} // #nosec G703 -- Fixed fixture paths joined to an invocation-owned temporary root.
		edits = append(edits, targetEdit{arm.name, file, original, mutation})
	}
	return edits, nil
}
func checkTargetBytes(edits []targetEdit, out io.Writer) error {
	for _, edit := range edits {
		after, err := os.ReadFile(edit.file)
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(out, "%s SHA256 before=%x after=%x unchanged=%t\n", edit.name, sha256.Sum256(edit.mutation), sha256.Sum256(after), bytes.Equal(edit.mutation, after))
		if !bytes.Equal(edit.mutation, after) {
			return fmt.Errorf("%s: verification overwrote original bytes", edit.name)
		}
	}
	return nil
}
func restoreTargetEdits(edits []targetEdit, out io.Writer) error {
	for _, edit := range edits {
		if err := os.WriteFile(edit.file, edit.original, 0644); err != nil {
			return err
		} // #nosec G703 -- Restores the same fixed fixture paths in the invocation-owned temporary root.
		restored, err := os.ReadFile(edit.file)
		if err != nil {
			return err
		}
		if !bytes.Equal(restored, edit.original) {
			return fmt.Errorf("%s: restoration did not preserve bytes", edit.name)
		}
		_, _ = fmt.Fprintf(out, "%s restored exact bytes SHA256=%x\n", edit.name, sha256.Sum256(restored))
	}
	return nil
}
