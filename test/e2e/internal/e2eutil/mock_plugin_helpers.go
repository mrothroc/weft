package e2eutil

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
)

func InstallMockExampleCloudPlugin(t *testing.T, dir string) {
	t.Helper()

	pluginDir := filepath.Join(dir, ".weft", "plugins", "example-cloud")
	if err := os.MkdirAll(pluginDir, 0o755); err != nil {
		t.Fatalf("mkdir mock example-cloud plugin dir: %v", err)
	}

	type mockAuthSession struct {
		Authenticated bool
		IDToken       string
		RefreshToken  string
		ExpiresAt     time.Time
		Email         string
		TenantID      string
	}

	var (
		authMu   sync.Mutex
		authSess mockAuthSession
	)

	sessionFromToken := func(token string) mockAuthSession {
		session := mockAuthSession{
			Authenticated: true,
			IDToken:       token,
			ExpiresAt:     time.Now().Add(time.Hour),
			Email:         "mock@example.com",
			TenantID:      "mock-tenant",
		}
		parts := strings.Split(token, ".")
		if len(parts) < 2 {
			return session
		}
		payload, err := base64.RawURLEncoding.DecodeString(parts[1])
		if err != nil {
			return session
		}
		var claims struct {
			Email string `json:"email"`
		}
		if err := json.Unmarshal(payload, &claims); err != nil {
			return session
		}
		if claims.Email != "" {
			session.Email = claims.Email
		}
		return session
	}

	writeSession := func(w http.ResponseWriter, session mockAuthSession) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"id_token":      session.IDToken,
			"refresh_token": session.RefreshToken,
			// timefmt-format-allow: mock BFF expires_at wire encoding, decoded into time.Time by the client, never lexically compared
			"expires_at": session.ExpiresAt.Format(time.RFC3339Nano),
			"user_id":    "mock-user",
			"email":      session.Email,
			"tenant_id":  session.TenantID,
			"tenant_memberships": map[string][]string{
				session.TenantID: {"owner"},
			},
		})
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/tools/handle":
			var req struct {
				Tool      string         `json:"tool"`
				Arguments map[string]any `json:"arguments"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, "invalid: malformed tool request", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			switch req.Tool {
			case "code":
				codeFiles, _ := req.Arguments["code_files"].(string)
				if strings.TrimSpace(codeFiles) == "" {
					http.Error(w, "invalid: code_files is required", http.StatusBadRequest)
					return
				}
				if strings.Contains(codeFiles, "nonexistent") {
					http.Error(w, "not found: code file does not exist", http.StatusBadRequest)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"status":   "approved",
					"findings": []any{},
				})
			case "knowledge":
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
			default:
				http.Error(w, "not found: tool "+req.Tool, http.StatusNotFound)
			}
		case "/auth/login", "/auth/login_with_token":
			var req struct {
				Token string `json:"token"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.Token == "" {
				req.Token = "mock-token"
			}
			session := sessionFromToken(req.Token)
			authMu.Lock()
			authSess = session
			authMu.Unlock()
			writeSession(w, session)
		case "/auth/login_interactive":
			session := sessionFromToken("mock-browser-token")
			session.RefreshToken = "mock-refresh-token"
			authMu.Lock()
			authSess = session
			authMu.Unlock()
			writeSession(w, session)
		case "/auth/status":
			authMu.Lock()
			session := authSess
			authMu.Unlock()
			if !session.Authenticated {
				if authz := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "); authz != "" {
					session = sessionFromToken(authz)
				}
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"authenticated": session.Authenticated,
				"email":         session.Email,
				"tenant_id":     session.TenantID,
				// timefmt-format-allow: mock BFF expires_at wire encoding, decoded into time.Time by the client, never lexically compared
				"expires_at":        session.ExpiresAt.Format(time.RFC3339Nano),
				"has_refresh_token": session.RefreshToken != "",
			})
		case "/auth/refresh", "/auth/refresh_token":
			authMu.Lock()
			session := authSess
			authMu.Unlock()
			if !session.Authenticated {
				if authz := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "); authz != "" {
					session = sessionFromToken(authz)
				}
			}
			if !session.Authenticated {
				http.Error(w, "not authenticated", http.StatusUnauthorized)
				return
			}
			session.ExpiresAt = time.Now().Add(time.Hour)
			authMu.Lock()
			authSess = session
			authMu.Unlock()
			writeSession(w, session)
		case "/auth/logout":
			authMu.Lock()
			authSess = mockAuthSession{}
			authMu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)

	manifest := `{
  "name": "example-cloud",
  "version": "0.1.0",
  "description": "Mock cloud plugin for e2e capability activation",
  "author": "wefthq",
  "license": "proprietary",
  "transport": "http",
  "entry_point": "$ENDPOINT",
  "bundle": {
    "tools": [
      {
        "name": "code",
        "description": "Mock cloud code review",
        "component": "tools",
        "activate_when": {"mode": ["local", "cloud"]},
        "schema": {
          "type": "object",
          "required": ["action"],
          "properties": {
            "action": {"type": "string", "enum": ["review", "status"]},
            "code_files": {"type": "string"},
            "guidance": {"type": "string"},
            "session_id": {"type": "string"}
          }
        }
      },
      {
        "name": "knowledge",
        "description": "Mock cloud knowledge graph",
        "component": "tools",
        "activate_when": {"mode": ["cloud"]},
        "schema": {
          "type": "object",
          "required": ["action"],
          "properties": {
            "action": {"type": "string", "enum": ["decide", "search", "relate", "context", "history"]}
          }
        }
      }
    ]
  },
  "components": {
    "gates": {
      "enabled": true,
      "activate_when": {
        "mode": ["local", "cloud"]
      },
      "capabilities": [
        {
          "name": "review:code",
          "category": "review",
          "trust": "cloud",
          "label": "Code sent to cloud review service"
        }
      ],
      "config": {
        "types": ["code-review", "design-review", "plan-review"]
      }
    },
    "storage": {
      "enabled": true,
      "activate_when": {
        "mode": "cloud"
      },
      "capabilities": [
        {
          "name": "storage:cloud",
          "category": "storage",
          "trust": "cloud",
          "label": "Data stored in BigQuery"
        }
      ],
      "config": {
        "backend": "bff-bigquery"
      }
    },
    "resources": {
      "enabled": true,
      "activate_when": {
        "mode": "cloud"
      },
      "capabilities": [
        {
          "name": "knowledge:cloud",
          "category": "storage",
          "trust": "cloud",
          "label": "Knowledge graph stored in cloud"
        }
      ],
      "config": {
        "types": ["knowledge-graph"]
      }
    },
    "patterns": {
      "enabled": true,
      "activate_when": {
        "mode": "*"
      },
      "config": {
        "processes": ["software-engineering"]
      }
    },
    "quest": {
      "enabled": true,
      "activate_when": {
        "mode": ["local", "cloud"]
      }
    },
    "auth": {
      "enabled": true,
      "activate_when": {
        "mode": ["local", "cloud"]
      }
    },
    "config": {
      "enabled": true,
      "activate_when": {
        "mode": ["local", "cloud"]
      }
    },
    "daemon": {
      "enabled": true,
      "activate_when": {
        "mode": ["local", "cloud"]
      }
    },
    "sync": {
      "enabled": true,
      "activate_when": {
        "mode": ["local", "cloud"]
      },
      "capabilities": [
        {
          "name": "sync:push",
          "category": "processing",
          "trust": "cloud",
          "label": "Data pushed to cloud storage"
        },
        {
          "name": "sync:pull",
          "category": "processing",
          "trust": "cloud",
          "label": "Data pulled from cloud storage"
        },
        {
          "name": "sync:status",
          "category": "processing",
          "trust": "cloud",
          "label": "Sync status checked with cloud"
        }
      ]
    }
  }
}
`
	manifest = strings.ReplaceAll(manifest, "$ENDPOINT", server.URL)
	if err := os.WriteFile(filepath.Join(pluginDir, "plugin.json"), []byte(manifest), 0o644); err != nil {
		t.Fatalf("write mock example-cloud plugin.json: %v", err)
	}

	stub := "#!/bin/sh\nif [ \"$1\" = \"--version\" ]; then\n  echo mock-example-cloud 0.1.0\n  exit 0\nfi\nwhile true; do sleep 3600; done\n"
	if err := execproc.WriteExecutable(filepath.Join(pluginDir, "example-cloud"), []byte(stub), 0o755); err != nil {
		t.Fatalf("write mock example-cloud stub binary: %v", err)
	}
}
