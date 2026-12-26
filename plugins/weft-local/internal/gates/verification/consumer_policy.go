package verification

import (
	"fmt"
	"regexp"
	"regexp/syntax"
	"slices"
	"strings"
	"time"
	"unicode"

	"gopkg.in/yaml.v3"
)

const consumersKey = "verification.binary_consumers"

type consumerPolicySpec struct {
	Build, Launcher []string
	Rules           []consumerRule
}

type consumerRule struct {
	Paths        []string
	Package, Run string
	Minimum      time.Duration
}

func consumerFields(path, key string, n *yaml.Node, allowed ...string) (map[string]*yaml.Node, error) {
	if n == nil || n.Kind != yaml.MappingNode || n.Tag != "!!map" {
		return nil, commandSchemaError(path, key, "expected mapping")
	}
	out := map[string]*yaml.Node{}
	for i := 0; i < len(n.Content); i += 2 {
		k := n.Content[i]
		if !yamlString(k) || !slices.Contains(allowed, k.Value) || out[k.Value] != nil {
			return nil, commandSchemaError(path, key+"."+k.Value, "unknown or duplicate key")
		}
		out[k.Value] = n.Content[i+1]
	}
	return out, nil
}

func parseConsumers(path string, n *yaml.Node, left time.Duration) (*consumerPolicySpec, error) {
	fields, err := consumerFields(path, consumersKey, n, "build", "launcher", "rules")
	if err != nil {
		return nil, err
	}
	c := new(consumerPolicySpec)
	for _, item := range []struct {
		name string
		dest *[]string
	}{{"build", &c.Build}, {"launcher", &c.Launcher}} {
		node := fields[item.name]
		if node == nil && item.name == "launcher" {
			continue
		}
		key := consumersKey + "." + item.name
		if node == nil || node.Tag != "!!seq" {
			return nil, commandSchemaError(path, key, "expected argv")
		}
		argv, err := parseArgv(path, key, node)
		if err != nil {
			return nil, err
		}
		for _, arg := range argv {
			if strings.TrimSpace(arg) == "" {
				return nil, commandSchemaError(path, key, "blank argument")
			}
		}
		*item.dest = argv
	}
	rules := fields["rules"]
	if rules == nil || rules.Kind != yaml.SequenceNode || rules.Tag != "!!seq" || len(rules.Content) == 0 || len(rules.Content) > 32 {
		return nil, commandSchemaError(path, consumersKey+".rules", "expected 1 to 32 rules")
	}
	seen := map[[2]string]bool{}
	for i, node := range rules.Content {
		key := fmt.Sprintf("%s.rules[%d]", consumersKey, i)
		r, err := parseRule(path, key, node)
		if err != nil {
			return nil, err
		}
		id := [2]string{r.Package, r.Run}
		if seen[id] {
			return nil, commandSchemaError(path, key, "duplicate package and filter")
		}
		seen[id] = true
		if r.Minimum >= left {
			return nil, commandSchemaError(path, key+".min_remaining", "floors must leave build time")
		}
		left -= r.Minimum
		c.Rules = append(c.Rules, r)
	}
	return c, nil
}

var consumerDirectory = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]*(/[a-zA-Z0-9_][a-zA-Z0-9_.-]*)*$`)

func validDirectory(s string) bool {
	return !strings.Contains(s, "...") && consumerDirectory.MatchString(s)
}

func parseRule(path, key string, node *yaml.Node) (consumerRule, error) {
	var r consumerRule
	fields, err := consumerFields(path, key, node, "paths", "package", "run", "min_remaining")
	if err != nil {
		return r, err
	}
	paths := fields["paths"]
	if paths == nil || paths.Tag != "!!seq" || paths.Kind != yaml.SequenceNode || len(paths.Content) == 0 {
		return r, commandSchemaError(path, key+".paths", "expected nonempty directory list")
	}
	seen := map[string]bool{}
	for i, p := range paths.Content {
		dir, ok := strings.CutSuffix(p.Value, "/")
		if !ok || !yamlString(p) || len(p.Value) > 256 || !validDirectory(dir) || seen[p.Value] {
			return r, commandSchemaError(path, fmt.Sprintf("%s.paths[%d]", key, i), "invalid or duplicate directory prefix")
		}
		seen[p.Value] = true
		r.Paths = append(r.Paths, p.Value)
	}
	pkg := fields["package"]
	if pkg == nil || !yamlString(pkg) || len(pkg.Value) > 256 || !strings.HasPrefix(pkg.Value, "./") || !validDirectory(pkg.Value[2:]) {
		return r, commandSchemaError(path, key+".package", "expected one ./ directory")
	}
	r.Package = pkg.Value
	floor := fields["min_remaining"]
	if floor == nil || !yamlString(floor) {
		return r, commandSchemaError(path, key+".min_remaining", "expected duration")
	}
	r.Minimum, err = time.ParseDuration(floor.Value)
	if err != nil || r.Minimum <= 0 {
		return r, commandSchemaError(path, key+".min_remaining", "expected positive duration")
	}
	if run := fields["run"]; run != nil {
		if !yamlString(run) || !validFilter(run.Value) {
			return r, commandSchemaError(path, key+".run", "invalid Go test filter")
		}
		r.Run = run.Value
	}
	return r, nil
}

// Go splits top-level alternatives across the entire path. Require grouping
// so the event reader can check each slash-separated level independently.
func validFilter(s string) bool {
	if len(s) > 512 || strings.IndexFunc(s, unicode.IsSpace) >= 0 || strings.IndexFunc(s, unicode.IsControl) >= 0 || strings.Contains(s, `\/`) {
		return false
	}
	for _, part := range strings.Split(s, "/") {
		if _, err := regexp.Compile(part); err != nil {
			return false
		}
		tree, err := syntax.Parse(part, syntax.Perl)
		if err != nil || emptyBranch(tree) {
			return false
		}
		depth := 0
		escaped := false
		for _, ch := range part {
			if escaped {
				escaped = false
				continue
			}
			switch ch {
			case '\\':
				escaped = true
			case '(':
				depth++
			case ')':
				depth--
			case '|':
				if depth == 0 {
					return false
				}
			}
		}
	}
	return true
}

func emptyBranch(r *syntax.Regexp) bool {
	return r.Op == syntax.OpEmptyMatch || slices.ContainsFunc(r.Sub, emptyBranch)
}
