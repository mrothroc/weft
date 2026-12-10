//go:build darwin || linux

package privateadhoc

import "wefthq.dev/weft/test/e2e/internal/e2eutil"

func engineScript(evidence string) string {
	// Drain stdin and join the commit before completion can cancel the engine.
	return `#!/bin/sh
set -eu
evidence=` + shellQuote(evidence) + `
printf '%s\n' "$@" > "$evidence/engine-argv"
while IFS= read -r request; do :; done
export -p >> "$evidence/engine-environment"
if [ -p "$evidence/interrupt" ]; then
  printf '%s\n' "$$" > "$evidence/ready"
  IFS= read -r line < "$evidence/interrupt"
fi
printf 'fixture stage\n' >> result.txt
git -c user.name=Fixture -c user.email=fixture@example.invalid \
  -c commit.gpgsign=false -c core.hooksPath=/dev/null -c maintenance.auto=false \
  commit -qam fixture
thread="fixture-session"
message="fixture stage"
` + e2eutil.NativeCodexStream("message", "thread") + "\n"
}
