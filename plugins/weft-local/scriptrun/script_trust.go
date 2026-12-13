package scriptrun

import (
	"fmt"
	"io/fs"
	"os"
)

// ScriptComponentTrust applies the gate-script trust rule to one path component
// from the configured root down to the script. A component must be a non-symlink
// owned by the effective uid or root and not group- or world-writable; an
// intermediate must be a directory and the final component a regular file. The
// root itself skips the symlink check because it was resolved once from trusted
// operator configuration. It is exported so the pluginserver tests that pin the
// trust predicate keep exercising the one implementation.
func ScriptComponentTrust(info fs.FileInfo, rel string, isRoot, final bool) error {
	if !isRoot && info.Mode()&fs.ModeSymlink != 0 {
		return fmt.Errorf("script_path component %q is a symlink; replace it with a real file or directory", rel)
	}
	if info.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("script_path component %q is group- or world-writable (mode %#o); chmod go-w %s", rel, info.Mode().Perm(), rel)
	}
	if !isRoot {
		switch {
		case !final && !info.IsDir():
			return fmt.Errorf("script_path component %q is not a directory", rel)
		case final && !info.Mode().IsRegular():
			return fmt.Errorf("script_path component %q is not a regular file", rel)
		}
	} else if !info.IsDir() {
		return fmt.Errorf("script_path root is not a directory")
	}
	uid, ok := fileOwnerUID(info)
	if !ok {
		return fmt.Errorf("script_path component %q has no ownership evidence; the gate cannot verify it is trusted", rel)
	}
	if uid != os.Geteuid() && uid != 0 {
		return fmt.Errorf("script_path component %q is owned by uid %d, not the running user or root; chown it to the running user", rel, uid)
	}
	return nil
}
