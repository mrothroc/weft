package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/internal/storepaths"
)

const (
	beginMarkerPrefix = "# BEGIN gen-plan-review-scoring"
	endMarkerPrefix   = "# END gen-plan-review-scoring"
)

type stringList []string

func (s *stringList) String() string {
	return strings.Join(*s, ",")
}

func (s *stringList) Set(value string) error {
	*s = append(*s, value)
	return nil
}

func main() {
	if err := Run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// Run applies the plan_review scoring snippet to every target file. It is
// exported for unit tests.
func Run(args []string) error {
	cfg, err := parseFlags(args)
	if err != nil {
		return err
	}

	snippet, err := os.ReadFile(cfg.snippetPath)
	if err != nil {
		return fmt.Errorf("gen-plan-review-scoring: read snippet %q: %w", cfg.snippetPath, err)
	}
	if err := validateSnippet(cfg.snippetPath, snippet); err != nil {
		return err
	}

	for _, target := range cfg.targets {
		if err := applySnippet(target, snippet, cfg.verdictLine); err != nil {
			return err
		}
	}

	return nil
}

type config struct {
	snippetPath string
	verdictLine string
	targets     stringList
}

func parseFlags(args []string) (config, error) {
	var cfg config

	fs := flag.NewFlagSet("gen-plan-review-scoring", flag.ContinueOnError)
	fs.SetOutput(new(bytes.Buffer))
	fs.StringVar(&cfg.snippetPath, "snippet", "", "path to plan_review scoring snippet")
	fs.StringVar(&cfg.verdictLine, "verdict-line", "", "generated severity guidance for the task workflow")
	fs.Var(&cfg.targets, "target", "path to a workflow YAML target; may be repeated")

	if err := fs.Parse(args); err != nil {
		return cfg, err
	}
	if cfg.snippetPath == "" {
		return cfg, errors.New("gen-plan-review-scoring: --snippet is required")
	}
	if len(cfg.targets) == 0 {
		return cfg, errors.New("gen-plan-review-scoring: at least one --target is required")
	}

	return cfg, nil
}

func validateSnippet(path string, snippet []byte) error {
	switch {
	case len(snippet) == 0:
		return fmt.Errorf("gen-plan-review-scoring: snippet %q is empty", path)
	case !bytes.HasSuffix(snippet, []byte("\n")):
		return fmt.Errorf("gen-plan-review-scoring: snippet %q must end with a newline", path)
	case bytes.Contains(snippet, []byte("\t")):
		return fmt.Errorf("gen-plan-review-scoring: snippet %q contains tab characters", path)
	default:
		return nil
	}
}

func applySnippet(target string, snippet []byte, verdictLine string) error {
	data, err := os.ReadFile(target)
	if err != nil {
		return fmt.Errorf("gen-plan-review-scoring: read target %q: %w", target, err)
	}

	spliced, err := spliceSnippet(target, data, snippet)
	if err != nil {
		return err
	}

	if filepath.Base(target) == "software-engineering.yaml" {
		spliced, err = renderVerdictLines(spliced, verdictLine)
		if err != nil {
			return err
		}
	}
	if _, err := process.ParseProcessYAML(spliced); err != nil {
		return fmt.Errorf("gen-plan-review-scoring: parse spliced target %q: %w", target, err)
	}

	if bytes.Equal(spliced, data) {
		return nil
	}

	info, err := os.Stat(target)
	if err != nil {
		return fmt.Errorf("gen-plan-review-scoring: stat target %q: %w", target, err)
	}
	if err := writeScoringOutput(target, spliced, info.Mode()); err != nil {
		return fmt.Errorf("gen-plan-review-scoring: write target %q: %w", target, err)
	}

	return nil
}

// Update just the fallback and selectable verdict lines, preserving YAML layout.
func renderVerdictLines(data []byte, line string) ([]byte, error) {
	const prefix = "Use one of "
	const suffix = " for severity."
	if !strings.HasPrefix(line, prefix) || !strings.HasSuffix(line, suffix) || strings.ContainsAny(line, "\r\n") || len(line) <= len(prefix)+len(suffix) {
		return nil, errors.New("missing or invalid verdict severity guidance")
	}
	lines := strings.Split(string(data), "\n")
	sites := 0
	for i, s := range lines {
		body := strings.TrimLeft(s, " ")
		if strings.HasPrefix(body, prefix) && strings.HasSuffix(body, suffix) {
			lines[i] = s[:len(s)-len(body)] + line
			sites++
		}
	}
	if sites != 2 {
		return nil, fmt.Errorf("expected two verdict severity lines, got %d", sites)
	}
	return []byte(strings.Join(lines, "\n")), nil
}

func spliceSnippet(target string, data, snippet []byte) ([]byte, error) {
	lines := bytes.SplitAfter(data, []byte("\n"))
	beginIdx := -1
	endIdx := -1
	beginCount := 0
	endCount := 0

	for idx, line := range lines {
		trimmed := strings.TrimSpace(string(line))
		switch {
		case strings.HasPrefix(trimmed, beginMarkerPrefix):
			beginCount++
			if beginIdx == -1 {
				beginIdx = idx
			}
		case strings.HasPrefix(trimmed, endMarkerPrefix):
			endCount++
			if endIdx == -1 {
				endIdx = idx
			}
		}
	}

	if beginCount != 1 || endCount != 1 {
		return nil, fmt.Errorf("gen-plan-review-scoring: target %q must contain exactly one BEGIN and one END marker, got BEGIN=%d END=%d", target, beginCount, endCount)
	}
	if beginIdx >= endIdx {
		return nil, fmt.Errorf("gen-plan-review-scoring: target %q BEGIN marker must appear before END marker", target)
	}

	var out bytes.Buffer
	for _, line := range lines[:beginIdx+1] {
		out.Write(line)
	}
	out.Write(snippet)
	for _, line := range lines[endIdx:] {
		out.Write(line)
	}
	return out.Bytes(), nil
}

func writeScoringOutput(path string, data []byte, mode os.FileMode) (result error) {
	checked, err := storepaths.RefuseProtectedDestination(path, nil, nil)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, checked.Close()) }()

	flags := os.O_RDWR
	if checked.Fresh() {
		flags |= os.O_CREATE | os.O_EXCL
	}
	file, err := checked.Root.OpenFile(checked.Name, flags, mode)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, file.Close()) }()
	if err = checked.VerifyFile(file); err != nil {
		return err
	}
	if err = file.Truncate(0); err != nil {
		return err
	}
	_, err = file.Write(data)
	return err
}
