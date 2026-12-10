package redaction

import (
	"encoding/json"
	"sort"
	"strings"
	coreplugin "wefthq.dev/weft/core/plugin"
)

// EnvKeys includes registration and lease-root authority, which are separate
// from the declaration-gated operator/executor inventory.
func EnvKeys() []string {
	return append(coreplugin.CredentialEnvKeys(), "WEFT_WORKER_CREDENTIAL", "WEFT_LEASE_ROOT_AUTH")
}

// EnvValues preserves both parent and child values when a key is overridden.
func EnvValues(env []string) []string {
	keys := map[string]bool{}
	for _, k := range EnvKeys() {
		keys[strings.ToUpper(k)] = true
	}
	seen := map[string]bool{}
	var values []string
	add := func(v string) {
		if v != "" && !seen[v] {
			seen[v] = true
			values = append(values, v)
		}
	}
	for _, entry := range env {
		k, v, ok := strings.Cut(entry, "=")
		if !ok || !keys[strings.ToUpper(k)] {
			continue
		}
		add(v)
		if len(v) > MaxSecretBytes {
			continue
		} // admission refuses before decoding an oversized envelope
		var cred struct {
			AccessToken  string `json:"access_token"`
			RefreshToken string `json:"refresh_token"`
			Secret       string `json:"secret"`
			Reference    string `json:"reference"`
			Token        string `json:"token"`
		}
		if json.Unmarshal([]byte(v), &cred) == nil {
			add(cred.AccessToken)
			add(cred.RefreshToken)
			add(cred.Secret)
			add(cred.Reference)
			add(cred.Token)
		}
	}
	sort.Slice(values, func(i, j int) bool {
		if len(values[i]) == len(values[j]) {
			return values[i] < values[j]
		}
		return len(values[i]) > len(values[j])
	})
	return values
}
