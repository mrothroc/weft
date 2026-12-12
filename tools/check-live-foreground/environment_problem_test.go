package main

import "testing"

func TestEnvironmentProblemTerminalLine(t *testing.T) {
	if !terminalLine.MatchString(`outcome=environment_problem exit_code=5 run="" placement=adhoc provider_terminal=confirmed report_kind="fail"`) {
		t.Error("environment outcome rejected")
	}
}
