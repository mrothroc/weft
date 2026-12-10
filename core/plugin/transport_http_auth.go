package plugin

// AuthConfig describes authentication settings for a plugin's HTTP transport.
// It is part of the plugin manifest schema (Manifest.Auth) and is parsed during
// discovery. The concrete header-resolution logic that consumed this type lived
// with the host-side HTTP transport, which is implemented in internal/plugin;
// core/plugin retains only the manifest schema shape so manifests can be parsed
// and validated without depending on a transport implementation.
type AuthConfig struct {
	Type     string            `yaml:"type"`      // "bearer" or "custom"
	TokenEnv string            `yaml:"token_env"` // env var name for bearer token
	Headers  map[string]string `yaml:"headers"`   // custom headers with ${ENV_VAR} substitution
}
