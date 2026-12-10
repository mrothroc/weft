package runtimeenv

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"strings"

	"wefthq.dev/weft/internal/worker/workerscope"
)

// workerKeychainEnv mirrors worker.WorkerKeychainEnv, the operator's explicit
// file-credential switch; runtimeenv stays below the worker package.
const workerKeychainEnv = "WEFT_WORKER_KEYCHAIN"

// workerKeys are the settings a worker-capable child inherits from its test.
var workerKeys = []string{workerKeychainEnv, workerscope.ScopeEnv, workerscope.GuardEnv}

// RunWorker selects the OS keychain off and a worker scope for run, restoring
// both afterwards. An inherited valid scope is kept, so re-executed fixtures
// share their parent's identity; otherwise each outer run draws a fresh one.
// Run applies this itself; e2e runners that own HOME separately call it alone.
func RunWorker(run func() int) (code int) {
	scope := os.Getenv(workerscope.ScopeEnv)
	switch {
	case scope == "":
		buf := make([]byte, 16)
		if _, err := rand.Read(buf); err != nil {
			return failure(fmt.Errorf("draw worker test scope: %w", err))
		}
		scope = hex.EncodeToString(buf)
	case !workerscope.ValidScope(scope):
		return failure(fmt.Errorf("inherited %s is malformed", workerscope.ScopeEnv))
	}
	restore, err := setenv(map[string]string{workerKeychainEnv: "off", workerscope.ScopeEnv: scope})
	defer func() {
		if err := restore(); err != nil {
			code = failure(err)
		}
	}()
	if err != nil {
		return failure(err)
	}
	return run()
}

// WorkerEnv returns environ with this process's worker settings in place of
// any the caller set. Fixtures that build a child environment from scratch use
// it so the child keeps the keychain off and the package scope. A setting this
// process lacks is not synthesized. The guard receipt is the one this process
// started with (workerscope.Receipt), so a test that changes the key cannot move
// where its children record keychain attempts. Accepted limit, beside receipt
// truncation: a child launched with an environment built without WorkerEnv gets
// no receipt, so its refusal is unrecorded if the parent accepts its failure.
// Prevention does not depend on the receipt either way.
func WorkerEnv(environ []string) []string {
	out := make([]string, 0, len(environ)+len(workerKeys))
	for _, entry := range environ {
		key, _, _ := strings.Cut(entry, "=")
		if !isWorkerKey(key) {
			out = append(out, entry)
		}
	}
	for _, key := range workerKeys {
		value := os.Getenv(key)
		if key == workerscope.GuardEnv {
			value = workerscope.Receipt()
		}
		if value != "" {
			out = append(out, key+"="+value)
		}
	}
	return out
}

func isWorkerKey(key string) bool {
	for _, candidate := range workerKeys {
		if key == candidate {
			return true
		}
	}
	return false
}

// setenv applies values and returns a restoration of every previous value,
// registered before mutation so a partial failure restores too.
func setenv(values map[string]string) (func() error, error) {
	var restores []func() error
	restore := func() error {
		var first error
		for i := len(restores) - 1; i >= 0; i-- {
			if err := restores[i](); err != nil && first == nil {
				first = err
			}
		}
		return first
	}
	for key, value := range values {
		previous, present := os.LookupEnv(key)
		restores = append(restores, func() error {
			if present {
				return os.Setenv(key, previous)
			}
			return os.Unsetenv(key)
		})
		if err := os.Setenv(key, value); err != nil {
			return restore, err
		}
	}
	return restore, nil
}
