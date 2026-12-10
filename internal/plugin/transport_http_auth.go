package plugin

import (
	"fmt"
	"net/http"
	coreplugin "wefthq.dev/weft/core/plugin"
)

// AuthConfig describes authentication settings for HTTP transport.
type AuthConfig struct {
	Type     string            `yaml:"type" json:"type"`           // "bearer" or "custom"
	TokenEnv string            `yaml:"token_env" json:"token_env"` // env var name for bearer token
	Headers  map[string]string `yaml:"headers" json:"headers"`     // custom headers with ${ENV_VAR} substitution
}

// resolvedAuth holds resolved auth headers ready for injection.
type resolvedAuth struct {
	headers http.Header
}

// resolveAuth resolves an AuthConfig into concrete HTTP headers.
// It reads environment variables and fails fast if any are missing.
func resolveAuth(auth *AuthConfig, consumesCredentials bool) (*resolvedAuth, error) {
	if auth == nil {
		return nil, nil
	}

	resolved := &resolvedAuth{headers: make(http.Header)}

	switch auth.Type {
	case "bearer":
		if auth.TokenEnv == "" {
			return nil, fmt.Errorf("bearer auth requires token_env")
		}
		for _, key := range coreplugin.CredentialEnvKeys() {
			if canonicalEnvKey(auth.TokenEnv) == canonicalEnvKey(key) && !consumesCredentials {
				return nil, &ProtocolError{Code: "FORBIDDEN", Message: "credential environment reference requires consumes_credentials", Details: map[string]any{"error_kind": "credential_environment_not_declared"}}
			}
		}
		if canonicalEnvKey(auth.TokenEnv) == canonicalEnvKey(coreplugin.TaskTokenEnvKey) {
			return nil, unsupportedHTTPTaskToken()
		}
		value, err := SubstituteEnv("${" + auth.TokenEnv + "}")
		if err != nil {
			return nil, fmt.Errorf("resolving bearer token: %w", err)
		}
		resolved.headers.Set("Authorization", "Bearer "+value)

	case "custom":
		for key, tmpl := range auth.Headers {
			value, err := SubstituteEnv(tmpl)
			if err != nil {
				return nil, fmt.Errorf("resolving header %q: %w", key, err)
			}
			resolved.headers.Set(key, value)
		}

	default:
		return nil, fmt.Errorf("unsupported auth type: %q", auth.Type)
	}

	return resolved, nil
}

// apply injects resolved auth headers into an HTTP request.
func (ra *resolvedAuth) apply(req *http.Request) {
	if ra == nil {
		return
	}
	for key, values := range ra.headers {
		for _, v := range values {
			req.Header.Set(key, v)
		}
	}
}
