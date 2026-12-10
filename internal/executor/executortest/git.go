package executortest

// CommitCleanWorkspace defines fixture_commit, which stages and commits the
// visible workspace changes and checks that the worktree is clean.
const CommitCleanWorkspace = `# A managed result needs a clean worktree: the bundled run-evidence
# prerequisite reports any modified or untracked path, and the same dirt makes
# a managed result capture fail, so a stage that cannot leave a clean tree fails
# itself instead of handing a confusing gate finding to the runner. Git can print a no-op commit
# diagnostic even with -q, so route the whole function to stderr and
# reserve stdout for the adapter's event stream.
fixture_commit() {
  git add -A -- . || true
  git -c user.name=AO -c user.email=fixture@example.invalid -c commit.gpgsign=false commit -qm "$1" || true
  if [ -n "$(git status --porcelain --untracked-files=all)" ]; then
    printf 'ao fixture: workspace is not clean after commit %s:\n' "$1"
    git status --porcelain --untracked-files=all
    exit 1
  fi
} >&2
`
