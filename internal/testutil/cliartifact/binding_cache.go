package cliartifact

import (
	"encoding/json"
	"io"
	"os"
	"sync"
)

type bindingCacheEntry struct {
	identity digestIdentity
	owner    string
	binding  goOwnerBinding
}

var goBindings = struct {
	sync.Mutex
	entries map[string]bindingCacheEntry
}{entries: map[string]bindingCacheEntry{}}

// Caller holds goBindings across reading, verification and publication.
// The record is opened through the private directory on every access. Only an
// unchanged descriptor identity can reuse a successfully verified record.
func cachedGoBinding(file *os.File, self, owner string) (goOwnerBinding, digestIdentity, error) {
	info, err := file.Stat()
	if err != nil {
		return goOwnerBinding{}, digestIdentity{}, err
	}
	if !info.Mode().IsRegular() {
		return goOwnerBinding{}, digestIdentity{}, unsupported("Go binding is not regular")
	}
	key, cacheable := digestFileIdentity(info)
	prior, hit := goBindings.entries[self]
	if cacheable && !requireVerifiedContent() && hit && prior.identity == key && prior.owner == owner {
		return prior.binding, key, nil
	}
	delete(goBindings.entries, self)
	raw, err := io.ReadAll(file)
	if err != nil {
		return goOwnerBinding{}, digestIdentity{}, err
	}
	after, err := file.Stat()
	if err != nil {
		return goOwnerBinding{}, digestIdentity{}, err
	}
	afterKey, _ := digestFileIdentity(after)
	if key != afterKey || !os.SameFile(info, after) {
		return goOwnerBinding{}, digestIdentity{}, unsupported("Go binding changed during read")
	}
	var binding goOwnerBinding
	if err := json.Unmarshal(raw, &binding); err != nil {
		return binding, digestIdentity{}, unsupported("invalid Go binding")
	}
	return binding, key, nil
}
func rememberGoBinding(file *os.File, self, owner string, binding goOwnerBinding, readKey digestIdentity) {
	if requireVerifiedContent() {
		return
	}
	// Cache precisely the descriptor identity from the read, not a later stat.
	// cachedGoBinding records it below; changed files never qualify for reuse.
	info, err := file.Stat()
	if err != nil {
		return
	}
	key, ok := digestFileIdentity(info)
	if !ok || key != readKey {
		return
	}
	goBindings.entries[self] = bindingCacheEntry{key, owner, binding}
}
