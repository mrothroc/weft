package landqueue

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"wefthq.dev/weft/core/jsonstrict"
	wire "wefthq.dev/weft/core/plugin/daemonproto"
)

const ManifestLimit = 1 << 20

type Manifest struct {
	Version              int               `json:"version"`
	Scope                wire.GitLandScope `json:"scope"`
	GitProvider          string            `json:"git_provider"`
	VerificationProvider string            `json:"verification_provider"`
	Items                []Item            `json:"items"`
}

type Item struct {
	Key        string             `json:"key"`
	Source     wire.GitLandSource `json:"source"`
	Manual     *ManualReference   `json:"manual,omitempty"`
	Run        *RunReference      `json:"run,omitempty"`
	ReviewRef  string             `json:"review_ref"`
	OwnerInput json.RawMessage    `json:"owner_input,omitempty"`
}

type ManualReference struct {
	Engine     string `json:"engine"`
	SessionRef string `json:"session_ref"`
}

type RunReference struct {
	ID      string `json:"run_id"`
	Attempt int    `json:"attempt"`
}

func DecodeManifest(raw []byte, root string) (Manifest, error) {
	var m Manifest
	if err := jsonstrict.Decode(raw, &m, jsonstrict.WithMaxBytes(ManifestLimit)); err != nil {
		return m, err
	}
	return m, m.validate(root)
}

func (m Manifest) validate(root string) error {
	if m.Version != 1 || m.Scope.Project != root || m.Items == nil || len(m.Items) > 128 ||
		!textID(m.GitProvider) || !textID(m.VerificationProvider) {
		return errors.New("expected a version-one queue for the explicit project and providers")
	}
	raw, err := json.Marshal(wire.GitLandReadTargetRequest{Scope: m.Scope})
	if err != nil {
		return err
	}
	if _, err = wire.DecodeGitLandReadTargetRequest(raw); err != nil {
		return err
	}
	keys := make(map[string]bool, len(m.Items))
	for _, item := range m.Items {
		if !textID(item.Key) || keys[item.Key] || !textID(item.ReviewRef) ||
			(item.Manual == nil) == (item.Run == nil) || len(item.OwnerInput) > 8192 {
			return fmt.Errorf("invalid or duplicate queue item %q", item.Key)
		}
		keys[item.Key] = true
		if item.Manual != nil && (!textID(item.Manual.Engine) || !textID(item.Manual.SessionRef)) ||
			item.Run != nil && (!textID(item.Run.ID) || item.Run.Attempt < 1) {
			return fmt.Errorf("invalid delivery reference for %q", item.Key)
		}
		if item.Run == nil || item.Source != (wire.GitLandSource{}) {
			if err := validateSource(m.Scope, item.Source); err != nil {
				return fmt.Errorf("invalid source for %q: %w", item.Key, err)
			}
		}
	}
	return nil
}

func textID(s string) bool {
	return len(s) > 0 && len(s) <= 256 && strings.TrimSpace(s) == s && !strings.ContainsAny(s, "\r\n\x00")
}

func validateSource(scope wire.GitLandScope, source wire.GitLandSource) error {
	raw, err := json.Marshal(wire.GitLandPrepareRequest{Scope: scope, Source: source, OperationID: "validate", ExpectedTargetOID: strings.Repeat("0", 40)})
	if err != nil {
		return err
	}
	_, err = wire.DecodeGitLandPrepareRequest(raw)
	return err
}

func NewID() (string, error) {
	var data [16]byte
	if _, err := rand.Read(data[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(data[:]), nil
}

func validID(id string) bool {
	b, err := hex.DecodeString(id)
	return err == nil && len(b) == 16 && strings.ToLower(id) == id
}
