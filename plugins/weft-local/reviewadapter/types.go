package reviewadapter

import (
	codegate "wefthq.dev/weft/plugins/weft-local/gates/code"
	pluginreview "wefthq.dev/weft/plugins/weft-local/internal/review"
	"wefthq.dev/weft/plugins/weft-local/sourcefile"
)

// CommandRuntime adapts rich plugin-owned review result envelopes to the
// neutral worker gate result shape.
type CommandRuntime struct{}

// ReviewResponse is the MCP-tool-output shape used by weft-local's
// design / code / plan / release review tools.
type ReviewResponse struct {
	Status        string                 `json:"status"`
	Findings      []pluginreview.Finding `json:"findings"`
	RawReviewText string                 `json:"raw_review_text,omitempty"`
	ParsedSummary string                 `json:"parsed_summary,omitempty"`
}

// CodeFile is the reviewadapter-facing name for the canonical sourcefile.File.
// It previously was an untagged local copy that was never JSON-marshaled;
// conversions to codegate.CodeFile and codereviewwire.File made that moot.
type CodeFile = sourcefile.File

// CodeInput is the reviewadapter-facing representation of a code-review
// request. It intentionally mirrors only the fields the local plugin runtime
// needs.
type CodeInput struct {
	Files       []CodeFile
	Focus       string
	ProjectName string
	ProjectID   string
	Guidance    string
	Root        string
	ReleaseID   string
}

func (in CodeInput) codeGateInput() codegate.CodeInput {
	// CodeFile and codegate.CodeFile are both aliases of the canonical
	// sourcefile.File, so the slice passes through without conversion.
	return codegate.CodeInput{
		Files:       in.Files,
		Focus:       in.Focus,
		ProjectName: in.ProjectName,
		ProjectID:   in.ProjectID,
		Guidance:    in.Guidance,
		Root:        in.Root,
		ReleaseID:   in.ReleaseID,
	}
}
