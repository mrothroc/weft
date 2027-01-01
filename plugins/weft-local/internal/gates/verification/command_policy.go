package verification

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/plugins/weft-local/internal/verificationbudget"
)

const (
	environmentKey       = "verification.environment"
	commandsKey          = "verification.commands"
	goTestKey            = "verification.go_test"
	testTimeoutKey       = "verification.test_timeout"
	workflowPolicyPath   = ".weft/process.yaml"
	standalonePolicyPath = ".weft/verification.yaml"
)

// Policy is the compiled command plan used for evaluation and landing planning.
type Policy struct {
	Consumers   *consumerPolicySpec `json:",omitempty"`
	Source      string
	Commands    [][]string
	GoTest      []string
	TestTimeout time.Duration
	Environment *Environment `json:",omitempty"`
	bound       bool
}

func loadVerificationPolicy(root string) (Policy, error) {
	workflow, err := process.LoadProjectWorkflowFile(root)
	if err != nil {
		var syntax *process.YAMLSyntaxError
		if errors.As(err, &syntax) {
			return Policy{}, fmt.Errorf("YAML syntax error reading %s: %w", commandsKey, err)
		}
		return Policy{}, err
	}
	if workflow != nil && workflow.Tier == 1 {
		block, err := workflowVerificationBlock(workflow.Path, workflow.Data)
		if err != nil {
			return Policy{}, err
		}
		if block != nil {
			policy, err := compileWorkflowPolicy(workflow.Path, block)
			policy.Source = workflowPolicyPath
			if err == nil && (policy.qualifiedPrefix() || policy.Consumers != nil) {
				_, err = policy.rootModule(root)
			}
			return policy, err
		}
	}
	path := filepath.Join(root, standalonePolicyPath)
	data, err := readPolicyFile(root, standalonePolicyPath)
	if data == nil || err != nil {
		return Policy{}, err
	}
	return compileStandalonePolicy(path, data)
}

func workflowVerificationBlock(path string, data []byte) (*yaml.Node, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("%s: YAML syntax error reading %s: %w", path, commandsKey, err)
	}
	if len(doc.Content) > 0 && doc.Content[0].Kind == yaml.MappingNode {
		var block *yaml.Node
		top := doc.Content[0].Content
		for i := 0; i < len(top); i += 2 {
			if top[i].Value == "verification" {
				if block != nil {
					return nil, commandSchemaError(path, "verification", "duplicate key")
				}
				block = top[i+1]
			}
		}
		return block, nil
	}
	return nil, nil
}

func compileStandalonePolicy(path string, data []byte) (Policy, error) {
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	var doc, trailing yaml.Node
	if err := decoder.Decode(&doc); err != nil {
		return Policy{}, fmt.Errorf("%s: %w", path, err)
	}
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err != nil {
			return Policy{}, fmt.Errorf("%s: %w", path, err)
		}
		return Policy{}, commandSchemaError(path, "verification", "expected one YAML document")
	}
	if len(doc.Content) != 1 || !singleYAMLField(doc.Content[0], "verification") {
		return Policy{}, commandSchemaError(path, commandsKey, "expected a verification mapping")
	}
	block := doc.Content[0].Content[1]
	for i := 0; i < len(block.Content); i += 2 {
		if key := block.Content[i].Value; key != "commands" && key != "environment" {
			return Policy{}, commandSchemaError(path, commandsKey, "expected commands and optional environment")
		}
	}
	policy, err := compileWorkflowPolicy(path, block)
	if err == nil && len(policy.Commands) == 0 {
		return Policy{}, commandSchemaError(path, commandsKey, "expected a nonempty sequence of argv lists")
	}
	policy.Source = standalonePolicyPath
	return policy, err
}

func singleYAMLField(node *yaml.Node, key string) bool {
	return node.Kind == yaml.MappingNode && len(node.Content) == 2 &&
		node.Content[0].Kind == yaml.ScalarNode && node.Content[0].Tag == "!!str" && node.Content[0].Value == key
}

func compileWorkflowPolicy(path string, block *yaml.Node) (Policy, error) {
	if block.Kind != yaml.MappingNode {
		return Policy{}, commandSchemaError(path, "verification", "expected a mapping")
	}
	entries := make(map[string]*yaml.Node, 3)
	for i := 0; i < len(block.Content); i += 2 {
		key := block.Content[i]
		if key.Kind != yaml.ScalarNode || key.Tag != "!!str" {
			return Policy{}, commandSchemaError(path, "verification", "expected a commands key")
		}
		keyPath := "verification." + key.Value
		if keyPath != commandsKey && keyPath != goTestKey && keyPath != testTimeoutKey && keyPath != environmentKey && keyPath != consumersKey {
			return Policy{}, commandSchemaError(path, keyPath, "unknown key")
		}
		if entries[keyPath] != nil {
			if keyPath == testTimeoutKey {
				return Policy{}, &budgetError{commandSchemaError(path, keyPath, "duplicate key")}
			}
			return Policy{}, commandSchemaError(path, keyPath, "duplicate key")
		}
		entries[keyPath] = block.Content[i+1]
	}
	commands, goTest := entries[commandsKey], entries[goTestKey]
	if commands != nil && goTest != nil {
		return Policy{}, commandSchemaError(path, "verification", "declare either "+commandsKey+" or "+goTestKey+", not both")
	}
	var policy Policy
	if node := entries[environmentKey]; node != nil {
		if goTest == nil && (commands == nil || len(commands.Content) == 0) {
			return Policy{}, commandSchemaError(path, environmentKey, "requires nonempty commands or an explicit test prefix")
		}
		var err error
		policy.Environment, err = parseEnvironment(path, node)
		if err != nil {
			return Policy{}, err
		}
	}
	if timeout := entries[testTimeoutKey]; timeout != nil {
		if commands != nil {
			return Policy{}, commandSchemaError(path, testTimeoutKey, "cannot be used with "+commandsKey)
		}
		if timeout.Kind != yaml.ScalarNode || timeout.Tag != "!!str" {
			return Policy{}, &budgetError{commandSchemaError(path, testTimeoutKey, "expected a positive Go duration string")}
		}
		parsed, err := time.ParseDuration(timeout.Value)
		if err != nil || parsed <= 0 {
			return Policy{}, &budgetError{commandSchemaError(path, testTimeoutKey, fmt.Sprintf("expected a positive Go duration string up to %s, got %.80q", maxTimeout, timeout.Value))}
		}
		policy.TestTimeout = parsed
	}
	if goTest != nil {
		argv, err := parseArgv(path, goTestKey, goTest)
		if err != nil {
			return Policy{}, err
		}
		policy.GoTest = argv
	}
	if commands != nil {
		var err error
		policy.Commands, err = parseCommandList(path, commands)
		if err != nil {
			return Policy{}, err
		}
	}
	if node := entries[consumersKey]; node != nil {
		if commands != nil || policy.Environment != nil || policy.TestTimeout <= 0 {
			return Policy{}, commandSchemaError(path, consumersKey, "requires test_timeout and a Go plan without commands or environment")
		}
		spec, err := parseConsumers(path, node, policy.TestTimeout)
		if err != nil {
			return Policy{}, err
		}
		policy.Consumers = spec
	}
	if err := policy.validateBudget(path, verificationbudget.Maximum); err != nil {
		return Policy{}, err
	}
	return policy, nil
}

func parseCommandList(path string, commands *yaml.Node) ([][]string, error) {
	if commands.Kind != yaml.SequenceNode {
		return nil, commandSchemaError(path, commandsKey, "expected a sequence of argv lists")
	}
	var plan [][]string
	for i, command := range commands.Content {
		key := fmt.Sprintf("%s[%d]", commandsKey, i)
		argv, err := parseArgv(path, key, command)
		if err != nil {
			return nil, err
		}
		plan = append(plan, argv)
	}
	return plan, nil
}

func parseArgv(path, key string, node *yaml.Node) ([]string, error) {
	if node.Kind != yaml.SequenceNode || len(node.Content) == 0 {
		return nil, commandSchemaError(path, key, fmt.Sprintf("line %d, column %d: expected a nonempty argv list", node.Line, node.Column))
	}
	argv := make([]string, 0, len(node.Content))
	for i, arg := range node.Content {
		argKey := fmt.Sprintf("%s[%d]", key, i)
		if arg.Kind != yaml.ScalarNode || arg.Tag != "!!str" || strings.ContainsRune(arg.Value, 0) {
			return nil, commandSchemaError(path, argKey, fmt.Sprintf("line %d, column %d: expected a string without NUL bytes", arg.Line, arg.Column))
		}
		if i == 0 && strings.TrimSpace(arg.Value) == "" {
			return nil, commandSchemaError(path, argKey, fmt.Sprintf("line %d, column %d: expected a nonblank executable", arg.Line, arg.Column))
		}
		argv = append(argv, arg.Value)
	}
	return argv, nil
}

func commandSchemaError(path, key, reason string) error {
	return fmt.Errorf("%s: verification schema error at %s: %s", path, key, reason)
}

func (p Policy) qualifiedPrefix() bool { return p.Environment != nil && len(p.GoTest) > 0 }

func (p Policy) rootModule(root string) (bool, error) {
	exists, err := rootModuleExists(root)
	if err == nil && !exists && p.Consumers != nil {
		return false, commandSchemaError(workflowPolicyPath, consumersKey, "requires a root go.mod")
	}
	if err == nil && !exists && p.qualifiedPrefix() {
		return false, commandSchemaError(workflowPolicyPath, goTestKey, "environment requires a root go.mod")
	}
	return exists, err
}

func rootModuleExists(root string) (bool, error) {
	path := filepath.Join(root, "go.mod")
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, fmt.Errorf("inspect %s: %w", path, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		return false, fmt.Errorf("inspect %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return false, fmt.Errorf("%s: expected a regular file", path)
	}
	return true, nil
}

var declaredImports = []string{"PATH", "HOME", "TMPDIR", "GOTMPDIR", "GOCACHE", "GOPATH", "GOMODCACHE", "XDG_CACHE_HOME", "GOMAXPROCS", "USER", "LOGNAME"}

func declaredCommandEnvironment(root string) []string {
	env := []string{"LANG=C", "LC_ALL=C", "TZ=UTC", "NO_COLOR=1", "GIT_TERMINAL_PROMPT=0", "PWD=" + root}
	for _, key := range declaredImports {
		if value, ok := os.LookupEnv(key); ok {
			if value == "" && (key == "USER" || key == "LOGNAME") {
				continue
			}
			env = append(env, key+"="+value)
		}
	}
	return env
}
