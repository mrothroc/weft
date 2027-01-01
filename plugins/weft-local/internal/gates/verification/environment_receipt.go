package verification

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
)

// EnvironmentIdentity contains only facts checked before the command plan
// ran. The public image is an expectation, never an observation.
type EnvironmentIdentity struct {
	Plan         string            `json:"plan"`
	Present      []string          `json:"present,omitempty"`
	Tools        map[string]string `json:"tools,omitempty"`
	Image        string            `json:"image,omitempty"`
	ImageStatus  string            `json:"image_status,omitempty"`
	PolicyDigest string            `json:"policy_digest"`
}

func (p Policy) identity() *EnvironmentIdentity {
	e := p.Environment
	if e == nil {
		return nil
	}
	// Fixed fields exclude private checkout state and ambient inputs.
	public := struct {
		Version      int
		Source, Plan string
		Commands     [][]string
		TimeoutNS    int64
		Environment  Environment
	}{2, p.Source, "commands", p.Commands, int64(p.TestTimeout), *e}
	if p.qualifiedPrefix() {
		public.Plan = "go_test"
		public.Commands = [][]string{p.GoTest}
	}
	data, _ := json.Marshal(public) // Only strings, integers and collections of strings.
	id := &EnvironmentIdentity{Plan: public.Plan, Present: e.Required, Tools: e.Tools, Image: e.Image, PolicyDigest: fmt.Sprintf("%x", sha256.Sum256(data))}
	if e.Image != "" {
		id.ImageStatus = "image_unverifiable"
	}
	return id
}

func (id *EnvironmentIdentity) summary() string {
	// The closed name set and token bounds keep this below 512 bytes.
	parts := []string{"Declared verification commands passed"}
	if id.Plan == "go_test" {
		parts[0] = "Build passed"
	}
	if len(id.Present) > 0 {
		parts = append(parts, "present="+strings.Join(id.Present, ","))
	}
	for _, name := range slices.Sorted(maps.Keys(id.Tools)) {
		parts = append(parts, name+"="+id.Tools[name])
	}
	if id.Image != "" {
		parts = append(parts, id.ImageStatus+"="+id.Image)
	}
	return strings.Join(parts, " ")
}

func (r Receipt) validIdentity(raw json.RawMessage) bool {
	if r.Version == 1 {
		return raw == nil
	}
	id := r.Environment
	validVersion := r.Version == 2 || (r.Version == 3 && r.Build != nil)
	if !validVersion || id == nil || len(raw) > 1024 || (r.Build == nil && len(r.Commands) == 0) || (len(id.Present) == 0 && len(id.Tools) == 0 && id.Image == "") {
		return false
	}
	// Optional fields are absent when unused. Reject nulls and empty
	// collections that would otherwise decode like an omitted requirement.
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil ||
		(fields["tools"] != nil) != (len(id.Tools) > 0) ||
		(fields["present"] != nil) != (len(id.Present) > 0) ||
		(fields["image"] != nil) != (id.Image != "") ||
		(fields["image_status"] != nil) != (id.ImageStatus != "") {
		return false
	}
	if id.Image != "" && (len(id.Image) > 160 || !imageRef.MatchString(id.Image)) {
		return false
	}
	for i, name := range id.Present {
		if !slices.Contains(declaredImports, name) || i > 0 && id.Present[i-1] >= name {
			return false
		}
	}
	for name, token := range id.Tools {
		if probe, ok := toolProbes[name]; !ok || !probe.validVersion(token) {
			return false
		}
	}
	if r.Build != nil {
		// The public prefix and timeout are bound through the digest. Admission
		// recomputes it from the retained commit without trusting receipt argv.
		return id.Plan == "go_test" && len(id.PolicyDigest) == 64 && verificationOID(id.PolicyDigest) && (id.Image == "" || id.ImageStatus == "image_unverifiable")
	}
	policy := Policy{Source: r.Source, Environment: &Environment{Required: id.Present, Tools: id.Tools, Image: id.Image}}
	for _, cmd := range r.Commands {
		policy.Commands = append(policy.Commands, cmd.Argv)
	}
	return reflect.DeepEqual(id, policy.identity())
}

func (e *Environment) preserves(target *Environment) error {
	if target == nil {
		return nil
	}
	if e == nil {
		return fmt.Errorf("environment missing")
	}
	for _, name := range target.Required {
		if !slices.Contains(e.Required, name) {
			return fmt.Errorf("environment missing required %s", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(target.Tools)) {
		if e.Tools[name] != target.Tools[name] {
			return fmt.Errorf("environment changed pin for %s", name)
		}
	}
	if target.Image != "" && e.Image != target.Image {
		return fmt.Errorf("environment changed image expectation")
	}
	return nil
}
