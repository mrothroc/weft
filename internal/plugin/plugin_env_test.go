package plugin

import (
	"os"
	"reflect"
	"testing"
)

func TestNeutralEnvKeys_FixedNeutralKeys(t *testing.T) {
	want := []string{"WEFT_PROJECT_ROOT", "WEFT_DB", "WEFT_PLUGIN_CONFIG", "WEFT_WORKSPACE", StoreAbsentReadsEnvKey, AdhocIssuerInspectionEnv}
	if !reflect.DeepEqual(NeutralEnvKeys, want) {
		t.Fatalf("NeutralEnvKeys = %v, want %v", NeutralEnvKeys, want)
	}
}

func TestBuildPluginEnvironment_AllNeutralKeysPresent(t *testing.T) {
	projectRoot := t.TempDir()
	dbPath := projectRoot + "/weft.db"
	configJSON := `{"mode":"local"}`

	got := BuildPluginEnvironment(projectRoot, dbPath, configJSON, nil, nil, &Manifest{})

	for key, want := range map[string]string{
		"WEFT_PROJECT_ROOT":    projectRoot,
		"WEFT_DB":              dbPath,
		"WEFT_PLUGIN_CONFIG":   configJSON,
		"WEFT_WORKSPACE":       "",
		StoreAbsentReadsEnvKey: "0",
	} {
		if got.Env[key] != want {
			t.Fatalf("Env[%s] = %q, want %q", key, got.Env[key], want)
		}
	}
}

func TestBuildPluginEnvironment_CredentialOmittedWhenNotDeclared(t *testing.T) {
	t.Setenv("WEFT_TEST_TOKEN", "secret")
	dbPath := t.TempDir() + "/weft.db"

	got := BuildPluginEnvironment(
		t.TempDir(),
		dbPath,
		`{}`,
		map[string]string{"WEFT_TEST_TOKEN": os.Getenv("WEFT_TEST_TOKEN")},
		[]string{"WEFT_TEST_TOKEN"},
		&Manifest{ConsumesCredentials: false},
	)

	if _, ok := got.Env["WEFT_TEST_TOKEN"]; ok {
		t.Fatalf("credential key present in Env: %v", got.Env)
	}
	if !containsString(got.BlockedEnv, "WEFT_TEST_TOKEN") {
		t.Fatalf("BlockedEnv = %v, want WEFT_TEST_TOKEN", got.BlockedEnv)
	}
}

func TestBuildPluginEnvironment_CredentialIncludedWhenDeclared(t *testing.T) {
	t.Setenv("WEFT_TEST_TOKEN", "secret")
	dbPath := t.TempDir() + "/weft.db"

	got := BuildPluginEnvironment(
		t.TempDir(),
		dbPath,
		`{}`,
		map[string]string{"WEFT_TEST_TOKEN": os.Getenv("WEFT_TEST_TOKEN")},
		[]string{"WEFT_TEST_TOKEN"},
		&Manifest{ConsumesCredentials: true},
	)

	if got.Env["WEFT_TEST_TOKEN"] != "secret" {
		t.Fatalf("Env[WEFT_TEST_TOKEN] = %q, want secret", got.Env["WEFT_TEST_TOKEN"])
	}
	if containsString(got.BlockedEnv, "WEFT_TEST_TOKEN") {
		t.Fatalf("BlockedEnv = %v, must not include WEFT_TEST_TOKEN", got.BlockedEnv)
	}
}

func TestBuildPluginEnvironment_NilManifest(t *testing.T) {
	t.Setenv("WEFT_TEST_TOKEN", "secret")
	dbPath := t.TempDir() + "/weft.db"

	got := BuildPluginEnvironment(
		t.TempDir(),
		dbPath,
		`{}`,
		map[string]string{"WEFT_TEST_TOKEN": os.Getenv("WEFT_TEST_TOKEN")},
		[]string{"WEFT_TEST_TOKEN"},
		nil,
	)

	if _, ok := got.Env["WEFT_TEST_TOKEN"]; ok {
		t.Fatalf("credential key present in Env: %v", got.Env)
	}
	if !containsString(got.BlockedEnv, "WEFT_TEST_TOKEN") {
		t.Fatalf("BlockedEnv = %v, want WEFT_TEST_TOKEN", got.BlockedEnv)
	}
}

func TestBuildPluginEnvironment_EmptyPluginConfig(t *testing.T) {
	dbPath := t.TempDir() + "/weft.db"

	got := BuildPluginEnvironment(t.TempDir(), dbPath, "", nil, nil, nil)

	value, ok := got.Env["WEFT_PLUGIN_CONFIG"]
	if !ok {
		t.Fatal("WEFT_PLUGIN_CONFIG missing from Env")
	}
	if value != "" {
		t.Fatalf("WEFT_PLUGIN_CONFIG = %q, want empty string", value)
	}
}

func TestBuildPluginEnvironment_WEFTDBReachesPlugin(t *testing.T) {
	dbPath := t.TempDir() + "/host.sqlite"

	got := BuildPluginEnvironment(t.TempDir(), dbPath, `{}`, nil, nil, nil)

	if got.Env["WEFT_DB"] != dbPath {
		t.Fatalf("WEFT_DB = %q, want %q", got.Env["WEFT_DB"], dbPath)
	}
}

func TestApplyToTransport_SetsEnvAndBlocks(t *testing.T) {
	fake := &fakeEnvSetter{
		set:   make(map[string]string),
		unset: make(map[string]bool),
	}
	env := PluginEnvironment{
		Env: map[string]string{
			"WEFT_PROJECT_ROOT":  "/repo",
			"WEFT_DB":            "/repo/.weft/weft.db",
			"WEFT_PLUGIN_CONFIG": "{}",
		},
		BlockedEnv: []string{"WEFT_TEST_TOKEN"},
	}

	env.ApplyToTransport(fake)

	for key, want := range env.Env {
		if fake.set[key] != want {
			t.Fatalf("SetEnv(%s) = %q, want %q", key, fake.set[key], want)
		}
	}
	if !fake.unset["WEFT_TEST_TOKEN"] {
		t.Fatalf("UnsetEnv was not called for WEFT_TEST_TOKEN: %v", fake.unset)
	}
}

func TestAppendUniqueStrings_NoDuplicates(t *testing.T) {
	out := appendUniqueStrings([]string{"WEFT_API_TOKEN"}, "WEFT_API_TOKEN", "WEFT_AUTH_TOKEN", "WEFT_AUTH_TOKEN")
	want := []string{"WEFT_API_TOKEN", "WEFT_AUTH_TOKEN"}
	if !reflect.DeepEqual(out, want) {
		t.Errorf("appendUniqueStrings = %v, want %v", out, want)
	}
}

type fakeEnvSetter struct {
	set   map[string]string
	unset map[string]bool
}

func (f *fakeEnvSetter) SetEnv(key, value string) {
	f.set[key] = value
}

func (f *fakeEnvSetter) UnsetEnv(key string) {
	f.unset[key] = true
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func TestBuildPluginEnvironment_NeutralKeys(t *testing.T) {
	got := BuildPluginEnvironment("", "", "", nil, nil, nil)
	if value, ok := got.Env["WEFT_WORKSPACE"]; !ok || value != "" {
		t.Fatalf("neutral contract: workspace = %q, present=%v", value, ok)
	}
	if len(got.Env) != len(NeutralEnvKeys) {
		t.Fatalf("got %d keys, want %d", len(got.Env), len(NeutralEnvKeys))
	}
}

func checkLoginEnvironment(t *testing.T, m *Manifest, user, login string) {
	t.Helper()
	got := BuildPluginEnvironment("", "", "", nil, CredentialEnvKeys(), m)
	for key, want := range map[string]string{"USER": user, "LOGNAME": login} {
		value, present := got.Env[key]
		blocked := containsString(got.BlockedEnv, key)
		if value != want || present != (want != "") || blocked == present {
			t.Errorf("%s=%q present=%v blocked=%v, want %q and block iff omitted", key, value, present, blocked, want)
		}
	}
}

func TestBuildPluginEnvironment_EnforceLoginName(t *testing.T) {
	t.Setenv(envModeVar, "enforce")
	want := []string{
		"HOME", "LANG", "LC_ALL", "LC_CTYPE", "PATH", "SYSTEMROOT",
		"TEMP", "TMP", "TMPDIR", "TZ", "USERPROFILE", "WEFT_ADHOC_AUTHORITY_ROOT",
		"WEFT_BUNDLED_PLUGIN_CACHE", "WEFT_GATE_SCRIPT_ROOT", "WEFT_HEARTBEAT_INTERVAL",
		"WEFT_HEARTBEAT_MAX_MISSES", "WEFT_LOG_FILE", "WEFT_LOG_LEVEL",
		"WEFT_NO_KEYCHAIN", "WEFT_REVIEW_MAX_BYTES", "WEFT_RUNTIME_DIR",
	}
	if !reflect.DeepEqual(PluginEnvAllowlist, want) {
		t.Errorf("ambient allowlist changed: %v", PluginEnvAllowlist)
	}
	for _, key := range []string{"USER", "LOGNAME"} {
		if PluginEnvAllowlistSet[key] || containsString(NeutralEnvKeys, key) {
			t.Errorf("%s admitted by default", key)
		}
	}
	t.Setenv("USER", "first")
	t.Setenv("LOGNAME", "second")
	checkLoginEnvironment(t, &Manifest{ConsumesLoginName: true}, "first", "second")
	checkLoginEnvironment(t, &Manifest{}, "", "")
	checkLoginEnvironment(t, nil, "", "")
	checkLoginEnvironment(t, &Manifest{ConsumesCredentials: true}, "", "")
	t.Setenv("LOGNAME", "")
	checkLoginEnvironment(t, &Manifest{ConsumesLoginName: true}, "first", "")
}

func TestBuildPluginEnvironment_OnlyLOGNAME(t *testing.T) {
	t.Setenv("USER", "")
	t.Setenv("LOGNAME", "second")
	checkLoginEnvironment(t, &Manifest{ConsumesLoginName: true}, "", "second")
	if err := os.Unsetenv("USER"); err != nil {
		t.Fatal(err)
	}
	checkLoginEnvironment(t, &Manifest{ConsumesLoginName: true}, "", "second")
}

func TestBuildPluginEnvironment_NoLoginName(t *testing.T) {
	t.Setenv("USER", "")
	t.Setenv("LOGNAME", "")
	checkLoginEnvironment(t, &Manifest{ConsumesLoginName: true}, "", "")
	for _, k := range []string{"USER", "LOGNAME"} {
		if err := os.Unsetenv(k); err != nil {
			t.Fatal(err)
		}
	}
	checkLoginEnvironment(t, &Manifest{ConsumesLoginName: true}, "", "")
}

func TestNormalizeLoginEnvironment_ReservedKeys(t *testing.T) {
	t.Setenv(envModeVar, "enforce")
	t.Setenv("USER", "first")
	t.Setenv("LOGNAME", "second")
	for _, declared := range []bool{false, true} {
		env := map[string]string{"User": "caller", "Logname": "caller", "USER": "caller"}
		blocks := []string{"User", "USER", "USER", "OTHER"}
		dp := DiscoveredPlugin{Manifest: &Manifest{ConsumesLoginName: declared}, Env: env, BlockedEnv: blocks}
		normalizeLoginEnvironment(&dp)
		if env["USER"] != "caller" || blocks[0] != "User" {
			t.Fatal("mutated caller environment")
		}
		for _, alias := range []string{"User", "Logname"} {
			if _, ok := dp.Env[alias]; ok != (canonicalEnvKey(alias) == alias) {
				t.Errorf("wrong handling of %s on this platform", alias)
			}
		}
		count := 0
		for _, key := range dp.BlockedEnv {
			if canonicalEnvKey(key) == "USER" {
				count++
			}
		}
		if _, ok := dp.Env["USER"]; ok || count != 1 || !containsString(dp.BlockedEnv, "OTHER") {
			t.Errorf("explicit block lost or duplicated: %+v", dp.BlockedEnv)
		}
	}
}
