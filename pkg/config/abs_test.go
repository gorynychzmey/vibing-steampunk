package config

import (
	"path/filepath"
	"runtime"
)

// abs makes a slash path absolute on the platform the test runs on.
func abs(p string) string {
	if runtime.GOOS == "windows" {
		return `C:` + filepath.FromSlash(p)
	}
	return p
}
