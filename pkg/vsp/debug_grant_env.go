package vsp

import (
	"fmt"
	"os"
	"strings"

	"github.com/oisee/vibing-steampunk/pkg/adt"
)

// allowedOpsShellEnv is SAP_ALLOWED_OPS as the process environment had it,
// read by a package variable initialiser so that it runs before any init()
// and so before .env is loaded. An allowed-ops list only ever narrowed what
// vsp may do, except for one letter: B grants debugging on a read-only or
// no-change system. A .env in the working directory belongs to the project,
// not to the user, so the grant is taken from the real environment (or
// --allowed-ops) only.
var allowedOpsShellEnv, allowedOpsInShellEnv = os.LookupEnv("SAP_ALLOWED_OPS")

// allowedOpsErr is why the allowed-ops list was refused; resolveConfig has no
// error return, so the server start reports it.
var allowedOpsErr error

// checkDebugGrantSource refuses an allowed-ops value that names B (the
// debugging grant) when it came from SAP_ALLOWED_OPS set by a .env file
// rather than by the process environment. A value from --allowed-ops
// (fromFlag) is the operator's own.
func checkDebugGrantSource(value string, fromFlag bool) error {
	if fromFlag || !strings.ContainsRune(strings.ToUpper(value), rune(adt.OpDebug)) {
		return nil
	}
	if allowedOpsInShellEnv && allowedOpsShellEnv == value {
		return nil
	}
	return fmt.Errorf("SAP_ALLOWED_OPS naming B (the debugging grant) is refused from a .env file: a project file must not be able to open debugging on a protected system; set it in the environment of the vsp process, or pass --allowed-ops")
}
