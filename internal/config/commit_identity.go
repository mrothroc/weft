package config

import (
	"encoding/json"
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"
)

const CommitIdentityKey = "managed.commit_identity"

// CommitIdentity keeps the author and committer components together across
// configuration tiers. Its wire representation is one "Name <email>" string.
type CommitIdentity struct {
	name, email string
}

func DefaultCommitIdentity() CommitIdentity {
	return CommitIdentity{name: "Weft Engine", email: "engine@weft.invalid"}
}

func (id CommitIdentity) Name() string   { return id.name }
func (id CommitIdentity) Email() string  { return id.email }
func (id CommitIdentity) String() string { return id.name + " <" + id.email + ">" }

var errCommitIdentity = errors.New("invalid managed.commit_identity: supply Name <email> or unset the setting")

func ParseCommitIdentity(raw string) (CommitIdentity, error) {
	name, tail, ok := strings.Cut(raw, " <")
	email, closed := strings.CutSuffix(tail, ">")
	local, domain, at := strings.Cut(email, "@")
	// Reject boundary characters that Git would silently trim from an ident.
	const trim = " .,:\"\\';"
	if !ok || !closed || !at || local == "" || domain == "" || strings.Contains(domain, "@") ||
		!utf8.ValidString(raw) || strings.IndexFunc(raw, unicode.IsControl) >= 0 ||
		name == "" || strings.TrimSpace(name) != name || strings.Trim(name, trim) != name ||
		strings.Trim(email, trim) != email || strings.IndexFunc(email, unicode.IsSpace) >= 0 ||
		strings.ContainsAny(name, "<>") || strings.ContainsAny(email, "<>") {
		return CommitIdentity{}, errCommitIdentity
	}
	return CommitIdentity{name: name, email: email}, nil
}

func (id CommitIdentity) MarshalJSON() ([]byte, error) {
	return json.Marshal(id.String())
}

func (id *CommitIdentity) UnmarshalJSON(data []byte) error {
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return errCommitIdentity
	}
	parsed, err := ParseCommitIdentity(raw)
	if err != nil {
		return err
	}
	*id = parsed
	return nil
}
