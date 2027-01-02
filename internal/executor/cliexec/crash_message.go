package cliexec

import (
	"fmt"
	"strings"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
)

// Decide disclosure before clipping stderr. Even a non-warning outside the
// displayed window suppresses stdout, which can contain model output.
func warningsOnly(stderr string) bool {
	for line := range strings.SplitSeq(stderr, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		level, _, ok := strings.Cut(line, ":")
		if !ok || (!strings.EqualFold(level, "warning") && !strings.EqualFold(level, "warn")) {
			return false
		}
	}
	return true
}

const crashSeparator = " | "

// crashMessage receives sanitized streams. Reserve room for the evidence
// code that FinalizeEngineExit prepends before it normalizes the message.
func crashMessage(result execproc.Result, code string, includeStdout bool) (string, bool) {
	status := fmt.Sprintf("exit=%d", result.ExitCode)
	if result.ExitCode < 0 {
		status = fmt.Sprintf("exit=unknown (%d)", result.ExitCode)
	}
	budget := executor.FailureMessageLimit - len(status) - 1
	if code != "" {
		budget -= len(code) + len(": ")
	}
	var stdout string
	var truncated bool
	if includeStdout {
		stdout, truncated = crashExcerpt(result.Stdout, failureStdoutExcerptLimit)
		truncated = truncated || result.StdoutTruncated
		if stdout != "" {
			stdout = "stdout: " + stdout
			budget = min(2048, budget-len(stdout)-len(crashSeparator))
		}
	}
	stderr, cut := crashExcerpt(result.Stderr, budget)
	if stderr != "" {
		status += " " + stderr
	}
	if stdout != "" {
		if stderr != "" {
			status += crashSeparator
		} else {
			status += " "
		}
		status += stdout
	}
	return status, truncated || cut
}

// Give each selected line a share so a long trailing warning cannot
// consume the entire excerpt. Walk backwards to avoid splitting a large log.
func crashExcerpt(text string, budget int) (string, bool) {
	var lines [4]string
	start := len(lines)
	truncated := false
	for text != "" {
		i := strings.LastIndexByte(text, '\n')
		line := strings.TrimSpace(text[i+1:])
		text = text[:max(0, i)]
		if line == "" {
			continue
		}
		if start == 0 {
			truncated = true
			break
		}
		start--
		lines[start] = line
	}
	selected := lines[start:]
	if len(selected) == 0 {
		return "", false
	}
	share := (budget - (len(selected)-1)*len(crashSeparator)) / len(selected)
	for i, line := range selected {
		tail, cut := failureTail(line, share)
		selected[i], _ = executor.NormalizeFailureMessage(tail)
		truncated = truncated || cut
	}
	return strings.Join(selected, crashSeparator), truncated
}
