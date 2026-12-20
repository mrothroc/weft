package docregions

import (
	"bytes"
	"context"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/plugins/weft-local/internal/gatecache"
)

const generatorCaptureLimit = 1 << 20

func runGenerators(ctx context.Context, root string, snapshot repositorySnapshot, opts Options) (map[string][]byte, []Finding) {
	builds := newGeneratorBuilds(root, opts.BuildGoGenerators)
	defer builds.close()
	ids := make([]string, 0, len(snapshot.registry.Generators))
	for id := range snapshot.registry.Generators {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	prepared := make([]generator, 0, len(ids))
	for _, id := range ids {
		gen, finding := builds.prepare(ctx, snapshot.registry.Generators[id])
		if finding != nil {
			return nil, []Finding{*finding}
		}
		prepared = append(prepared, gen)
	}
	outputs := make(map[string][]byte, len(ids))
	for _, gen := range prepared {
		doc := snapshot.docs[gen.Target]
		output, finding := runGenerator(ctx, root, gen, doc)
		if finding != nil {
			return nil, []Finding{*finding}
		}
		outputs[gen.ID] = output
		if !opts.Paranoid {
			continue
		}
		second, finding := runGenerator(ctx, root, gen, doc)
		if finding != nil {
			return nil, []Finding{*finding}
		}
		if !bytes.Equal(output, second) {
			return nil, []Finding{policyFinding(
				"nondeterministic_generator", "HIGH", gen.Target, gen.ID,
				fmt.Sprintf("Generator %q emitted different bytes in two consecutive runs.", gen.ID),
				"Remove timestamps, randomness, host data, and unsorted iteration; then rerun verify --paranoid.",
			)}
		}
	}
	return outputs, nil
}

func runGenerator(ctx context.Context, root string, gen generator, doc *document) ([]byte, *Finding) {
	return runGeneratorWithCache(ctx, root, gen, doc, gatecache.Paths{})
}

func runGeneratorWithCache(ctx context.Context, root string, gen generator, doc *document, cache gatecache.Paths) ([]byte, *Finding) {
	result := execproc.Run(ctx, execproc.Spec{
		Binary:          gen.Command[0],
		Args:            gen.Command[1:],
		Dir:             root,
		Timeout:         gen.Timeout,
		WaitDelay:       execproc.CLIWaitDelay,
		Env:             cache.Apply(stableEnvironment(root), root),
		ReplaceEnv:      true,
		MaxCaptureBytes: generatorCaptureLimit,
	})
	if finding := generatorProcessFinding(gen, result); finding != nil {
		return nil, finding
	}
	return validateGeneratorOutput(gen, doc, []byte(result.Stdout))
}

func generatorProcessFinding(gen generator, result execproc.Result) *Finding {
	if result.StdoutTruncated || result.StderrTruncated {
		finding := operationalFinding(
			"generator_output_too_large", gen.Target, gen.ID,
			fmt.Sprintf("Generator %q exceeded the %d-byte stdout/stderr capture limit.", gen.ID, generatorCaptureLimit),
			"Make the generator output bounded and keep diagnostics concise.",
		)
		return &finding
	}
	if result.Class != execproc.Success {
		code := "generator_failed"
		description := fmt.Sprintf("Generator %q failed: %s", gen.ID, describeProcessFailure(result))
		switch result.Class {
		case execproc.Timeout:
			code = "generator_timeout"
			description = fmt.Sprintf("Generator %q exceeded its %s timeout.", gen.ID, gen.Timeout)
		case execproc.StartError:
			code = "generator_start_failed"
		case execproc.Cancelled:
			code = "generator_cancelled"
		}
		finding := operationalFinding(
			code, gen.Target, gen.ID, description,
			"Run the generator directly from the repository root, fix the failure, and retry.",
		)
		return &finding
	}
	return nil
}

func validateGeneratorOutput(gen generator, doc *document, output []byte) ([]byte, *Finding) {
	if !utf8.Valid(output) {
		finding := operationalFinding(
			"generator_invalid_utf8", gen.Target, gen.ID,
			fmt.Sprintf("Generator %q emitted invalid UTF-8.", gen.ID),
			"Emit valid UTF-8 Markdown on stdout.",
		)
		return nil, &finding
	}
	if len(bytes.TrimSpace(output)) == 0 {
		finding := operationalFinding(
			"generator_empty_output", gen.Target, gen.ID,
			fmt.Sprintf("Generator %q emitted empty or whitespace-only output.", gen.ID),
			"Fail when source data is missing, or emit an explicit body such as '_(none)_'.",
		)
		return nil, &finding
	}
	if bytes.Contains(output, []byte("weft:generated")) {
		finding := operationalFinding(
			"generator_marker_injection", gen.Target, gen.ID,
			fmt.Sprintf("Generator %q emitted a generated-region marker token.", gen.ID),
			"Escape or remove marker tokens from generator output.",
		)
		return nil, &finding
	}
	if doc == nil {
		finding := operationalFinding(
			"generator_target_unavailable", gen.Target, gen.ID,
			fmt.Sprintf("Generator %q target was not available after coverage validation.", gen.ID),
			"Restore the declared target and its matching region.",
		)
		return nil, &finding
	}
	if err := validateOutputNewlines(output, doc.Newline); err != nil {
		finding := operationalFinding(
			"generator_newline_mismatch", gen.Target, gen.ID,
			fmt.Sprintf("Generator %q output would not preserve the target newline convention: %v", gen.ID, err),
			"Emit the same LF or CRLF convention as the target and end the body with that newline.",
		)
		return nil, &finding
	}
	return output, nil
}

func validateOutputNewlines(output []byte, want string) error {
	got, err := newlineConvention(output)
	if err != nil {
		return err
	}
	if got != want {
		return fmt.Errorf("got %s, want %s", newlineName(got), newlineName(want))
	}
	if !bytes.HasSuffix(output, []byte(want)) {
		return fmt.Errorf("body does not end with %s", newlineName(want))
	}
	return nil
}

func newlineName(newline string) string {
	return strings.NewReplacer("\r", "CR", "\n", "LF").Replace(newline)
}
