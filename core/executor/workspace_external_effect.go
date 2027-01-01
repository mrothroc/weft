package executor

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/gitcompat"
)

const effectAdvertisementLimit = 8 << 20
const effectAggregateLimit = 32 << 20
const effectDestinationLimit = 32

var errEffectAdvertisementInvalid = errors.New("invalid reference advertisement")

type effectBuffer struct {
	buffer   bytes.Buffer
	overflow bool
	limit    int
}

// Do not embed bytes.Buffer: its promoted ReadFrom would bypass Write via io.Copy.
func (b *effectBuffer) Len() int       { return b.buffer.Len() }
func (b *effectBuffer) String() string { return b.buffer.String() }

func (b *effectBuffer) Write(p []byte) (int, error) {
	n := len(p)
	space := b.limit - b.Len()
	if len(p) > space {
		p = p[:space]
		b.overflow = true
	}
	_, _ = b.buffer.Write(p)
	return n, nil
}
func effectDigest(v any) string {
	data, _ := json.Marshal(v)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
func effectGitCommand(ctx context.Context, git, root string, env []string, args ...string) (*exec.Cmd, *effectBuffer, *execproc.Capture) {
	cmd := exec.CommandContext(ctx, git, args...)
	cmd.Dir = root
	cmd.WaitDelay = time.Second
	cmd.Env = env
	out := &effectBuffer{limit: effectAdvertisementLimit}
	cmd.Stdout = out
	stderr := execproc.NewCapture(64<<10, nil)
	cmd.Stderr = stderr
	return cmd, out, stderr
}

func effectGit(ctx context.Context, git, root string, env []string, args ...string) (string, error) {
	return effectGitInput(ctx, git, root, env, nil, args...)
}

func effectGitInput(ctx context.Context, git, root string, env []string, input io.Reader, args ...string) (string, error) {
	cmd, out, stderr := effectGitCommand(ctx, git, root, env, args...)
	cmd.Stdin = input
	if err := cmd.Run(); err != nil {
		return "", effectCommandFailure(ctx, cmd, stderr, err, false)
	}
	if out.overflow {
		return "", effectCommandFailure(ctx, cmd, stderr, nil, true)
	}
	return out.String(), nil
}

func effectConfigCommand(ctx context.Context, git, root string) (*exec.Cmd, *effectBuffer, *execproc.Capture) {
	pattern := `^(remote\.|url\.|credential\.|http\.)`
	if ctx.Value(privateObservationKey{}) != nil {
		pattern += `|^(include\.|includeif\.|core\.sshcommand$)`
	}
	cmd := exec.CommandContext(ctx, git, "config", "--null", "--get-regexp", pattern)
	cmd.Dir = root
	stderr := execproc.NewCapture(64<<10, nil)
	cmd.Stderr = stderr
	out := &effectBuffer{limit: effectAdvertisementLimit}
	cmd.Stdout = out
	return cmd, out, stderr
}

// Configuration is resolved by Git itself. It is never returned in diagnostics.
func effectDestinations(ctx context.Context, git, root string) (string, []string, error) {
	return effectDestinationsWithLocators(ctx, git, root, nil)
}

type privateObservationKey struct{}

func observationEnv(ctx context.Context) []string {
	if ctx.Value(privateObservationKey{}) != nil {
		return privateEnv()
	}
	return os.Environ()
}

func effectDestinationsWithLocators(ctx context.Context, git, root string, locators map[string]string) (string, []string, error) {
	names, err := effectGit(ctx, git, root, observationEnv(ctx), "remote")
	if err != nil {
		return "", nil, err
	}
	var fingerprint []string
	var destinations []string
	// Includes and URL rewriting can change without changing a remote nickname.
	cmd, out, stderr := effectConfigCommand(ctx, git, root)
	cmd.Env = observationEnv(ctx)
	err = cmd.Run()
	var exit *exec.ExitError
	if err != nil && (!errors.As(err, &exit) || exit.ExitCode() != 1) {
		return "", nil, effectDiagnosticMessage(effectCommandFailure(ctx, cmd, stderr, err, false), "git destination configuration unavailable")
	}
	if out.overflow {
		return "", nil, effectDiagnosticMessage(effectCommandFailure(ctx, cmd, stderr, nil, true), "git configuration exceeded byte limit")
	}
	fingerprint = append(fingerprint, out.String())
	remoteNames := strings.Fields(names)
	sort.Strings(remoteNames)
	private := ctx.Value(privateObservationKey{}) != nil
	store := filepath.Join(filepath.Dir(root), "private.git")
	if private && (out.String() != "remote.origin.url\n"+store+"\x00" || len(remoteNames) != 1 || remoteNames[0] != "origin") {
		return "", nil, errors.New("unexpected private remote")
	}
	for ordinal, name := range remoteNames {
		if strings.HasPrefix(name, "-") {
			return "", nil, errors.New("unsafe destination name")
		}
		for _, push := range []bool{false, true} {
			args := []string{"remote", "get-url", "--all"}
			if push {
				args = append(args, "--push")
			}
			args = append(args, name)
			resolved, err := effectGit(ctx, git, root, observationEnv(ctx), args...)
			if err != nil {
				return "", nil, err
			}
			if private && resolved != store+"\n" {
				return "", nil, errors.New("private destination changed")
			}
			fingerprint = append(fingerprint, name, resolved)
			for index, destination := range strings.Split(strings.TrimSuffix(resolved, "\n"), "\n") {
				destination, err = normalizeEffectDestination(root, destination)
				if err != nil {
					return "", nil, err
				}
				destinations = append(destinations, destination)
				if locators != nil && locators[destination] == "" {
					locators[destination] = effectRemoteLocator(name, ordinal+1, index+1, push)
				}
			}
		}
	}
	sort.Strings(destinations)
	unique := destinations[:0]
	for _, d := range destinations {
		if len(unique) == 0 || unique[len(unique)-1] != d {
			unique = append(unique, d)
		}
	}
	if len(unique) > effectDestinationLimit {
		return "", nil, errors.New("too many configured destinations")
	}
	return effectDigest(fingerprint), unique, nil
}
func normalizeEffectDestination(root, d string) (string, error) {
	if d == "" || strings.HasPrefix(d, "-") || strings.ContainsAny(d, "\n\r\x00\t") || strings.Contains(d, "::") {
		return "", errors.New("unsupported destination spelling")
	}
	if strings.Contains(d, "://") {
		u, err := url.Parse(d)
		if err != nil {
			return "", errors.New("invalid destination")
		}
		if u.Scheme != "https" && u.Scheme != "ssh" && u.Scheme != "file" {
			return "", errors.New("unsupported destination transport")
		}
		if u.Scheme == "file" && u.Host != "" && u.Host != "localhost" {
			return "", errors.New("nonlocal file destination")
		}
		return d, nil
	}
	if strings.Contains(d, ":") && !filepath.IsAbs(d) {
		return d, nil
	} // conventional scp-style SSH
	if !filepath.IsAbs(d) {
		d = filepath.Join(root, d)
	}
	return filepath.Clean(d), nil
}

type effectSnapshot struct {
	git, reader, configuration string
	destinations               []string
	refs                       map[string]map[string]string
	env                        []string
	remoteEnv                  []string
	locators                   map[string]string
}

func newEffectSnapshot(ctx context.Context, root string, options ExternalEffectCheckOptions) (*effectSnapshot, error) {
	ctx, cancel := context.WithTimeout(ctx, options.Timeout)
	defer cancel()
	git, err := exec.LookPath("git")
	if err != nil {
		return nil, effectReadFailure(ctx, "git_executable", errors.New("git executable unavailable"))
	}
	git, err = filepath.Abs(git)
	if err != nil {
		return nil, effectReadFailure(ctx, "git_executable", err)
	}
	if err := gitcompat.Check(ctx, git, root, observationEnv(ctx)); err != nil {
		return nil, effectReadFailure(ctx, "compatibility_probe", effectProbeFailure(err))
	}
	locators := make(map[string]string)
	configuration, destinations, err := effectDestinationsWithLocators(ctx, git, root, locators)
	if err != nil {
		return nil, effectReadFailure(ctx, "destination_configuration", err)
	}
	reader, err := os.MkdirTemp("", "weft-ref-observation-")
	if err != nil {
		return nil, effectReadFailure(ctx, "observation_workspace", err)
	}
	s := &effectSnapshot{git: git, reader: reader, configuration: configuration, destinations: destinations, locators: locators}
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GIT_") && !strings.HasPrefix(kv, "SSH_ASKPASS=") {
			s.env = append(s.env, kv)
		}
	}
	s.env = append(s.env, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_SYSTEM="+os.DevNull, "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=/usr/bin/false", "SSH_ASKPASS=/usr/bin/false", "GIT_ALLOW_PROTOCOL=file:https:ssh", "GIT_SSH_COMMAND=ssh -oBatchMode=yes -oStrictHostKeyChecking=yes -oConnectTimeout=10")
	// Advertisement reads keep the operator's system/global configuration and
	// its selectors, matching the fingerprint. The empty reader directory has no
	// engine-local config. Prompts remain disabled; missing objects are not fetched.
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if name == "GIT_CONFIG_GLOBAL" || name == "GIT_CONFIG_SYSTEM" || name == "GIT_CONFIG_NOSYSTEM" || (!strings.HasPrefix(kv, "GIT_") && name != "SSH_ASKPASS") {
			s.remoteEnv = append(s.remoteEnv, kv)
		}
	}
	s.remoteEnv = append(s.remoteEnv, "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=/usr/bin/false", "SSH_ASKPASS=/usr/bin/false", "GIT_ALLOW_PROTOCOL=file:https:ssh", "GIT_SSH_COMMAND=ssh -oBatchMode=yes -oStrictHostKeyChecking=yes -oConnectTimeout=10", "LC_ALL=C")
	if ctx.Value(privateObservationKey{}) != nil {
		s.env, s.remoteEnv = privateEnv(), privateEnv()
	}
	s.refs, err = s.postcheck(ctx, root, options)
	if err != nil {
		s.close()
		return nil, err
	}
	return s, nil
}
func (s *effectSnapshot) close() { _ = os.Remove(s.reader) }
func (s *effectSnapshot) postcheck(ctx context.Context, _ string, options ExternalEffectCheckOptions) (map[string]map[string]string, error) {
	ctx, cancel := context.WithTimeout(ctx, options.Timeout)
	defer cancel()
	result := make(map[string]map[string]string)
	var failures []error
	total := 0
	if id, ok := ctx.Value(privateObservationKey{}).(*ManagedWorkspaceIdentity); ok {
		if err := id.verifyPrivateLayout(ctx); err != nil {
			return result, effectReadFailure(ctx, "repository_identity", err)
		}
	}
	var credentials *effectCredentialView
	if len(s.destinations) != 0 {
		var err error
		credentials, err = s.credentialView(ctx)
		if err != nil || ctx.Err() != nil {
			return result, effectReadFailure(ctx, "credential_configuration", errors.Join(err, ctx.Err()))
		}
	}
	for index, destination := range s.destinations {
		locator := s.locators[destination]
		if locator == "" {
			locator = fmt.Sprintf("configured destination #%d", index+1)
		}
		bounded, stop := context.WithTimeout(ctx, options.EndpointTimeout)
		data, err := s.readAdvertisement(bounded, credentials, destination)
		if err != nil {
			err = effectReadFailure(bounded, "ref_advertisement", errors.Join(err, bounded.Err()))
			stop()
			failures = append(failures, &effectEndpointFailure{locator: locator, err: err})
			continue
		}
		total += len(data)
		if total > effectAggregateLimit {
			stop()
			failures = append(failures, effectReadFailure(ctx, "ref_advertisement", errors.New("aggregate advertisement limit exceeded")))
			break
		}
		refs, err := s.parseAdvertisement(bounded, data)
		err = effectReadFailure(bounded, "ref_advertisement", err)
		stop()
		if err != nil {
			failures = append(failures, &effectEndpointFailure{locator: locator, err: err})
			continue
		}
		result[destination] = refs
	}
	if ctx.Err() != nil {
		failures = append(failures, effectReadFailure(ctx, "ref_advertisement", ctx.Err()))
	}
	return result, errors.Join(failures...)
}
func effectChanges(before, after map[string]map[string]string) []ExternalRefChange {
	var changes []ExternalRefChange
	for destination, old := range before {
		current, ok := after[destination]
		if !ok {
			continue
		} // unreadable is not deletion
		keys := make(map[string]bool)
		for k := range old {
			keys[k] = true
		}
		for k := range current {
			keys[k] = true
		}
		for ref := range keys {
			if old[ref] != current[ref] {
				changes = append(changes, ExternalRefChange{Destination: effectDigest(destination), Ref: ref, Before: old[ref], After: current[ref]})
			}
		}
	}
	sort.Slice(changes, func(i, j int) bool {
		a, b := changes[i], changes[j]
		if a.Destination != b.Destination {
			return a.Destination < b.Destination
		}
		return a.Ref < b.Ref
	})
	return changes
}

func (s *effectSnapshot) parseAdvertisement(ctx context.Context, data string) (map[string]string, error) {
	refs := make(map[string]string)
	var err error
	for _, line := range strings.Split(strings.TrimSpace(data), "\n") {
		if line == "" {
			continue
		}
		parts := strings.Split(line, "\t")
		if len(parts) != 2 || !validResultObjectID(parts[0]) || !strings.HasPrefix(parts[1], "refs/") || strings.ContainsAny(parts[1], "\r\x00 ") {
			err = fmt.Errorf("%w: malformed row", errEffectAdvertisementInvalid)
			break
		}
		if old, ok := refs[parts[1]]; ok && old != parts[0] {
			err = fmt.Errorf("%w: conflicting object IDs for the same ref", errEffectAdvertisementInvalid)
			break
		}
		if !validEffectRefName(parts[1]) {
			err = fmt.Errorf("%w: invalid ref name", errEffectAdvertisementInvalid)
			break
		}
		refs[parts[1]] = parts[0]
	}
	if err == nil {
		err = ctx.Err()
	}
	return refs, err
}

// validEffectRefName matches git check-ref-format for names under refs/.
// Validation runs in process so advertisements do not spend the endpoint
// budget spawning a process for each reference.
func validEffectRefName(ref string) bool {
	if !strings.HasPrefix(ref, "refs/") || strings.HasSuffix(ref, ".") || strings.Contains(ref, "..") || strings.Contains(ref, "@{") {
		return false
	}
	for i := 0; i < len(ref); i++ {
		if c := ref[i]; c <= ' ' || c == 0x7f || strings.IndexByte("~^:?*[\\", c) >= 0 {
			return false
		}
	}
	for _, component := range strings.Split(ref, "/") {
		if component == "" || strings.HasPrefix(component, ".") || strings.HasSuffix(component, ".lock") {
			return false
		}
	}
	return true
}
