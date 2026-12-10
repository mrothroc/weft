package lintvocab

import "testing"

// TestSDLCToolTypeRegex_MatchesKnownTypes locks in the regex shape so a
// refactor that drops an entity from SDLCEntityNames is caught
// immediately by this package's own tests (in addition to the
// downstream purity scanners that consume the regex).
func TestSDLCToolTypeRegex_MatchesKnownTypes(t *testing.T) {
	re := SDLCToolTypeRegex()
	for _, name := range SDLCEntityNames {
		input := name + "Tool"
		if !re.MatchString(input) {
			t.Errorf("regex should match %q", input)
		}
	}
	for _, neg := range []string{"WidgetTool", "FooBarTool", "TasksHelper", "tasksTool"} {
		if re.MatchString(neg) {
			t.Errorf("regex should NOT match %q", neg)
		}
	}
}

func TestSDLCCmdVariableRegex_MatchesKnownNames(t *testing.T) {
	re := SDLCCmdVariableRegex()
	for _, want := range []string{"tasksCmd", "releasesCmd", "epicsCmd", "journeysCmd", "designsCmd", "projectsCmd"} {
		if !re.MatchString(want) {
			t.Errorf("regex should match %q", want)
		}
	}
	for _, neg := range []string{"widgetsCmd", "fooCmd", "TasksCmd"} {
		if re.MatchString(neg) {
			t.Errorf("regex should NOT match %q", neg)
		}
	}
}
