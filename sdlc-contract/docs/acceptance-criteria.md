# Acceptance Criteria

Write criteria that a reviewer can verify with repeatable commands and explicit
observations. Address structural, no-stub and behavioral evidence for every task.
If a category does not apply, explain why; do not invent a check that proves nothing.

## Three Complementary Categories

A file can exist, export the expected names and compile while returning a constant
or placeholder error. Structural evidence alone cannot establish working behavior.

| Category | What it establishes | Example |
|----------|---------------------|---------|
| Structural | The expected artifacts and interfaces exist | `test -f pkg/export/csv.go` and `go build ./pkg/export/...` |
| No-stub | Inspection and execution cover the required implementation, rather than placeholders | Inspect changed branches and exercise nonempty input and errors |
| Behavioral | Observed results meet specific expectations for the exercised cases | `go test -count=1 -run '^TestCSVExportReturnsValidCSV$' ./pkg/export/... -v` |

Three labels do not establish coverage. Name the subject, expected observation,
command and limits of each check.

## Structural Criteria

Use file, interface and build checks to establish the expected shape. A function
name found in text does not establish that the function is used, and compilation
does not prove its result is correct.

## No-Stub Criteria

Inspect the required implementation and exercise branches that a placeholder
would fail: nonempty output, error propagation, state changes and real dependency
wiring where relevant. A marker search can reveal unfinished code; an empty search
cannot prove that no stubs exist. Classify matches rather than banning every TODO
or FIXME, including unrelated future work or a test's deliberate stub fixture.

When using a marker search, distinguish no matches from inability to search. For
example, run this from the intended checkout and resolve `pkg/export/` first:

```sh
if grep -rEn 'not yet implemented|TODO.*implement|panic[(]"implement' pkg/export/; then
    echo 'Inspect these matches against the required behavior.' >&2
    exit 1
else
    search_status=$?
    case "$search_status" in
        1) echo 'No selected markers found; this is not proof of no stubs.' ;;
        *) echo 'Search could not be evaluated.' >&2; exit "$search_status" ;;
    esac
fi
```

Do not use `! grep -rq ...` as a pass condition: it can turn a search error into
success, and quiet mode can mask an error once a match is found. Widening a word
list does not turn a text search into a semantic check.

## Behavioral Criteria

State the expected output or effect, including representative invalid cases.
For CSV export, assert headers, escaping and rows for nonempty input, not merely
HTTP 200 or a successfully compiled test. Verify that the named test actually ran,
was not skipped, and asserted the relevant result. A passing test supports only
its exercised behavior; it does not certify the whole implementation.

## Mistake-Proofing (Poka-Yoke)

Poka-yoke borrows from manufacturing: design the process so predictable mistakes
are prevented at their source. Prefer removing the opportunity for error through
one authoritative representation, typed operations, safe defaults, constrained
authority or automatic sequencing. Otherwise refuse at the earliest enforceable
boundary before the first harmful effect.

For a task addressing a foreseeable mistake, include:

1. The concrete mistake and first harmful effect: a read/write, queue entry,
   engine launch, publication, deletion or false success.
2. The existing component that owns enforcement, its invariant and real entry
   paths. Core owns neutral mechanisms; plugins own domain policy. Reuse existing
   dispatch, lifecycle and authority paths.
3. The effect-boundary check or fence for changing preconditions. An earlier
   preflight alone is insufficient when its result can become stale.
4. An invalid attempt through the real entry path that observes no harmful effect,
   a valid control that still succeeds, and mutation evidence that removing the
   protection makes the check fail. Reuse the project's guard-authoring method.
5. A typed refusal or explicit unknown when required evidence is unavailable,
   with an actionable recovery path; inability to evaluate is not permission.
6. Whether the mechanism prevents, detects or advises, with actual coverage and
   exclusions. A skill sentence is not an authorization boundary; a post-effect
   observer is not containment.
7. Authorized recovery or exceptions that preserve audit/history and prior
   decisions. Prefer automatic safe behavior over extra routine confirmations.

For example, reject an unsupported engine before creating a queue entry or
launching a job. Derive support from the same configuration used by the worker;
observe the absence of both effects and show that a supported request still runs.
A refusal message alone does not establish that no work was launched.

Apply this to existing scoped tasks before creating duplicates. Reconcile stale
premises against current implementation. These criteria guide design and review;
they do not implement enforcement or replace judgment about subjective quality.

## Writing Good Criteria

Use all three categories in the existing `acceptance_criteria` field:

```
{{invoke "tasks" "create" "project_id" "\"<project_id>\"" "name" "\"Add CSV export\"" "acceptance_criteria" "\"Structural: test -f pkg/export/csv.go and go build ./pkg/export/... succeed. No-stub: inspect the changed exporter and exercise nonempty input and error branches. Behavioral: TestCSVExportReturnsValidCSV runs and asserts headers, escaping and expected rows.\""}}
```

## Checklist Before Recording Completion

1. Run every applicable criterion and capture its actual exit status and output.
2. Verify the intended subject and test cases ran; classify search matches and
   report unavailable checks rather than interpreting them as success.
3. Run the required code review for implementation and address its findings.
4. Record evidence against the verified revision and configuration. Follow the
   completion owner in `{{invoke "docs" "get" "topic" "\"agent-supervision\""}}`:
   solo agents complete their work; manual executors report readiness to their
   coordinator; managed workers own stage advancement and terminal reporting.

If a criterion fails or cannot be evaluated, resolve it or report the limitation.
Do not claim completion or work around the workflow's gates.
