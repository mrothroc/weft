package redaction

import (
	"bytes"
	"slices"
	"sort"
)

type fragmentKey [MinEnvValueLen]byte

// SharedFragmentBytes is the maximum packed index allocation for one secret
// in one matcher epoch, before duplicate windows are compacted.
func SharedFragmentBytes(secretLen int) int64 {
	return int64(max(0, secretLen-MinEnvValueLen+1)) * MinEnvValueLen
}

func (m *Matcher) fragmentKeys() []fragmentKey {
	if m == nil {
		return nil
	}
	m.fragmentOnce.Do(func() {
		keys := buildFragmentKeys(nil, m.secrets)
		m.fragments.Store(&keys)
	})
	return *m.fragments.Load()
}

// reuseFragmentKeys exploits Inventory's append-only epochs. A matcher used
// exclusively for exact matching still has no fragment index.
func (m *Matcher) reuseFragmentKeys(previous *Matcher, added []string) {
	if previous == nil || len(added) == 0 {
		return
	}
	if keys := previous.fragments.Load(); keys != nil {
		m.fragmentOnce.Do(func() {
			next := buildFragmentKeys(*keys, added)
			m.fragments.Store(&next)
		})
	}
}

func buildFragmentKeys(previous []fragmentKey, secrets []string) []fragmentKey {
	capacity := len(previous)
	for _, secret := range secrets {
		capacity += len(secret) - MinEnvValueLen + 1
	}
	keys := make([]fragmentKey, len(previous), capacity)
	copy(keys, previous)
	for _, secret := range secrets {
		for start := 0; start+MinEnvValueLen <= len(secret); start++ {
			keys = append(keys, fragmentKey([]byte(secret[start:start+MinEnvValueLen])))
		}
	}
	slices.SortFunc(keys, compareFragmentKeys)
	return slices.Compact(keys)
}

func compareFragmentKeys(a, b fragmentKey) int {
	return bytes.Compare(a[:], b[:])
}

func containsFragmentPrefix(keys []fragmentKey, prefix []byte) bool {
	n := sort.Search(len(keys), func(i int) bool {
		return bytes.Compare(keys[i][:len(prefix)], prefix) >= 0
	})
	return n < len(keys) && bytes.Equal(keys[n][:len(prefix)], prefix)
}
