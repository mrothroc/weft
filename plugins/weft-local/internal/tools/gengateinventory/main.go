// Command gengateinventory updates the local manifest from its canonical sources.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"wefthq.dev/weft/internal/skillmetadata"
	"wefthq.dev/weft/plugins/weft-local/internal/gatecatalog"
)

func main() {
	path := flag.String("manifest", "plugins/weft-local/plugin.yaml", "manifest path")
	flag.Parse()
	schemas := filepath.Join(filepath.Dir(*path), "schemas", "full")
	if err := generate(*path, schemas); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func generate(path, reviewSchemas string) error {
	if err := gatecatalog.Validate(); err != nil {
		return err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	original := data
	newline := "\n"
	if bytes.Contains(data, []byte("\r\n")) {
		newline = "\r\n"
	}
	data = bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n"))
	begin := []byte("  # BEGIN generated executable gate inventory\n")
	end := []byte("  # END generated executable gate inventory\n")
	if bytes.Count(data, begin) != 1 || bytes.Count(data, end) != 1 {
		return fmt.Errorf("%s: expected exactly one gate inventory marker pair", path)
	}
	start, stop := bytes.Index(data, begin), bytes.Index(data, end)
	if stop < start {
		return fmt.Errorf("%s: reversed inventory markers", path)
	}
	var out bytes.Buffer
	out.Write(data[:start])
	out.Write(begin)
	out.WriteString("  # Source: internal/gatecatalog.Entries; run make generate.\n  gates:\n")
	for _, entry := range gatecatalog.Entries {
		help, _ := json.Marshal(entry.EvidenceHelp)
		fmt.Fprintf(&out, "    - name: %s\n      type: %s\n", entry.Name, entry.Type)
		fmt.Fprintf(&out, "      evidence_help: %s\n", help)
		if entry.EvaluationTimeout > 0 {
			fmt.Fprintf(&out, "      evaluation_timeout: %s\n", entry.EvaluationTimeout)
		}
		if entry.ValidateEvaluationPolicy {
			out.WriteString("      validate_evaluation_policy: true\n")
		}
		declaration, _ := json.Marshal(entry.WorkerContext)
		fmt.Fprintf(&out, "      worker_context: %s\n", declaration)
	}
	out.Write(data[stop:])
	result := out.Bytes()
	if reviewSchemas != "" {
		result, err = syncReviewDescriptions(result, reviewSchemas)
		if err != nil {
			return err
		}
	}
	if newline == "\r\n" {
		result = bytes.ReplaceAll(result, []byte("\n"), []byte(newline))
	}
	prepared, err := skillmetadata.PrepareManifest(path, result)
	if err != nil {
		return err
	}
	prepared.Before = original
	return skillmetadata.WriteResult(prepared)
}
