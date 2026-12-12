package claude

import (
	"bytes"
	"embed"
	"text/template"

	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/cliexec"
)

//go:embed prompt.tmpl
var promptFS embed.FS

var promptTmpl = template.Must(
	template.New("prompt.tmpl").
		Funcs(template.FuncMap{
			// renderExtra is the shared, adapter-neutral decision for which
			// Context.Extra entries render and how (skips reserved weft.* signal
			// keys, renders Stringer/string/%v). It keeps Claude's template-based
			// prompt consistent with the codex + opencode cliexec builder.
			"renderExtra": executor.RenderableExtra,
		}).
		ParseFS(promptFS, "prompt.tmpl"),
)

// GeneratePrompt renders a complete Claude Code prompt from a Quest.
//
// The template contributes no trailing newline of its own. A guide-less quest
// ends at the section separator ("\n\n", the same trailing bytes as
// cliexec.BuildQuestPrompt) and an AgentGuide line is terminated by exactly one
// newline; the file's final newline is trimmed by the template. Nothing
// downstream needs more: the prompt reaches the Claude CLI on stdin
// (ClaudeCodeExecutor.Execute -> cliexec.Invocation.Stdin), never argv.
// TestGeneratePrompt_TrailingNewlines pins those bytes.
func GeneratePrompt(quest *executor.Quest) (string, error) {
	var buf bytes.Buffer
	if err := promptTmpl.Execute(&buf, quest); err != nil {
		return "", err
	}
	// Limits render before review feedback so the actionable findings stay last.
	prompt := cliexec.AppendLimitsData(buf.String(), quest)
	return cliexec.AppendFeedbackData(prompt, quest), nil
}
