package enginelaunch

import (
	"os"
	"strings"
	"testing"
)

// PushCredentialFixtureNames is deliberately independent of the policy list.
// The launched fake engines check every inherited value, not just a map helper.
var PushCredentialFixtureNames = []string{
	"GH_TOKEN", "GH_ENTERPRISE_TOKEN", "GITHUB_TOKEN", "GITHUB_ENTERPRISE_TOKEN",
	"GITLAB_TOKEN", "GL_TOKEN", "GITEA_TOKEN", "BITBUCKET_ACCESS_TOKEN", "BITBUCKET_APP_PASSWORD",
	"GIT_TOKEN", "GIT_ASKPASS", "SSH_ASKPASS", "SSH_ASKPASS_REQUIRE", "SSH_AUTH_SOCK", "SSH_AGENT_PID", "GIT_SSH", "GIT_SSH_COMMAND",
	"GIT_CONFIG_COUNT", "GIT_CONFIG_PARAMETERS", "GIT_CONFIG_KEY_42", "GIT_CONFIG_VALUE_42",
	"GH_CONFIG_DIR", "GCM_CREDENTIAL_STORE", "NETRC", "WEFT_TASK_TOKEN", "WEFT_ADHOC_REFERENCE_BOOTSTRAP",
}

// RepositorySelectorFixtureNames is independent of the launch policy inventory.
var RepositorySelectorFixtureNames = []string{
	"GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY",
	"GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_NAMESPACE", "GIT_CEILING_DIRECTORIES",
	"GIT_DISCOVERY_ACROSS_FILESYSTEM", "GIT_IMPLICIT_WORK_TREE",
}

// ProviderFixtureEnvironment contains only synthetic, non-authentic values.
func ProviderFixtureEnvironment() map[string]string {
	return map[string]string{
		"OPENROUTER_API_KEY": "fixture-router", "OPENAI_API_KEY": "fixture-openai", "ANTHROPIC_API_KEY": "fixture-anthropic",
		"CODEX_API_KEY": "fixture-codex", "CLAUDE_CODE_OAUTH_TOKEN": "fixture-oauth", "GOOGLE_API_KEY": "fixture-google",
		"AWS_ACCESS_KEY_ID": "fixture-access", "AWS_SECRET_ACCESS_KEY": "fixture-secret", "AWS_SESSION_TOKEN": "fixture-session",
		"OPENAI_BASE_URL": "https://inference.fixture.invalid/v1?mode=fixture", "ANTHROPIC_BASE_URL": "https://inference.fixture.invalid/other",
		"CODEX_HOME": "/fixture/codex home", "CLAUDE_CONFIG_DIR": "/fixture/claude", "PI_CODING_AGENT_DIR": "/fixture/pi", "OPENCODE_CONFIG_DIR": "/fixture/opencode",
		"HTTPS_PROXY": "https://fixture-user:fixture-password@proxy.fixture.invalid:8443", "http_proxy": "http://proxy.fixture.invalid:8080", "ALL_PROXY": "socks5://proxy.fixture.invalid:1080",
	}
}

func (f *LaunchFixture) environmentProbe(t *testing.T) string {
	t.Helper()
	script := "#!/bin/sh\n: > " + shellPath(f.Root+"/environment.failures") + "\n"
	failure := func(name string) string {
		return "printf '%s\\n' " + shellPath(name) + " >> " + shellPath(f.Root+"/environment.failures")
	}
	for name, value := range ProviderFixtureEnvironment() {
		t.Setenv(name, value)
		script += "[ \"${" + name + "-}\" = " + shellPath(value) + " ] || " + failure(name) + "\n"
	}
	for _, name := range PushCredentialFixtureNames {
		value := "inherited-push-marker"
		switch name {
		case "GIT_CONFIG_COUNT":
			value = "0"
		case "GIT_CONFIG_PARAMETERS":
			value = ""
		case "GIT_CONFIG_KEY_42":
			value = "push.default"
		}
		t.Setenv(name, value)
		switch name {
		case "GIT_ASKPASS", "SSH_ASKPASS":
			script += "[ \"${" + name + "-}\" = /usr/bin/false ] || " + failure(name) + "\n"
		case "SSH_ASKPASS_REQUIRE":
			script += "[ \"${" + name + "-}\" = never ] || " + failure(name) + "\n"
		case "WEFT_TASK_TOKEN":
			script += "[ \"${WEFT_TASK_TOKEN-}\" = bound-fixture ] || " + failure(name) + "\n"
		case "GIT_CONFIG_COUNT":
			script += "[ \"${GIT_CONFIG_COUNT-0}\" -gt 0 ] || " + failure(name) + "\n"
		default:
			script += "[ \"${" + name + "+present}\" != present ] || " + failure(name) + "\n"
		}
	}
	for _, name := range RepositorySelectorFixtureNames {
		t.Setenv(name, "inherited-selector-marker")
		script += "[ \"${" + name + "+present}\" != present ] || " + failure(name) + "\n"
	}
	return script + strings.TrimPrefix(f.script, "#!/bin/sh\n")
}

func (f *LaunchFixture) checkEnvironment(t *testing.T) {
	t.Helper()
	data, err := os.ReadFile(f.Root + "/environment.failures")
	if err != nil {
		t.Fatal(err)
	}
	if len(data) != 0 {
		t.Errorf("launch environment contract failed for names: %s", data)
	}
}
