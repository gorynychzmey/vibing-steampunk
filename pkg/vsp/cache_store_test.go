package vsp

import (
	"os"
	"path/filepath"
	"testing"
)

// A cache_path that fails the store's checks (here a symbolic link) is not
// opened, and the run continues with an in-memory cache.
func TestCLICacheStoreRefusesASymlinkedPath(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(root, "cache"))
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
	client, err := buildClient(&systemParams{URL: "http://127.0.0.1:1", User: "U", Password: "p", Client: "001", Language: "EN", Cache: true, CachePath: link})
	if err != nil {
		t.Fatalf("a refused store must not fail the run: %v", err)
	}
	if !client.CacheStats().Enabled {
		t.Error("the in-memory fallback cache is off")
	}
	if b, _ := os.ReadFile(target); string(b) != "keep" {
		t.Error("the file behind the symlink was touched")
	}
}

// Without cache_path the store goes to the per-user cache directory, not the
// working directory.
func TestCLICacheStoreDefaultsToTheUserCacheDir(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(root, "cache"))
	ws := filepath.Join(root, "ws")
	if err := os.Mkdir(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(ws)
	if _, err := buildClient(&systemParams{Name: "dev", URL: "http://127.0.0.1:1", User: "U", Password: "p", Client: "001", Language: "EN", Cache: true}); err != nil {
		t.Fatal(err)
	}
	ucd, _ := os.UserCacheDir()
	if _, err := os.Stat(filepath.Join(ucd, "vsp", "responses", "dev.db")); err != nil {
		t.Errorf("store not in the user cache dir: %v", err)
	}
	if entries, _ := os.ReadDir(ws); len(entries) != 0 {
		t.Errorf("the working directory got %d entr(ies)", len(entries))
	}
}
