package docs

import (
	"crypto/sha256"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
)

// Provenance describes the selected bytes, never a separately re-read source.
type Provenance struct {
	Topic             string            `json:"topic"`
	Owner             string            `json:"owner"`
	Source            string            `json:"source"`
	SourceRank        *int              `json:"source_rank"`
	ResolvedPath      string            `json:"resolved_path,omitempty"`
	ReadMode          string            `json:"read_mode"`
	FallbackReason    string            `json:"fallback_reason,omitempty"`
	SourceSHA256      string            `json:"source_sha256"`
	RenderedSHA256    string            `json:"rendered_sha256,omitempty"`
	RevisionStatus    string            `json:"revision_status"`
	RevisionReason    string            `json:"revision_reason"`
	BundledComparison string            `json:"bundled_comparison,omitempty"`
	BundledReference  *BundledReference `json:"bundled_reference,omitempty"`
	ComparisonReason  string            `json:"comparison_reason,omitempty"`
}

// BundledReference identifies immutable host-packaged bytes.
type BundledReference struct {
	Owner        string `json:"owner"`
	ResolvedPath string `json:"resolved_path"`
	SourceSHA256 string `json:"source_sha256"`
}

// ResolvedTopic retains the selected body and its provenance together.
type ResolvedTopic struct {
	Content    string     `json:"content"`
	Provenance Provenance `json:"provenance"`
}

// Digest hashes canonical source or rendered bytes without normalization.
func Digest(body string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(body))) }

func resolved(topic, body, owner string, source SourceInfo, mode, reason string) ResolvedTopic {
	if owner == "" {
		owner = "unowned"
	}
	p := Provenance{Topic: topic, Owner: owner, Source: source.Tier, ResolvedPath: source.ResolvedPath, ReadMode: mode, FallbackReason: reason, SourceSHA256: Digest(body), RevisionStatus: "unknown", RevisionReason: "No revision attestation binds this documentation body to a source revision."}
	if source.Rank > 0 {
		rank := source.Rank
		p.SourceRank = &rank
	}
	return ResolvedTopic{Content: body, Provenance: p}
}

// Resolve selects one ranked provider. A missing source without a registered
// snapshot fails closed; a packaging failure must not silently change owners.
func Resolve(topic, overrideDir string, disabled map[string]struct{}) (ResolvedTopic, bool) {
	if r, ok := resolveCore(topic, overrideDir); ok {
		return r, true
	}
	return resolveCandidates(topic, rankedCandidates(disabled))
}

func resolveCore(topic, overrideDir string) (ResolvedTopic, bool) {
	if overrideDir != "" {
		path := filepath.Join(overrideDir, topic+".md")
		if body, err := os.ReadFile(path); err == nil {
			absolute, err := filepath.Abs(path)
			if err == nil {
				path = absolute
			}
			return resolved(topic, string(body), "override", SourceInfo{Tier: "override", ResolvedPath: path}, "live", ""), true
		}
	}
	if body, err := content.ReadFile(topic + ".md"); err == nil {
		return resolved(topic, string(body), "core", SourceInfo{Tier: "core", ResolvedPath: "embed://core/" + topic + ".md"}, "embedded", ""), true
	}
	return ResolvedTopic{}, false
}

func resolveCandidates(topic string, candidates []contentTopicEntry) (ResolvedTopic, bool) {
	owner, name, qualified := strings.Cut(topic, ":")
	for _, e := range candidates {
		matches := e.topic.Name == topic || (qualified && e.owner == owner && e.topic.Name == name)
		if !matches {
			continue
		}
		mode := "snapshot"
		reason := ""
		body := e.content
		if e.readFile != nil && e.path != "" {
			data, err := e.readFile(e.path)
			if err == nil {
				body = string(data)
				mode = "live"
				if e.source.Tier == "embedded" {
					mode = "embedded"
				}
			} else if e.hasSnapshot {
				reason = err.Error()
			} else {
				slog.Error("documentation source unavailable", "topic", topic, "owner", e.owner, "tier", e.source.Tier, "path", e.path, "error", err)
				return ResolvedTopic{}, false
			}
		} else if !e.hasSnapshot {
			slog.Error("documentation source unavailable", "topic", topic, "owner", e.owner, "tier", e.source.Tier, "path", e.path, "error", "no source reader or snapshot")
			return ResolvedTopic{}, false
		}
		return resolved(topic, body, e.owner, e.source, mode, reason), true
	}
	return ResolvedTopic{}, false
}

// ResolveForSurface renders and hashes exactly the bytes selected by Resolve.
func ResolveForSurface(topic, overrideDir string, disabled map[string]struct{}, surface Surface) (ResolvedTopic, bool, error) {
	r, ok := Resolve(topic, overrideDir, disabled)
	if !ok {
		return r, false, nil
	}
	body, err := Render(topic, r.Content, surface)
	if err != nil {
		return ResolvedTopic{}, true, err
	}
	r.Content = body
	r.Provenance.RenderedSHA256 = Digest(body)
	return r, true, nil
}
