// Package reviewchain composes the ordered release code-review chain declared
// by a project's weft-review.yaml. It owns the policy parser, the V1 reviewer
// request builder, the deterministic static adapter and the serial runner.
//
// It is weft-local library code: it never writes storage (part 2b) and never
// judges a release (part 3). Every reviewer implementation is a small port; a
// stored-verdict replay source is the seam part 2b fills.
package reviewchain

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"wefthq.dev/weft/plugins/weft-local/internal/releasecode"
)

// PolicyPath is the tracked project policy file, read as the regular Git blob
// at the admitted head commit.
const PolicyPath = "weft-review.yaml"

// PolicyVersion is the only supported policy document version.
const PolicyVersion = 1

// Reviewer kinds declared by a version 1 policy.
const (
	KindStatic  = "static"
	KindCommand = "command"
	KindAttest  = "attest"
)

// Default reviewer IDs used when the policy file is confirmed absent.
const (
	DefaultStaticID = "static"
	DefaultAttestID = "attest"
)

var reviewerIDPattern = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)

// Provider identifies one composable reviewer provider tuple.
type Provider struct {
	PluginID        string `json:"plugin_id"`
	DiscoverySource string `json:"discovery_source"`
	Component       string `json:"component"`
}

// ReviewerSpec is one ordered entry of the policy's reviewers list.
type ReviewerSpec struct {
	ID         string
	Kind       string
	Provider   Provider
	ScriptPath string
	Args       []string
	ReviewerID string
	Model      string
}

// Policy is the normalized weft-review.yaml document.
type Policy struct {
	Version           int
	Reviewers         []ReviewerSpec
	Required          []string
	ImplementerModels []string
	builtIn           bool // Only confirmed absence selects the built-in validation rule.
}

// DefaultPolicy is the effective policy when the tracked file is confirmed
// absent. Keep attest available for task review. Only static is required
// for release deployment.
func DefaultPolicy() Policy {
	return Policy{
		Version: PolicyVersion,
		Reviewers: []ReviewerSpec{
			{ID: DefaultStaticID, Kind: KindStatic},
			{ID: DefaultAttestID, Kind: KindAttest},
		},
		Required: []string{DefaultStaticID},
		builtIn:  true,
	}
}

// ParsePolicy strictly decodes one closed weft-review.yaml document. It
// rejects aliases, anchors, merge keys, unknown and duplicate keys, non-strict
// scalar types, and every cross-field violation the design lists.
func ParsePolicy(raw []byte) (Policy, error) {
	root, err := decodeSingleDocument(raw)
	if err != nil {
		return Policy{}, err
	}
	m, err := readMapping(root, PolicyPath)
	if err != nil {
		return Policy{}, err
	}
	if err := allowOnly(m, PolicyPath, "version", "reviewers", "required", "implementer_models"); err != nil {
		return Policy{}, err
	}
	versionNode, ok := m.get("version")
	if !ok {
		return Policy{}, fmt.Errorf("%s: missing version", PolicyPath)
	}
	version, err := scalarInt(versionNode, PolicyPath+".version")
	if err != nil {
		return Policy{}, err
	}
	if version != PolicyVersion {
		return Policy{}, fmt.Errorf("%s: unsupported version %d", PolicyPath, version)
	}
	reviewersNode, ok := m.get("reviewers")
	if !ok {
		return Policy{}, fmt.Errorf("%s: missing reviewers", PolicyPath)
	}
	if reviewersNode.Kind != yaml.SequenceNode || len(reviewersNode.Content) == 0 {
		return Policy{}, fmt.Errorf("%s: reviewers must be a nonempty sequence", PolicyPath)
	}
	policy := Policy{Version: version}
	for i, node := range reviewersNode.Content {
		spec, err := parseReviewerSpec(node, i)
		if err != nil {
			return Policy{}, err
		}
		policy.Reviewers = append(policy.Reviewers, spec)
	}
	requiredNode, ok := m.get("required")
	if !ok {
		return Policy{}, fmt.Errorf("%s: missing required", PolicyPath)
	}
	required, err := stringSequence(requiredNode, PolicyPath+".required")
	if err != nil {
		return Policy{}, err
	}
	policy.Required = required
	models, err := optionalStringSequence(m, "implementer_models", PolicyPath)
	if err != nil {
		return Policy{}, err
	}
	policy.ImplementerModels = models
	if err := validatePolicy(&policy); err != nil {
		return Policy{}, err
	}
	normalizePolicy(&policy)
	return policy, nil
}

// Digest hashes the normalized policy separately from the request digest. The
// encoding is compact JSON over a canonical view with sorted sets and the
// args default applied, so an explicit `args: []` and an omitted args hash the
// same and required order does not matter.
func (p Policy) Digest() (string, error) {
	if p.builtIn {
		// The built-in policy is fixed. Reject any change to the roster,
		// required set or version before hashing it.
		if !reflect.DeepEqual(p, DefaultPolicy()) {
			return "", errors.New("altered built-in review policy")
		}
	} else if err := validatePolicy(&p); err != nil {
		return "", err
	}
	normalizePolicy(&p)
	raw, err := json.Marshal(canonicalPolicy(p))
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

type canonicalProvider struct {
	PluginID        string `json:"plugin_id"`
	DiscoverySource string `json:"discovery_source"`
	Component       string `json:"component"`
}

type canonicalReviewer struct {
	ID         string             `json:"id"`
	Kind       string             `json:"kind"`
	Provider   *canonicalProvider `json:"provider,omitempty"`
	ScriptPath string             `json:"script_path,omitempty"`
	Args       []string           `json:"args,omitempty"`
	ReviewerID string             `json:"reviewer_id,omitempty"`
	Model      string             `json:"model,omitempty"`
}

type canonicalDocument struct {
	Version           int                 `json:"version"`
	Reviewers         []canonicalReviewer `json:"reviewers"`
	Required          []string            `json:"required"`
	ImplementerModels []string            `json:"implementer_models,omitempty"`
}

func canonicalPolicy(p Policy) canonicalDocument {
	doc := canonicalDocument{Version: p.Version, Required: slices.Clone(p.Required)}
	if p.ImplementerModels != nil {
		doc.ImplementerModels = slices.Clone(p.ImplementerModels)
	}
	for _, spec := range p.Reviewers {
		entry := canonicalReviewer{ID: spec.ID, Kind: spec.Kind}
		if spec.Kind == KindCommand {
			entry.Provider = &canonicalProvider{PluginID: spec.Provider.PluginID, DiscoverySource: spec.Provider.DiscoverySource, Component: spec.Provider.Component}
			entry.ScriptPath = spec.ScriptPath
			entry.Args = slices.Clone(spec.Args)
			entry.ReviewerID = spec.ReviewerID
			entry.Model = spec.Model
		}
		doc.Reviewers = append(doc.Reviewers, entry)
	}
	return doc
}

func normalizePolicy(p *Policy) {
	slices.Sort(p.Required)
	models := p.ImplementerModels
	if models == nil {
		models = []string{}
	}
	slices.Sort(models)
	models = slices.Compact(models)
	p.ImplementerModels = models
}

func validatePolicy(p *Policy) error {
	if p.Version != PolicyVersion {
		return fmt.Errorf("%s: unsupported version %d", PolicyPath, p.Version)
	}
	if len(p.Reviewers) == 0 {
		return fmt.Errorf("%s: empty reviewers", PolicyPath)
	}
	if p.Reviewers[0].Kind != KindStatic {
		return fmt.Errorf("%s: the first reviewer must be static", PolicyPath)
	}
	seen := make(map[string]bool, len(p.Reviewers))
	kinds := make(map[string]string, len(p.Reviewers))
	staticCount, attestCount := 0, 0
	for _, spec := range p.Reviewers {
		if seen[spec.ID] {
			return fmt.Errorf("%s: duplicate reviewer ID %q", PolicyPath, spec.ID)
		}
		seen[spec.ID] = true
		kinds[spec.ID] = spec.Kind
		switch spec.Kind {
		case KindStatic:
			staticCount++
		case KindAttest:
			attestCount++
		case KindCommand:
		default:
			return fmt.Errorf("%s: unknown reviewer kind %q", PolicyPath, spec.Kind)
		}
	}
	if staticCount != 1 {
		return fmt.Errorf("%s: exactly one static reviewer is required", PolicyPath)
	}
	if attestCount > 1 {
		return fmt.Errorf("%s: at most one attest reviewer is allowed", PolicyPath)
	}
	attestSeen := false
	for _, spec := range p.Reviewers {
		if spec.Kind == KindAttest {
			attestSeen = true
			continue
		}
		if spec.Kind == KindCommand && attestSeen {
			return fmt.Errorf("%s: a command reviewer cannot follow an attest reviewer", PolicyPath)
		}
	}
	commands := make(map[string]string)
	for _, spec := range p.Reviewers {
		if spec.Kind != KindCommand {
			continue
		}
		key := commandKey(spec)
		if first, dup := commands[key]; dup {
			return fmt.Errorf("%s: reviewers %q and %q declare the same command", PolicyPath, first, spec.ID)
		}
		commands[key] = spec.ID
	}
	if len(p.Required) == 0 {
		return fmt.Errorf("%s: required must not be empty", PolicyPath)
	}
	required := make(map[string]bool, len(p.Required))
	hasStatic, hasJudge := false, false
	for _, id := range p.Required {
		if required[id] {
			return fmt.Errorf("%s: duplicate required reviewer %q", PolicyPath, id)
		}
		required[id] = true
		kind, ok := kinds[id]
		if !ok {
			return fmt.Errorf("%s: required reviewer %q is not declared", PolicyPath, id)
		}
		if kind == KindStatic {
			hasStatic = true
		}
		if kind == KindCommand || kind == KindAttest {
			hasJudge = true
		}
	}
	if !hasStatic {
		return fmt.Errorf("%s: required must include static", PolicyPath)
	}
	if !hasJudge {
		return fmt.Errorf("%s: required must include at least one judge", PolicyPath)
	}
	return nil
}

func commandKey(spec ReviewerSpec) string {
	raw, _ := json.Marshal(struct {
		Provider   Provider
		ScriptPath string
		Args       []string
		ReviewerID string
		Model      string
	}{spec.Provider, spec.ScriptPath, spec.Args, spec.ReviewerID, spec.Model})
	return string(raw)
}

// LoadPolicy reads weft-review.yaml as the regular Git blob at head. An
// untracked shadow, a non-regular blob, a checkout that differs, an invalid
// blob or a Git read error refuses; only a confirmed absence selects the
// default policy.
func LoadPolicy(ctx context.Context, root, head string) (Policy, error) {
	if !filepath.IsAbs(root) || filepath.Clean(root) != root {
		return Policy{}, fmt.Errorf("%s: root must be a clean absolute path", PolicyPath)
	}
	if (len(head) != 40 && len(head) != 64) || !lowerHex(head) {
		return Policy{}, fmt.Errorf("%s: invalid head commit", PolicyPath)
	}
	entry, err := releasecode.Git(ctx, root, 4096, "--literal-pathspecs", "ls-tree", "-z", head, "--", PolicyPath)
	if err != nil {
		return Policy{}, fmt.Errorf("%s: reading committed policy: %w", PolicyPath, err)
	}
	disk := filepath.Join(root, PolicyPath)
	diskInfo, diskErr := os.Lstat(disk)
	diskExists := diskErr == nil
	if diskErr != nil && !errors.Is(diskErr, os.ErrNotExist) {
		return Policy{}, fmt.Errorf("%s: inspecting checkout: %w", PolicyPath, diskErr)
	}
	if len(entry) == 0 {
		if diskExists {
			return Policy{}, fmt.Errorf("%s: untracked policy shadow at the reviewed commit", PolicyPath)
		}
		return DefaultPolicy(), nil
	}
	if !bytes.HasPrefix(entry, []byte("100644 blob ")) && !bytes.HasPrefix(entry, []byte("100755 blob ")) {
		return Policy{}, fmt.Errorf("%s: policy is not a regular tracked blob", PolicyPath)
	}
	blob, err := releasecode.Git(ctx, root, releasecode.MaxBytes(), "cat-file", "blob", head+":"+PolicyPath)
	if err != nil {
		return Policy{}, fmt.Errorf("%s: reading committed policy blob: %w", PolicyPath, err)
	}
	if !diskExists {
		return Policy{}, fmt.Errorf("%s: policy checkout is missing", PolicyPath)
	}
	if !diskInfo.Mode().IsRegular() {
		return Policy{}, fmt.Errorf("%s: policy checkout is not a regular file", PolicyPath)
	}
	onDisk, err := os.ReadFile(disk)
	if err != nil {
		return Policy{}, fmt.Errorf("%s: reading policy checkout: %w", PolicyPath, err)
	}
	if !bytes.Equal(onDisk, blob) {
		return Policy{}, fmt.Errorf("%s: policy checkout differs from the committed blob", PolicyPath)
	}
	return ParsePolicy(blob)
}

func lowerHex(s string) bool {
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// ── strict YAML walking ──────────────────────────────────────────────────

func decodeSingleDocument(raw []byte) (*yaml.Node, error) {
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("parse %s: %w", PolicyPath, err)
	}
	if err := rejectAliasesAndAnchors(&doc); err != nil {
		return nil, err
	}
	var trailing yaml.Node
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", PolicyPath, err)
		}
		return nil, fmt.Errorf("%s: expected one YAML document", PolicyPath)
	}
	if len(doc.Content) == 0 || doc.Content[0] == nil {
		return nil, fmt.Errorf("%s: empty document", PolicyPath)
	}
	root := doc.Content[0]
	if root.Kind == yaml.ScalarNode && root.Tag == "!!null" {
		return nil, fmt.Errorf("%s: empty document", PolicyPath)
	}
	return root, nil
}

func rejectAliasesAndAnchors(node *yaml.Node) error {
	if node == nil {
		return nil
	}
	if node.Kind == yaml.AliasNode {
		return fmt.Errorf("%s: YAML aliases are not allowed", PolicyPath)
	}
	if node.Anchor != "" {
		return fmt.Errorf("%s: YAML anchors are not allowed", PolicyPath)
	}
	for _, child := range node.Content {
		if err := rejectAliasesAndAnchors(child); err != nil {
			return err
		}
	}
	return nil
}

type yamlMapping struct {
	order  []string
	values map[string]*yaml.Node
}

func readMapping(node *yaml.Node, where string) (*yamlMapping, error) {
	if node.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s: expected a mapping", where)
	}
	if len(node.Content)%2 != 0 {
		return nil, fmt.Errorf("%s: malformed mapping", where)
	}
	m := &yamlMapping{values: make(map[string]*yaml.Node, len(node.Content)/2)}
	for i := 0; i+1 < len(node.Content); i += 2 {
		key := node.Content[i]
		if key.Kind == yaml.AliasNode || key.Tag == "!!merge" || key.Value == "<<" {
			return nil, fmt.Errorf("%s: YAML merge keys are not allowed", where)
		}
		if key.Kind != yaml.ScalarNode || key.Tag != "!!str" {
			return nil, fmt.Errorf("%s: mapping keys must be strings", where)
		}
		if _, dup := m.values[key.Value]; dup {
			return nil, fmt.Errorf("%s: duplicate key %q", where, key.Value)
		}
		m.order = append(m.order, key.Value)
		m.values[key.Value] = node.Content[i+1]
	}
	return m, nil
}

func (m *yamlMapping) get(key string) (*yaml.Node, bool) {
	node, ok := m.values[key]
	return node, ok
}

func allowOnly(m *yamlMapping, where string, allowed ...string) error {
	for _, key := range m.order {
		if !slices.Contains(allowed, key) {
			return fmt.Errorf("%s: unknown key %q", where, key)
		}
	}
	return nil
}

func scalarString(node *yaml.Node, where string) (string, error) {
	if node.Kind != yaml.ScalarNode || node.Tag != "!!str" {
		return "", fmt.Errorf("%s: expected a string", where)
	}
	return node.Value, nil
}

func scalarInt(node *yaml.Node, where string) (int, error) {
	if node.Kind != yaml.ScalarNode || node.Tag != "!!int" {
		return 0, fmt.Errorf("%s: expected an integer", where)
	}
	var value int
	if err := node.Decode(&value); err != nil {
		return 0, fmt.Errorf("%s: expected an integer", where)
	}
	return value, nil
}

func stringSequence(node *yaml.Node, where string) ([]string, error) {
	if node.Kind != yaml.SequenceNode {
		return nil, fmt.Errorf("%s: expected a sequence", where)
	}
	out := make([]string, 0, len(node.Content))
	for i, item := range node.Content {
		value, err := scalarString(item, fmt.Sprintf("%s[%d]", where, i))
		if err != nil {
			return nil, err
		}
		out = append(out, value)
	}
	return out, nil
}

func optionalStringSequence(m *yamlMapping, key, where string) ([]string, error) {
	node, ok := m.get(key)
	if !ok {
		return []string{}, nil
	}
	return stringSequence(node, where+"."+key)
}

func requiredNonblank(m *yamlMapping, key, where string) (string, error) {
	node, ok := m.get(key)
	if !ok {
		return "", fmt.Errorf("%s: missing %s", where, key)
	}
	value, err := scalarString(node, where+"."+key)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(value) == "" || strings.TrimSpace(value) != value || strings.ContainsRune(value, 0) {
		return "", fmt.Errorf("%s: invalid %s", where, key)
	}
	return value, nil
}

func parseReviewerSpec(node *yaml.Node, index int) (ReviewerSpec, error) {
	where := fmt.Sprintf("reviewers[%d]", index)
	m, err := readMapping(node, where)
	if err != nil {
		return ReviewerSpec{}, err
	}
	id, err := requiredNonblank(m, "id", where)
	if err != nil {
		return ReviewerSpec{}, err
	}
	if !reviewerIDPattern.MatchString(id) {
		return ReviewerSpec{}, fmt.Errorf("%s: invalid reviewer ID %q", where, id)
	}
	kind, err := requiredNonblank(m, "kind", where)
	if err != nil {
		return ReviewerSpec{}, err
	}
	spec := ReviewerSpec{ID: id, Kind: kind}
	switch kind {
	case KindStatic, KindAttest:
		if err := allowOnly(m, where, "id", "kind"); err != nil {
			return ReviewerSpec{}, err
		}
	case KindCommand:
		if err := allowOnly(m, where, "id", "kind", "provider", "script_path", "args", "reviewer_id", "model"); err != nil {
			return ReviewerSpec{}, err
		}
		providerNode, ok := m.get("provider")
		if !ok {
			return ReviewerSpec{}, fmt.Errorf("%s: missing provider", where)
		}
		provider, err := parseProvider(providerNode, where+".provider")
		if err != nil {
			return ReviewerSpec{}, err
		}
		spec.Provider = provider
		script, err := requiredNonblank(m, "script_path", where)
		if err != nil {
			return ReviewerSpec{}, err
		}
		spec.ScriptPath = script
		args, err := optionalStringSequence(m, "args", where)
		if err != nil {
			return ReviewerSpec{}, err
		}
		spec.Args = args
		reviewerID, err := requiredNonblank(m, "reviewer_id", where)
		if err != nil {
			return ReviewerSpec{}, err
		}
		spec.ReviewerID = reviewerID
		model, err := requiredNonblank(m, "model", where)
		if err != nil {
			return ReviewerSpec{}, err
		}
		spec.Model = model
	default:
		return ReviewerSpec{}, fmt.Errorf("%s: unknown reviewer kind %q", where, kind)
	}
	return spec, nil
}

func parseProvider(node *yaml.Node, where string) (Provider, error) {
	m, err := readMapping(node, where)
	if err != nil {
		return Provider{}, err
	}
	if err := allowOnly(m, where, "plugin_id", "discovery_source", "component"); err != nil {
		return Provider{}, err
	}
	pluginID, err := requiredNonblank(m, "plugin_id", where)
	if err != nil {
		return Provider{}, err
	}
	source, err := requiredNonblank(m, "discovery_source", where)
	if err != nil {
		return Provider{}, err
	}
	if !slices.Contains([]string{"project", "user", "installed", "embedded", "bundled"}, source) {
		return Provider{}, fmt.Errorf("%s: invalid discovery_source %q", where, source)
	}
	component, err := requiredNonblank(m, "component", where)
	if err != nil {
		return Provider{}, err
	}
	return Provider{PluginID: pluginID, DiscoverySource: source, Component: component}, nil
}
