# internal/pathutil — confined filesystem primitives

- Use `OpenOrCreateRootFile` for a possibly-new confined lock file. Pass the
  existing `*os.Root`, relative name, extra flags without O_CREATE/O_EXCL, and
  creation permissions; keep lock acquisition and effect admission with callers.
- Open existing first; only on not-exist create exclusively; only on exist from
  that create reopen existing once. Do not add a retry, sleep, timeout or unlink:
  replacing a lock inode splits cooperating owners, and deletion before the
  final reopen must return not-exist.
- Keep every open relative to Root, including symlink resolution. A dangling
  leaf symlink is not permission to create through it; return the final error.
  Wrap selected errors with `%w` so `errors.Is` and `errors.As` retain the cause.
- `root_create_guard_test.go` detects direct non-os OpenFile creates and locally
  identifiable Root.Create calls across production source, independent of build
  tags, and requires the nominated lock owners to use the helper. Unknown flag
  construction is a finding; fixture trees are excluded. It is syntax detection,
  not whole-program alias analysis: bound method values, reflection and arbitrary
  interprocedural Root aliases are outside its coverage. The opener seam's
  sequence tests and the real-process race test cover the helper itself.
