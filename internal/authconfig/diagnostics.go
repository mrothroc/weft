package authconfig

import (
	"os"
	"path/filepath"

	"wefthq.dev/weft/internal/config"
)

type Diagnostics struct {
	ProjectRoot            string            `json:"project_root,omitempty"`
	ActiveConfigPath       string            `json:"active_config_path,omitempty"`
	ActiveConfigScope      string            `json:"active_config_scope,omitempty"`
	Mode                   string            `json:"mode,omitempty"`
	UserConfig             PathState         `json:"user_config"`
	ProjectConfig          PathState         `json:"project_config,omitempty"`
	ResolvedAuthTokenPath  string            `json:"resolved_auth_token_path,omitempty"`
	AuthTokenPathState     *PathState        `json:"auth_token_path_state,omitempty"`
	Environment            map[string]bool   `json:"environment"`
	ConfiguredTokenSources map[string]string `json:"configured_token_sources,omitempty"`
	SuggestedRepairs       []string          `json:"suggested_repairs,omitempty"`
	// Provenance, when non-empty, carries the work-session provenance
	// view (one row per active session). Field names mirror
	// internal/provenance.ProvenanceStatus exactly; the duplication is
	// deliberate so internal/authconfig stays a leaf and the AuthTool's
	// authDiagnosticsWith helper translates between the two shapes at one
	// well-known seam.
	Provenance []ProvenanceRecord `json:"provenance,omitempty"`
}

// ProvenanceRecord mirrors internal/provenance.ProvenanceStatus field-for-field.
// Lives here (instead of imported) so internal/authconfig stays a leaf —
// see Diagnostics.Provenance godoc for the duplication rationale.
type ProvenanceRecord struct {
	ActiveSessionID    string `json:"active_session_id,omitempty"`
	TaskID             string `json:"task_id,omitempty"`
	ReleaseID          string `json:"release_id,omitempty"`
	AgentID            string `json:"agent_id,omitempty"`
	BaselineSHA        string `json:"baseline_sha,omitempty"`
	StartedAt          string `json:"started_at,omitempty"`
	PrimerStatus       string `json:"primer_status"`
	PrimerStatusDetail string `json:"primer_status_detail,omitempty"`
	PolicyOwner        string `json:"policy_owner,omitempty"`
	NextAction         string `json:"next_action,omitempty"`
}

// WithProvenance returns a copy of the Diagnostics with the supplied
// records attached. Returns a NEW Diagnostics (immutability) so callers
// can safely retain the pre-overlay value. Passing an empty slice is a
// no-op (Provenance stays nil so the omitempty JSON tag drops the field).
func (d Diagnostics) WithProvenance(records []ProvenanceRecord) Diagnostics {
	if len(records) == 0 {
		return d
	}
	cp := d
	cp.Provenance = make([]ProvenanceRecord, len(records))
	copy(cp.Provenance, records)
	return cp
}

type PathState struct {
	Path           string `json:"path,omitempty"`
	Exists         bool   `json:"exists"`
	Readable       bool   `json:"readable"`
	Writable       bool   `json:"writable"`
	ParentWritable bool   `json:"parent_writable,omitempty"`
	// AccessCheck records how Readable, Writable, and ParentWritable were
	// determined for this path. On unix-like systems "syscall" means the values
	// come from access(2), reflecting the current uid/gid and filesystem ACLs.
	// On Windows "existence-only" means ACLs were not consulted; the values
	// reflect only os.Stat success and must not be read as verified permissions.
	AccessCheck string `json:"access_check,omitempty"`
	Error       string `json:"error,omitempty"`
}

func BuildDiagnostics(projectRoot string, resolved *config.ResolvedConfig) Diagnostics {
	userPath := userConfigPath()
	projectPath := projectConfigPath(projectRoot)
	userValues := readPluginConfigStringValues(userPath)
	projectValues := readPluginConfigStringValues(projectPath)

	mode := ""
	activeConfigPath := ""
	activeScope := ""
	if resolved != nil {
		mode = resolved.Mode
		activeConfigPath = resolved.ConfigPath
		activeScope = string(resolved.Scope)
	}

	_, taskTokenPresent := os.LookupEnv("WEFT_TASK_TOKEN")
	env := map[string]bool{
		"WEFT_TASK_TOKEN":      taskTokenPresent,
		"WEFT_API_URL":         os.Getenv("WEFT_API_URL") != "",
		"WEFT_AUTH_TOKEN_PATH": os.Getenv("WEFT_AUTH_TOKEN_PATH") != "",
		"WEFT_API_TOKEN":       os.Getenv("WEFT_API_TOKEN") != "",
		"WEFT_AUTH_TOKEN":      os.Getenv("WEFT_AUTH_TOKEN") != "",
		"WEFT_TENANT_ID":       os.Getenv("WEFT_TENANT_ID") != "",
	}

	tokenSources := map[string]string{}
	if v := userValues["auth.token_path"]; v != "" {
		tokenSources["user_config"] = v
	}
	if v := projectValues["auth.token_path"]; v != "" {
		tokenSources["project_config"] = v
	}
	if v := os.Getenv("WEFT_AUTH_TOKEN_PATH"); v != "" {
		tokenSources["environment"] = v
	}

	tokenPath := firstConfiguredTokenPath(tokenSources)
	var tokenState *PathState
	if tokenPath != "" && !taskTokenPresent {
		state := inspectPath(tokenPath)
		tokenState = &state
	}

	diag := Diagnostics{
		ProjectRoot:            projectRoot,
		ActiveConfigPath:       activeConfigPath,
		ActiveConfigScope:      activeScope,
		Mode:                   mode,
		UserConfig:             inspectPath(userPath),
		ProjectConfig:          inspectPath(projectPath),
		ResolvedAuthTokenPath:  tokenPath,
		AuthTokenPathState:     tokenState,
		Environment:            env,
		ConfiguredTokenSources: tokenSources,
	}
	if !taskTokenPresent {
		diag.SuggestedRepairs = authDiagnosticRepairs(diag)
	}
	return diag
}

func firstConfiguredTokenPath(sources map[string]string) string {
	if v := sources["environment"]; v != "" {
		return v
	}
	if v := sources["project_config"]; v != "" {
		return v
	}
	if v := sources["user_config"]; v != "" {
		return v
	}
	return ""
}

func inspectPath(path string) PathState {
	if path == "" {
		return PathState{}
	}
	path = filepath.Clean(path)
	state := PathState{Path: path, AccessCheck: accessCheckMethod}
	info, err := statAuthFile(path)
	if err != nil {
		state.Error = err.Error()
		parent := filepath.Dir(path)
		state.ParentWritable = access(parent, 2)
		return state
	}
	state.Exists = true
	state.Readable = access(path, 4)
	if info.IsDir() {
		state.Writable = access(path, 2)
	} else {
		state.Writable = access(path, 2)
		state.ParentWritable = access(filepath.Dir(path), 2)
	}
	return state
}

func authDiagnosticRepairs(diag Diagnostics) []string {
	var repairs []string
	if diag.ResolvedAuthTokenPath == "" {
		repairs = append(repairs, "Set auth.token_path in the active auth plugin config or WEFT_AUTH_TOKEN_PATH so CLI and MCP can intentionally share a session store.")
	}
	if diag.AuthTokenPathState != nil {
		if !diag.AuthTokenPathState.Exists && !diag.AuthTokenPathState.ParentWritable {
			repairs = append(repairs, "Create the token path parent directory or fix write permissions so login can persist the session.")
		}
		if diag.AuthTokenPathState.Exists && !diag.AuthTokenPathState.Readable {
			repairs = append(repairs, "Fix read permissions on the configured token path so the CLI can read the session.")
		}
		if diag.AuthTokenPathState.Exists && !diag.AuthTokenPathState.Writable {
			repairs = append(repairs, "Fix write permissions on the configured token path so refresh/login can update the session.")
		}
	}
	if diag.ProjectRoot != "" && diag.ProjectConfig.Exists && diag.UserConfig.Exists {
		repairs = append(repairs, "If CLI and MCP disagree, compare project and user auth.token_path values; project config overrides user config.")
	}
	if diag.Environment["WEFT_AUTH_TOKEN_PATH"] {
		repairs = append(repairs, "WEFT_AUTH_TOKEN_PATH overrides config files; ensure both CLI and MCP processes inherit the same value.")
	}
	return repairs
}
