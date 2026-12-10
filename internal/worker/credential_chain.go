// Package worker — credential chain helpers.
//
// This file is the single source of truth for how the weft daemon and
// `weft worker register` agree on where worker credentials live. R3
// regressed when the daemon was wired to load only from the
// WEFT_WORKER_CREDENTIAL environment variable while register was
// persisting through Keychain → File. The two paths never met, so a
// freshly-registered worker could not start its daemon. The DefaultChain
// helper below collapses both call sites onto one chain definition so
// they cannot diverge again.
//
// Chain precedence (Load):
//
//  1. Env (WEFT_WORKER_CREDENTIAL) — preserved as the debug / CI override.
//     If set, it always wins. This is intentional: ops can drop a
//     credential into the env var without touching keychain or disk and
//     the daemon will pick it up.
//  2. Keychain (account = workerID) — the primary store written by
//     register on macOS / Linux when the OS keychain is available.
//  3. File (~/.weft/workers/WORKER_ID.json) — the fallback when the
//     keychain is unavailable (probe failure, or WEFT_WORKER_KEYCHAIN=off).
//     Register writes here automatically through the keychain source's
//     fallback wiring.
//
// WorkerID discovery: keychain entries are accountified by WorkerID and
// the file source's path is WORKER_ID.json, so the daemon needs to know
// the WorkerID before it can read either. We solve that by writing a
// small plaintext pointer file at ~/.weft/workers/.default-worker-id
// during register; the daemon reads that pointer and feeds the chain.
// The pointer is *not* a credential — it just names which credential to
// load. If you want to run a different worker than the most-recently-
// registered one, set WEFT_WORKER_CREDENTIAL directly (overrides the
// chain) or rewrite the pointer.

package worker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	// DefaultPointerFileName is the basename of the pointer file under
	// ~/.weft/workers/ that names the most-recently-registered worker.
	// Leading "." keeps it out of the way of WORKER_ID.json files.
	DefaultPointerFileName = ".default-worker-id"

	// defaultPointerPerm matches the credential-file permissions; the
	// pointer is not secret, but we keep the directory tight.
	defaultPointerPerm = 0o600
)

// DefaultLoadChainSource is the credential Source used by both the
// daemon-worker startup path and `weft worker register`. It composes
// EnvSource → KeychainCredentialSource → FileCredentialSource so that:
//
//   - Save persists to keychain (with file fallback wired in by the
//     keychain source itself), AND mirrors to the file source so
//     downstream tooling can enumerate / debug without keychain access.
//     Env is read-only at this layer; we never write to the env var.
//   - Load tries env first (debug override), then the keychain+file
//     stack via the existing KeychainCredentialSource constructor.
//   - Delete clears all three so a `weft worker revoke` actually wipes
//     the local credential everywhere it could have been written.
//
// Constructed via NewDefaultLoadChain. Both call sites must use this
// constructor; do not assemble a Source by hand at the call site.
type DefaultLoadChainSource struct {
	envVar   string
	workerID string
	skipEnv  bool

	envSource      EnvSource
	keychainSource Source
	fileSource     FileCredentialSource
}

var _ Source = (*DefaultLoadChainSource)(nil)

// NewDefaultLoadChain returns the chain that both `weft worker register`
// and the daemon-worker startup path use. Pass envVar="" to use the
// canonical WEFT_WORKER_CREDENTIAL env var. The workerID parameter keys
// the keychain account and the file path; see package doc for how the
// daemon discovers it via the pointer file.
func NewDefaultLoadChain(workerID string) *DefaultLoadChainSource {
	return newDefaultLoadChain(workerID, "", nil)
}

// NewDefaultLoadChainNoEnv returns the standard keychain+file chain without
// consulting WEFT_WORKER_CREDENTIAL. Root-scoped child credentials use this so
// a base-worker env override can authorize derivation without masking the
// cached child credential for a specific project root.
func NewDefaultLoadChainNoEnv(workerID string) *DefaultLoadChainSource {
	source := newDefaultLoadChain(workerID, "", nil)
	source.skipEnv = true
	return source
}

// newDefaultLoadChain builds the one chain; a nil backend selects the guarded
// OS keychain, and unit tests bind a fixture-local backend.
func newDefaultLoadChain(workerID, envVar string, backend keyringPort) *DefaultLoadChainSource {
	fileSource := FileCredentialSource{WorkerID: workerID}
	return &DefaultLoadChainSource{
		envVar:         envVar,
		workerID:       workerID,
		envSource:      EnvSource{EnvVar: envVar},
		keychainSource: newKeychainCredentialSource(workerID, fileSource, backend),
		fileSource:     fileSource,
	}
}

// Load reads the credential from the first source that has one:
// env → keychain → file. Errors are accumulated so the caller can see
// every miss when the credential really is absent.
func (s *DefaultLoadChainSource) Load() (Credential, error) {
	envVarName := s.envVar
	if envVarName == "" {
		envVarName = EnvCredentialVariable
	}

	if !s.skipEnv && os.Getenv(envVarName) != "" {
		credential, err := s.envSource.Load()
		if err == nil {
			return credential, nil
		}
		return Credential{}, fmt.Errorf("worker credential chain: env source decode: %w", err)
	}

	if s.workerID != "" {
		if credential, err := s.keychainSource.Load(); err == nil {
			return credential, nil
		}
		if credential, err := s.fileSource.Load(); err == nil {
			return credential, nil
		}
	}

	return Credential{}, fmt.Errorf("worker credential not found (checked %s, keychain account %q, ~/.weft/workers/%s.json)",
		envVarName, s.workerID, s.workerID)
}

// Save persists the credential to keychain (with the keychain source's
// own file fallback) AND mirrors to the file source. Env is intentionally
// not written; treating the env var as a debug-only override keeps the
// security model honest (no surprise process-environment writes).
func (s *DefaultLoadChainSource) Save(credential Credential) error {
	if err := credential.Admit(); err != nil {
		return err
	}
	if s.workerID == "" && credential.WorkerID == "" {
		return fmt.Errorf("worker credential chain: cannot save without WorkerID")
	}
	target := s.workerID
	if target == "" {
		target = credential.WorkerID
	}
	// Keychain source's Save handles file fallback when the keychain
	// probe fails. We additionally mirror to the file source on the
	// success path so the file is always a faithful copy — that is what
	// lets `weft worker list` and the pointer-discovery path stay
	// in sync regardless of keychain availability.
	if err := s.keychainSource.Save(credential); err != nil {
		return fmt.Errorf("worker credential chain: keychain save: %w", err)
	}
	mirrorFile := FileCredentialSource{WorkerID: target}
	if err := mirrorFile.Save(credential); err != nil {
		return fmt.Errorf("worker credential chain: file mirror save: %w", err)
	}
	return nil
}

// Delete clears the credential from keychain AND file. Env is left
// alone — it is a process-scoped override and the caller controls its
// lifetime. Errors from one stage do not short-circuit the others; we
// want a best-effort wipe and surface any failure to the caller.
func (s *DefaultLoadChainSource) Delete() error {
	var firstErr error
	if err := s.keychainSource.Delete(); err != nil {
		firstErr = fmt.Errorf("worker credential chain: keychain delete: %w", err)
	}
	if s.workerID != "" {
		if err := s.fileSource.Delete(); err != nil && firstErr == nil {
			firstErr = fmt.Errorf("worker credential chain: file delete: %w", err)
		}
	}
	return firstErr
}

// TokenFunc returns a token provider that refreshes by re-reading the
// chain on every call. It deliberately does not perform RefreshFunc
// rotation here — refresh is owned by buildCloudWorkerBackend's
// refreshFn, which calls Save through this same chain so the next
// TokenFunc invocation observes the new credential. Errors from Load
// are returned verbatim so the caller can surface the actionable
// "run weft worker register" message.
func (s *DefaultLoadChainSource) TokenFunc() func(ctx context.Context) (string, error) {
	return func(_ context.Context) (string, error) {
		credential, err := s.Load()
		if err != nil {
			return "", err
		}
		if credential.AccessToken == "" {
			return "", errors.New("worker credential chain: loaded credential has empty access token")
		}
		return credential.AccessToken, nil
	}
}

// WriteDefaultWorkerID records workerID as the most-recently-registered
// worker for this host so the daemon's startup path can discover it
// without operator input. The pointer lives at
// ~/.weft/workers/.default-worker-id and contains a single line: the
// WorkerID. Returns the absolute path written.
func WriteDefaultWorkerID(workerID string) (string, error) {
	if err := validateDefaultPointerWorkerID(workerID); err != nil {
		return "", err
	}
	path, err := defaultPointerPath()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", fmt.Errorf("create worker credential directory: %w", err)
	}
	if err := os.WriteFile(path, []byte(workerID+"\n"), defaultPointerPerm); err != nil {
		return "", fmt.Errorf("write default worker pointer: %w", err)
	}
	if err := os.Chmod(path, defaultPointerPerm); err != nil {
		return "", fmt.Errorf("chmod default worker pointer: %w", err)
	}
	return path, nil
}

// ReadDefaultWorkerID returns the WorkerID recorded by the most recent
// `weft worker register` invocation on this host. Returns ("", nil) if
// no pointer exists yet, distinct from an I/O error.
func ReadDefaultWorkerID() (string, error) {
	path, err := defaultPointerPath()
	if err != nil {
		return "", err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", fmt.Errorf("read default worker pointer: %w", err)
	}
	workerID := strings.TrimSpace(string(raw))
	if workerID == "" {
		return "", nil
	}
	if err := validateDefaultPointerWorkerID(workerID); err != nil {
		return "", fmt.Errorf("default worker pointer at %s contains invalid WorkerID: %w", path, err)
	}
	return workerID, nil
}

// DeleteDefaultWorkerID removes the pointer file. Used by
// `weft worker revoke` so a subsequent daemon start does not silently
// pick up a stale, revoked credential.
func DeleteDefaultWorkerID() error {
	path, err := defaultPointerPath()
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("delete default worker pointer: %w", err)
	}
	return nil
}

func defaultPointerPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory for worker credential pointer: %w", err)
	}
	return filepath.Join(home, fileCredentialDir, DefaultPointerFileName), nil
}

func validateDefaultPointerWorkerID(workerID string) error {
	if workerID == "" {
		return fmt.Errorf("default worker pointer requires a non-empty WorkerID")
	}
	if strings.ContainsAny(workerID, `/\`) || strings.ContainsAny(workerID, "\n\r\x00") {
		return fmt.Errorf("default worker pointer WorkerID %q contains invalid characters", workerID)
	}
	return nil
}
