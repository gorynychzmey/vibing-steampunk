//go:build windows

package securefile

import "io/fs"

// Windows has no O_NOFOLLOW; PrepareFile and CheckFile still refuse a
// symbolic link through Lstat. The per-user cache and config directories
// (%LocalAppData%, %AppData%) are private to the user by their ACLs, so the
// POSIX owner and mode checks do not apply.
const noFollow = 0

func permsEnforced() bool { return false }

func checkOwner(string, fs.FileInfo) error { return nil }
