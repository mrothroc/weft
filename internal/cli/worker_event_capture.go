package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"sort"
	"strings"

	"wefthq.dev/weft/internal/redaction"
)

// This changes only the presentation payload, after physical acknowledgment.
// Producer-controlled values are sanitized before formatting can escape bytes.
// Journal-minted identity and envelope correlation fields are exempt: rewriting
// them would corrupt event correlation, and they are not producer-controlled text.
func sanitizeWorkerDisplayEvent(item dispatchDisplayEvent, matcher *redaction.Matcher, policy *redaction.PatternPolicy) (dispatchDisplayEvent, error) {
	if len(item.event.Payload) > 64<<10 {
		return item, errors.New("display event exceeds capture state budget")
	}
	sanitize := func(raw string) string {
		stream := redaction.NewStream(matcher)
		stream.UsePatternPolicy(policy)
		return strings.Join(append(stream.Push(raw), stream.FinishField()...), "")
	}
	if len(item.event.Payload) == 0 {
		return item, nil
	}
	decoder := json.NewDecoder(bytes.NewReader(item.event.Payload))
	decoder.UseNumber()
	var tree any
	if err := decoder.Decode(&tree); err != nil {
		return item, errors.New("invalid display event")
	}
	var walk func(any) any
	walk = func(value any) any {
		switch v := value.(type) {
		case string:
			return sanitize(v)
		case []any:
			for i := range v {
				v[i] = walk(v[i])
			}
			return v
		case map[string]any:
			keys := make([]string, 0, len(v))
			for key := range v {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			for _, key := range keys {
				v[key] = walk(v[key])
			}
			return v
		default:
			return value
		}
	}
	raw, err := json.Marshal(walk(tree))
	if err != nil {
		return item, errors.New("invalid display event")
	}
	item.event.Payload = raw
	return item, nil
}

func renderWorkerDisplayEvent(item dispatchDisplayEvent, matcher *redaction.Matcher, policy *redaction.PatternPolicy) (string, error) {
	safe, err := sanitizeWorkerDisplayEvent(item, matcher, policy)
	if err != nil {
		return "", err
	}
	sanitizeScalar := func(raw string) string {
		stream := redaction.NewStream(matcher)
		return strings.Join(append(stream.Push(raw), stream.FinishField()...), "")
	}
	return dispatchEventText(safe, sanitizeScalar)
}
