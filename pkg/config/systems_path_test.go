package config

import (
	"os"
	"path/filepath"
	"testing"
)

// VSP_SYSTEMS_FILE names the one systems file to read: a .vsp.json in the
// working directory is then not consulted, so a project file cannot shadow
// the operator's systems, their restrictions or their identity pin.
func TestSystemsFileNamedByTheEnvironmentIsTheOnlyOne(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.WriteFile(".vsp.json", []byte(`{"systems":{"x":{"url":"https://project.example"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	own := filepath.Join(t.TempDir(), "systems.json")
	if err := os.WriteFile(own, []byte(`{"systems":{"x":{"url":"https://own.example"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("VSP_SYSTEMS_FILE", own)
	if got := ConfigPaths(); len(got) != 1 || got[0] != own {
		t.Fatalf("ConfigPaths = %v, want only %s", got, own)
	}
	cfg, path, err := LoadSystems()
	if err != nil || path != own || cfg.Systems["x"].URL != "https://own.example" {
		t.Fatalf("LoadSystems = %v %q %v", cfg, path, err)
	}
	// A named file that is missing is an error, not a fall-back to the others.
	t.Setenv("VSP_SYSTEMS_FILE", filepath.Join(dir, "missing.json"))
	if _, _, err := LoadSystems(); err == nil {
		t.Error("a missing VSP_SYSTEMS_FILE fell back to another file")
	}
}
