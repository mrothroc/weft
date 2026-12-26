// Command gen-weft-process derives Weft's project-local development workflow
// from the canonical software-engineering lifecycle and adds repository-only
// generated-document enforcement.
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"
	"wefthq.dev/weft/internal/storepaths"
	sdlccontract "wefthq.dev/weft/sdlc-contract"
)

const generatedHeader = "# Generated from sdlc-contract/workflows/software-engineering.yaml by tools/gen-weft-process; DO NOT EDIT.\n"

func main() {
	out := flag.String("out", "", "output path for Weft's project-local process")
	flag.Parse()
	if *out == "" {
		fail("--out is required")
	}

	data, err := generate(sdlccontract.MustRead("software-engineering"))
	if err != nil {
		fail("generate: %v", err)
	}
	if err := writeIfChanged(*out, data); err != nil {
		fail("write: %v", err)
	}
}

func generate(source []byte) ([]byte, error) {
	var document yaml.Node
	if err := yaml.Unmarshal(source, &document); err != nil {
		return nil, fmt.Errorf("parse canonical workflow: %w", err)
	}
	if len(document.Content) != 1 || document.Content[0].Kind != yaml.MappingNode {
		return nil, errors.New("canonical workflow must be one YAML mapping")
	}
	root := document.Content[0]
	processNode, err := requiredMapValue(root, "process", yaml.MappingNode)
	if err != nil {
		return nil, err
	}
	if err := setRequiredScalar(processNode, "name", "weft-development"); err != nil {
		return nil, err
	}
	if err := setRequiredScalar(processNode, "description", "Weft development workflow with generated-document currency enforcement"); err != nil {
		return nil, err
	}

	bindings, err := requiredMapValue(root, "gate_bindings", yaml.SequenceNode)
	if err != nil {
		return nil, err
	}
	if hasGateBinding(bindings, "docs_current") {
		return nil, errors.New("canonical workflow unexpectedly already binds docs_current")
	}
	bindings.Content = append(bindings.Content, docsCurrentBinding())

	gates, err := requiredMapValue(root, "gates", yaml.MappingNode)
	if err != nil {
		return nil, err
	}
	if err := replaceGateBodies(gates); err != nil {
		return nil, err
	}
	for i := 0; i < len(root.Content); i += 2 {
		if root.Content[i].Value == "verification" {
			return nil, errors.New("canonical workflow unexpectedly declares verification policy")
		}
	}
	// Keep lint on ordinary packages. Consumer builds and filtered tests
	// use separate pinned commands so the gate can observe each outcome.
	verification := mapping(
		scalar("go_test"), sequence("go", "run", "-tags=weft_repo_lint", "./tools/verification-go-test", "--", "test"),
		scalar("test_timeout"), scalar("15m"),
		scalar("binary_consumers"), mapping(
			scalar("launcher"), sequence("go", "run", "./tools/verification-go-test", "--", "pinned"),
			scalar("build"), sequence("make", "-s", "build"),
			scalar("rules"), &yaml.Node{Kind: yaml.SequenceNode, Content: []*yaml.Node{
				consumer("./test/e2e/capstones/adhocorch", "^TestAOCapstone$/^(1|4|5|6|10)_", "core/", "internal/daemon/"),
				consumer("./test/e2e/cli_singleshot", "^TestCacheRefusalAuditAndDispatch$", "plugins/weft-local/internal/gatecache/"),
			}},
		),
	)
	root.Content = append(root.Content, scalar("verification"), verification)

	var encoded bytes.Buffer
	encoder := yaml.NewEncoder(&encoded)
	encoder.SetIndent(2)
	if err := encoder.Encode(&document); err != nil {
		return nil, fmt.Errorf("encode project workflow: %w", err)
	}
	if err := encoder.Close(); err != nil {
		return nil, fmt.Errorf("close YAML encoder: %w", err)
	}
	return append([]byte(generatedHeader), encoded.Bytes()...), nil
}

func requiredMapValue(mapping *yaml.Node, key string, kind yaml.Kind) (*yaml.Node, error) {
	if mapping.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("parent of %q is not a mapping", key)
	}
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value != key {
			continue
		}
		value := mapping.Content[i+1]
		if value.Kind != kind {
			return nil, fmt.Errorf("%q has YAML kind %d, want %d", key, value.Kind, kind)
		}
		return value, nil
	}
	return nil, fmt.Errorf("canonical workflow is missing %q", key)
}

func setRequiredScalar(mapping *yaml.Node, key, value string) error {
	node, err := requiredMapValue(mapping, key, yaml.ScalarNode)
	if err != nil {
		return err
	}
	node.Value = value
	return nil
}

func hasGateBinding(bindings *yaml.Node, gate string) bool {
	for _, binding := range bindings.Content {
		if binding.Kind != yaml.MappingNode {
			continue
		}
		value, err := requiredMapValue(binding, "gate", yaml.ScalarNode)
		if err == nil && value.Value == gate {
			return true
		}
	}
	return false
}

func docsCurrentBinding() *yaml.Node {
	return mapping(
		scalar("transition"), mapping(
			scalar("from"), scalar("in_progress"),
			scalar("to"), scalar("verified"),
		),
		scalar("gate"), scalar("docs_current"),
		scalar("auto"), boolScalar(true),
	)
}

func replaceGateBodies(gates *yaml.Node) error {
	if len(gates.Content)%2 != 0 {
		return errors.New("gates mapping has an odd node count")
	}
	for i := 0; i < len(gates.Content); i += 2 {
		if gates.Content[i].Value == "docs_current" {
			return errors.New("canonical workflow unexpectedly declares docs_current")
		}
		gates.Content[i+1] = mapping()
	}
	gates.Content = append(gates.Content, scalar("docs_current"), mapping())
	return nil
}

func mapping(content ...*yaml.Node) *yaml.Node {
	return &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: content}
}

func scalar(value string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value}
}

func boolScalar(value bool) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: fmt.Sprint(value)}
}

func writeIfChanged(path string, data []byte) error {
	existing, err := os.ReadFile(path)
	if err == nil && bytes.Equal(existing, data) {
		return nil
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read %q: %w", path, err)
	}
	if err := writeProcessOutput(path, data, 0o644); err != nil {
		return fmt.Errorf("write %q: %w", path, err)
	}
	return nil
}

func fail(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "gen-weft-process: "+format+"\n", args...)
	os.Exit(1)
}

func writeProcessOutput(path string, data []byte, mode os.FileMode) (result error) {
	checked, err := storepaths.RefuseProtectedDestination(path, nil, nil)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, checked.Close()) }()
	if err = checked.Root.MkdirAll(filepath.Dir(checked.Name), 0755); err != nil {
		return err
	}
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

func sequence(values ...string) *yaml.Node {
	n := &yaml.Node{Kind: yaml.SequenceNode, Style: yaml.FlowStyle}
	for _, v := range values {
		n.Content = append(n.Content, scalar(v))
	}
	return n
}

func consumer(pkg, filter string, paths ...string) *yaml.Node {
	return mapping(scalar("paths"), sequence(paths...), scalar("package"), scalar(pkg), scalar("run"), scalar(filter), scalar("min_remaining"), scalar("2m"))
}
