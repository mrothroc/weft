package cli

import (
	"bytes"
	"strings"
)

// workflowProjectGuidance is the one source for the --project advice shown in
// `weft workflow show --help` and written as the header of
// .weft/workflows/default.yaml.
const workflowProjectGuidance = "To start a .weft/process.yaml, use 'weft workflow show --project'. " +
	"Plain 'weft workflow show' output carries full gate bodies (deterministic, dimensions, " +
	"stochastic, threshold) that tier-1 loading of .weft/process.yaml rejects."

const defaultWorkflowHeaderWidth = 78

// defaultWorkflowHeader is workflowProjectGuidance as a YAML comment block.
var defaultWorkflowHeader = commentBlock(workflowProjectGuidance, defaultWorkflowHeaderWidth)

func commentBlock(text string, width int) []byte {
	var out bytes.Buffer
	line := "#"
	for _, word := range strings.Fields(text) {
		if len(line)+1+len(word) > width && line != "#" {
			out.WriteString(line + "\n")
			line = "#"
		}
		line += " " + word
	}
	out.WriteString(line + "\n")
	return out.Bytes()
}

// defaultWorkflowFile returns the bytes init and reset write to
// .weft/workflows/default.yaml: the guidance header, then the bundled workflow
// unchanged.
func defaultWorkflowFile(bundled []byte) []byte {
	return append(bytes.Clone(defaultWorkflowHeader), bundled...)
}

// pristineDefaultWorkflow reports whether existing is an untouched default.yaml:
// the current header plus the bundled workflow, or the bundled workflow alone as
// written before the header existed.
func pristineDefaultWorkflow(existing, bundled []byte) bool {
	return bytes.Equal(existing, defaultWorkflowFile(bundled)) || bytes.Equal(existing, bundled)
}
