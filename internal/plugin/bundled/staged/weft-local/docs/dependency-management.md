# Dependency Management

Manage task and release dependencies. The default rule: do NOT create dependencies unless technically required. Most tasks should have zero dependencies.

## When to Create Dependencies

Create a dependency only when one task cannot start without another's output:

| Valid reason | Example |
|-------------|---------|
| Code integration | Service handler needs the library it calls |
| Data dependency | Migration must run before queries that use new schema |
| Sequential resource access | Two tasks modify the same config file |
| Build order | Package A imports package B |

Do NOT create dependencies for:

- Personal preference ("docs should come after implementation")
- Habit ("task 2 just feels like it should follow task 1")
- Loose thematic grouping ("both touch the auth module")

If two tasks can be worked on in parallel without conflict, they should not be linked.

## Direction

Dependencies record "blocked by" relationships for planning and sequencing.

The bundled `weft-local` plugin skips dependency checks on claim and refuses
ordinary entry into `in_progress` if any blocker has a status other than
`completed`, including `todo` and `cancelled`. Its plan review uses the edges,
and its frontier scheduler treats visible `completed` and `cancelled` blockers
as resolved when selecting work.

For a different installed provider, check its documentation for dependency rules.

```
{{invoke "tasks" "add_dep" "task_id" "\"<task_A>\"" "depends_on_task_id" "\"<task_B>\""}}
```

This records that task A needs task B's output before implementation.

Before dispatching implementation, list what blocks the task:

```
{{invoke "tasks" "list_deps" "task_id" "\"<task_A>\"" "direction" "\"blocked_by\""}}
```

Read each blocking task with
`{{invoke "tasks" "get" "id" "\"<blocker>\""}}` and wait for `completed`.
Before implementation entry, remove a cancelled blocker's edge once you
confirm its output is no longer needed, or replace the edge with one to
the task that will supply the output.

To see what a task blocks:

```
{{invoke "tasks" "list_deps" "task_id" "\"<task_B>\"" "direction" "\"blocks\""}}
```

To see all dependencies in both directions:

```
{{invoke "tasks" "list_deps" "task_id" "\"<task_A>\"" "direction" "\"all\""}}
```

## Removing Dependencies

When a dependency is no longer needed, remove it by its dependency ID:

```
{{invoke "tasks" "remove_dep" "dependency_id" "\"<dep_id>\""}}
```

Remove a dependency when:

- The blocked work can proceed in parallel after all
- The dependency was added for convenience, not technical necessity
- The blocking task was cancelled or descoped
- A refactor eliminated the code-level coupling

Keep a dependency when:

- Technical integration is still required (package import, API contract)
- A safety constraint exists (migration before queries)
- Data flows between the tasks at runtime
- Both tasks modify the same shared resource

## Release Dependencies

Releases can also depend on other releases. Use this to record deployment order:

```
{{invoke "releases" "add_dep" "release_id" "\"<release_A>\"" "depends_on_release_id" "\"<release_B>\""}}
```

This means: release A depends on release B. Release B must deploy first.

This is the **only** way to order releases. `train:` and `phase:` labels group and number releases and never order them; a release dependency gates DEPLOYS only, so it never blocks claiming or starting work on release A. The `release_shipped` deploy gate refuses A while B has not reached a success terminal of the release lifecycle (deployed or archived).

Remove a release dependency:

```
{{invoke "releases" "remove_dep" "dependency_id" "\"<dep_id>\""}}
```

List release dependencies:

```
{{invoke "releases" "list_deps" "release_id" "\"<release_A>\"" "direction" "\"all\""}}
```

## Avoiding Circular Dependencies

Before adding a dependency, trace the chain. If task A depends on B, and B already depends on A (directly or through intermediaries), you have a cycle. The system will reject circular dependencies at creation time.

If you discover a cycle in your planning:

1. Identify the weakest link -- the dependency with the least technical justification.
2. Remove it.
3. Re-evaluate whether the remaining chain is correct.

## Healthy Dependency Graph

A well-structured project has these properties:

- Most tasks have 0-1 dependencies
- Multiple tasks can run in parallel at any given time
- No circular dependencies exist
- Long chains (A -> B -> C -> D) are rare and justified
- Release dependencies reflect actual deployment order, not arbitrary sequencing
