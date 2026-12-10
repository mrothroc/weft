// Package redaction provides exact literal matching without logging or storage policy.
package redaction

import (
	"bytes"
	"strings"
	"sync"
	"sync/atomic"
)

const Marker = "[REDACTED]"

// MinEnvValueLen is the existing credential admission floor and the minimum
// length for substring matching. Shorter literals collide readily with parts of
// ordinary words and identifiers, so New retains them for token matching only.
const MinEnvValueLen = 8

// Matcher is immutable and safe to share between independent streams.
type Matcher struct {
	fragmentOnce sync.Once
	fragments    atomic.Pointer[[]fragmentKey]
	secrets      []string
	prefixes     [][]int
	tokenSecrets []string
}

// New loads nonempty literals. Short values participate only in token matching.
func New(secrets ...string) *Matcher {
	m := &Matcher{}
	seen := map[string]bool{}
	for _, s := range secrets {
		if s != "" && !seen[s] {
			seen[s] = true
			if len(s) < MinEnvValueLen {
				m.tokenSecrets = append(m.tokenSecrets, s)
				continue
			}
			m.secrets = append(m.secrets, s)
			prefix := make([]int, len(s))
			for i, j := 1, 0; i < len(s); i++ {
				for j > 0 && s[i] != s[j] {
					j = prefix[j-1]
				}
				if s[i] == s[j] {
					j++
				}
				prefix[i] = j
			}
			m.prefixes = append(m.prefixes, prefix)
		}
	}
	return m
}

// Replace masks the union of all matches, including self-overlapping occurrences.
func (m *Matcher) Replace(text string) string {
	if m == nil || ValidateGenerated(m, text) == nil {
		return text
	}
	stream := NewStream(m)
	out := stream.Push(text)
	out = append(out, stream.finish(false)...)
	return strings.Join(out, "")
}

// prefixLen finds the longest proper prefix of a substring secret at the tail.
func (m *Matcher) prefixLen(buf []byte) int {
	if m == nil {
		return 0
	}
	best := 0
	for index, secret := range m.secrets {
		// Only a proper prefix can be undecidable. KMP avoids quadratic work
		// when long configured literals contain repeated prefixes.
		tail := buf
		if len(tail) >= len(secret) {
			tail = tail[len(tail)-len(secret)+1:]
		}
		j := 0
		for _, value := range tail {
			for j > 0 && value != secret[j] {
				j = m.prefixes[index][j-1]
			}
			if value == secret[j] {
				j++
			}
		}
		if j > best {
			best = j
		}
	}
	return best
}

// Short literals require a boundary on both sides. The literal itself is
// compared byte for byte, even if it contains a separator. Separators are ASCII
// whitespace and the punctuation below. Underscores, hyphens and non-ASCII
// bytes stay within words, including identifiers and UTF-8 text.
func tokenSeparator(c byte) bool {
	switch c {
	case ' ', '\t', '\n', '\r', '\v', '\f', '"', '\'', '=', ':', ',', ';', '(', ')', '[', ']', '{', '}', '<', '>', '/', '.', '!', '?':
		return true
	}
	return false
}

type tokenEdges struct{ left, right bool }

func (e tokenEdges) startsAt(buf []byte, pos int) bool {
	if pos == 0 {
		return e.left
	}
	return tokenSeparator(buf[pos-1])
}

func (e tokenEdges) endsAt(buf []byte, pos int) bool {
	if pos == len(buf) {
		return e.right
	}
	return tokenSeparator(buf[pos])
}

// pendingTokenLen retains partial and complete short literals until the next
// byte (or EOF) can confirm the right boundary.
func (m *Matcher) pendingTokenLen(buf []byte, edges tokenEdges) int {
	if m == nil {
		return 0
	}
	best := 0
	for _, secret := range m.tokenSecrets {
		for n := min(len(buf), len(secret)); n > best; n-- {
			start := len(buf) - n
			if edges.startsAt(buf, start) && bytes.HasPrefix([]byte(secret), buf[start:]) {
				best = n
				break
			}
		}
	}
	return best
}

// Intervals returns the union of all exact matches in the original bytes.
func (m *Matcher) Intervals(buf []byte) [][2]int {
	intervals, _ := m.intervals(buf, nil, tokenEdges{left: true, right: true}, false)
	return intervals
}
func (m *Matcher) intervals(buf []byte, workspace []int64, edges tokenEdges, shortOnly bool) ([][2]int, []int64) {
	if m == nil {
		return nil, workspace
	}
	// A difference array computes the union directly: memory is O(input), not
	// O(number of occurrences). Repeated/self-overlapping secrets cannot expand
	// an interval list before merging. Generated validation bounds this input.
	changes := workspace
	matched := false
	addMatches := func(secret string, tokenOnly bool) {
		target := []byte(secret)
		for off := 0; off <= len(buf); {
			index := bytes.Index(buf[off:], target)
			if index < 0 {
				break
			}
			start := off + index
			end := start + len(secret)
			off = start + 1
			if tokenOnly && (!edges.startsAt(buf, start) || !edges.endsAt(buf, end)) {
				continue
			}
			if !matched {
				if cap(changes) < len(buf)+1 {
					changes = make([]int64, len(buf)+1)
				} else {
					changes = changes[:len(buf)+1]
					clear(changes)
				}
				matched = true
			}
			changes[start]++
			changes[end]--
		}
	}
	if !shortOnly {
		for _, secret := range m.secrets {
			addMatches(secret, false)
		}
	}
	for _, secret := range m.tokenSecrets {
		addMatches(secret, true)
	}
	if !matched {
		return nil, changes
	}
	var intervals [][2]int
	var active int64
	start := 0
	for pos, delta := range changes {
		previous := active
		active += delta
		if previous == 0 && active > 0 {
			start = pos
		}
		if previous > 0 && active == 0 {
			intervals = append(intervals, [2]int{start, pos})
		}
	}
	return intervals, changes
}
