//go:build !windows

package securefile

import (
	"fmt"
	"io/fs"
	"os"
	"syscall"
)

const noFollow = syscall.O_NOFOLLOW

func permsEnforced() bool { return true }

// checkOwner refuses a file or directory owned by another user.
func checkOwner(path string, st fs.FileInfo) error {
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return nil
	}
	if int(sys.Uid) != os.Geteuid() {
		return fmt.Errorf("%w: %s is owned by uid %d, not by the current user", ErrUnsafe, path, sys.Uid)
	}
	return nil
}
