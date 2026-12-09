package mcp

import (
	"os"
	"path/filepath"
	"testing"
)

// VSP_CACHE_PATH naming a symbolic link is not opened; the server keeps its
// cache in memory instead.
func TestServerCacheStoreRefusesASymlinkedPath(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	dir := filepath.Join(root, "store")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "elsewhere")
	if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "cache.db")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	t.Setenv("VSP_CACHE", "true")
	t.Setenv("VSP_CACHE_PATH", link)
	s := NewServer(&Config{BaseURL: "http://127.0.0.1:1", Username: "u", Password: "p", Client: "001", Language: "EN", Mode: "focused"})
	if !s.adtClient.CacheStats().Enabled {
		t.Error("the in-memory fallback cache is off")
	}
	if b, _ := os.ReadFile(target); string(b) != "keep" {
		t.Error("the file behind the symlink was touched")
	}
}
