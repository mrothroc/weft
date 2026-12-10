package sdlccontract

import (
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// The ceiling sentences are the single places agent-supervision states the
// default token ceiling and its round-count fallback. The test reads the values
// from the doc rather than holding a second copy of them, so a change to a
// default is one edit to the doc and this guard follows it.
var (
	throughputCeilingSentence = regexp.MustCompile(`default throughput ceiling: ([0-9]+)m cumulative input tokens`)
	roundCeilingSentence      = regexp.MustCompile(`default round ceiling: ([0-9]+) resumed rounds`)
)

// TestThroughputTripwireInDispatchFailureModes pins the supervisor throughput
// tripwire inside agent-supervision § "Dispatch-Side Failure Modes". The entry
// exists because a resumed author session can keep consuming input while its
// per-round output collapses, and nothing else in the docs tells a supervisor
// to stop resuming it. The entry names its signals, its trigger and its action;
// says what the default is based on and how a supervisor reads the number from
// each engine; states each default exactly once; and apart from those sentences
// carries no numbers, so the cited incident stays reasoning that cannot drift.
func TestThroughputTripwireInDispatchFailureModes(t *testing.T) {
	data, err := ReadDoc("agent-supervision")
	if err != nil {
		t.Fatalf("ReadDoc(agent-supervision): %v", err)
	}
	doc := string(data)

	const heading = "## Dispatch-Side Failure Modes\n"
	start := strings.Index(doc, heading)
	if start < 0 {
		t.Fatalf("agent-supervision.md has no %q section", strings.TrimSpace(heading))
	}
	section := doc[start+len(heading):]
	if end := strings.Index(section, "\n## "); end >= 0 {
		section = section[:end]
	}

	var entry string
	for _, bullet := range strings.Split(section, "\n- ") {
		if strings.Contains(bullet, "**Throughput tripwire") {
			entry = bullet
			break
		}
	}
	if entry == "" {
		t.Fatal(`Dispatch-Side Failure Modes has no "**Throughput tripwire" entry`)
	}
	flat := strings.Join(strings.Fields(strings.ToLower(entry)), " ")

	for _, phrase := range []string{
		// Signals: what the supervisor records for every resumed round.
		"per resumed round",
		"concrete output",
		"cumulative input tokens",
		// Trigger: either collapse or the ceiling.
		"halves over two rounds",
		"may lower",
		// Action.
		"stop resuming",
		"split the task",
		"hand it off",
		// Round scoping, the cheapest prevention.
		"one item",
		"commit after each group",
		// The default's basis: the evidence does not locate the onset, so the
		// default is provisional and the supervisor records the onset.
		"basis of the default",
		"does not locate the onset",
		"provisional starting point",
		"record the onset",
		// The number must be readable: where each engine reports it, and the
		// fallback when it does not.
		"reading the number",
		"do not record token usage",
		"~/.codex/sessions/",
		"info.total_token_usage.input_tokens",
		"cache_read_input_tokens",
		"sum the calls of the session",
		"fall back to counting resumed rounds",
	} {
		if !strings.Contains(flat, phrase) {
			t.Errorf("throughput tripwire entry does not contain %q", phrase)
		}
	}

	flatDoc := strings.Join(strings.Fields(strings.ToLower(doc)), " ")
	rest := flat
	for _, ceiling := range []struct {
		name     string
		sentence *regexp.Regexp
	}{
		{"default throughput ceiling", throughputCeilingSentence},
		{"default round ceiling", roundCeilingSentence},
	} {
		matches := ceiling.sentence.FindAllStringSubmatch(flatDoc, -1)
		if len(matches) != 1 {
			t.Errorf("agent-supervision.md states the %s %d times, want exactly once", ceiling.name, len(matches))
			continue
		}
		if value, err := strconv.Atoi(matches[0][1]); err != nil || value <= 0 {
			t.Errorf("%s %q is not a positive number", ceiling.name, matches[0][1])
		}
		if !ceiling.sentence.MatchString(flat) {
			t.Errorf("the %s is stated outside the tripwire entry", ceiling.name)
		}
		rest = ceiling.sentence.ReplaceAllString(rest, "")
	}

	// Apart from the two defaults, the entry is reasoning: a measured figure
	// copied into it would drift from the incident it describes.
	if strings.ContainsAny(rest, "0123456789") {
		t.Errorf("throughput tripwire entry carries numbers besides the defaults: %q", rest)
	}
}
