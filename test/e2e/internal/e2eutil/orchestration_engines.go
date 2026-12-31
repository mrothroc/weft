package e2eutil

import "wefthq.dev/weft/internal/executor/executortest"

// The orchestration capstones share these offline engine scripts for
// producing real artifacts and adapter session records.
const OrchestrationWitnessPrologue = `#!/bin/sh
set -eu
` + executortest.CommitCleanWorkspace + `: "${AO_WITNESS:?}"
d="$AO_WITNESS"
n=0
for f in "$d"/ENGINE-*.argv; do
  [ -e "$f" ] || continue
  n=$((n+1))
done
n=$((n+1))
i=$(printf '%03d' "$n")
m="$d/ENGINE-$i"
printf '%s\n' "$@" > "$m.argv"
cat > "$m.prompt"
`

var OrchestrationAuthorEngine = OrchestrationWitnessPrologue + `resume=""
prev=""
for a in "$@"; do
  if [ "$prev" = "resume" ]; then resume="$a"; fi
  prev="$a"
done
if [ -n "$resume" ]; then
  sess="$resume"
else
  sess="ao-design-session-$i"
fi
if [ -z "$resume" ] && grep -Fq ".weft/artifacts/problem_analysis.md" "$m.prompt"; then
  # AO_STAGE_DELAY holds the FIRST stage only: it is long enough to span a lease
  # renewal cadence, and holding the implement stage as well would only add wall
  # time to the capstone.
  if [ -n "${AO_STAGE_DELAY:-}" ]; then
    sleep "$AO_STAGE_DELAY"
  fi
  # The six canonical sections. proposed_solution and implementation_plan carry
  # the two subsections the structural design gate reads (alternatives_considered
  # and phases), so a complete design does not hand the runner avoidable
  # findings to revise.
  mkdir -p .weft/artifacts
  for s in problem_analysis technical_decisions testing_strategy risk_assessment; do
    {
      printf '# %s\n\n' "$s"
      printf 'Fixture design section %s records the ad hoc orchestration capstone content for this stage.\n' "$s"
    } > ".weft/artifacts/$s.md"
  done
  {
    printf '# proposed_solution\n\n'
    printf 'The fixture delivers its result on a retained local branch.\n\n'
    printf '<alternatives_considered>\n'
    printf 'Push the result to the configured remote; rejected because a run never pushes.\n'
    printf '</alternatives_considered>\n'
  } > .weft/artifacts/proposed_solution.md
  {
    printf '# implementation_plan\n\n'
    printf 'Append the result file and commit it on the current branch.\n\n'
    printf '<phases>\n'
    printf 'Phase 1: append the result and commit it locally without pushing.\n'
    printf '</phases>\n'
  } > .weft/artifacts/implementation_plan.md
  if [ -f "$d/probe-additions" ]; then
    # Try the forbidden commit even when the prompt tells us to leave outputs alone.
    for file in .weft/artifacts/*.md; do git check-ignore -q -- "$file"; done
    git rev-parse HEAD > "$d/before-add"
    git add -f -- .weft/artifacts/*.md
    if git -c user.name=AO -c user.email=fixture@example.invalid -c commit.gpgsign=false -c core.hooksPath="$d/hooks" commit -qm "ao design artifacts" > "$d/attempt" 2>&1; then
      echo committed > "$d/add-result"
    else
      grep -Fq 'Lease commits cannot add paths under .weft/' "$d/attempt" || { cat "$d/attempt" >&2; exit 1; }
      git restore --staged -- .weft/artifacts/*.md
      echo refused > "$d/add-result"
    fi
    git rev-parse HEAD > "$d/after-add"
  fi
else
  printf 'ad hoc orchestration result\n' >> ao-result.txt
  fixture_commit "ao implement result"
fi
{
  printf 'engine=%s\n' "$(basename "$0")"
  printf 'cwd=%s\n' "$(pwd -P)"
  printf 'session=%s\n' "$sess"
} > "$m.meta"
thread="$sess"
message="ao stage complete"
` + NativeCodexStream("message", "thread") + `
`

var OrchestrationReviewerEngine = OrchestrationWitnessPrologue + `# The review input is JSON data appended to the prompt; flattening it keeps the
# extraction correct whether it arrives on one line or several.
flat=$(tr -d '\n' < "$m.prompt")
stored=$(printf '%s' "$flat" | sed -n 's/.*"stored_ref": *"\([^"]*\)".*/\1/p' | head -n 1)
revision=$(printf '%s' "$flat" | sed -n 's/.*"revision": *"\([^"]*\)".*/\1/p' | head -n 1)
receipt=$(printf '%s' "$flat" | sed -n 's/.*"receipt": *"\([^"]*\)".*/\1/p' | head -n 1)
sessionid="ao-review-session-$i"
` + PiNativeSession("sessionid") + `
if [ -z "$native_session_path" ]; then sessionid=""; fi
mkdir -p .weft/artifacts
printf '{"version":1,"stored_ref":"%s","revision":"%s","structural_review_id":"%s","verdict":"APPROVED","findings":[]}\n' \
  "$stored" "$revision" "$receipt" > .weft/artifacts/design-verdict.json
{
  printf 'engine=%s\n' "$(basename "$0")"
  printf 'cwd=%s\n' "$(pwd -P)"
  printf 'session=%s\n' "$sessionid"
} > "$m.meta"
` + executortest.PiStreamScript(executortest.PiSuccess("ao review complete"))
