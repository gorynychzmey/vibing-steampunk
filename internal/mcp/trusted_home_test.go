package mcp

import (
	"testing"

	"github.com/oisee/vibing-steampunk/pkg/config"
)

// homeDir makes a fresh directory both the working directory and the home
// directory vsp trusts, so a .vsp.json written there is the user's own
// systems file, not a project's.
func homeDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
	t.Chdir(dir)
	t.Cleanup(config.SetTrustedHome(dir))
	return dir
}

// trustDir makes dir the home directory vsp trusts.
func trustDir(t *testing.T, dir string) {
	t.Helper()
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
	t.Cleanup(config.SetTrustedHome(dir))
}
