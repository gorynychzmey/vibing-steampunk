package vsp

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The start-up line says where a logon variable came from. Only a variable
// the environment-file loader actually set is attributed to the file; one set
// in-process after start-up (by a program embedding vsp, e.g. vspx --profile)
// is not, and the embedder can name its own source.
func TestEnvSourceNamesTheRealOrigin(t *testing.T) {
	savedShell, savedOrigin := shellEnv, envOrigin
	t.Cleanup(func() { shellEnv, envOrigin = savedShell, savedOrigin })
	shellEnv, envOrigin = map[string]bool{"SAP_EXPECT": true}, map[string]string{}

	if got := envSource("SAP_EXPECT"); got != "SAP_EXPECT (shell environment)" {
		t.Errorf("shell: %q", got)
	}
	if got := envSource("SAP_USER"); strings.Contains(got, ".env") {
		t.Errorf("a variable no file set is attributed to .env: %q", got)
	}
	SetEnvOrigin("SAP_USER", "--profile d01, ~/.vsp.json")
	if got := envSource("SAP_USER"); got != "SAP_USER (--profile d01, ~/.vsp.json)" {
		t.Errorf("embedder: %q", got)
	}

	// The loader records what it applied.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("SAP_LANGUAGE=DE\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	l := envLoader{dir: dir, inShell: func(string) bool { return false }, setenv: recordingSetenv(".env file", func(string, string) error { return nil })}
	if _, err := l.load(); err != nil {
		t.Fatal(err)
	}
	if got := envSource("SAP_LANGUAGE"); got != "SAP_LANGUAGE (.env file)" {
		t.Errorf("loader: %q", got)
	}
}

// An embedding program (vspx --profile) sets SAP_USER with os.Setenv after
// start-up, and no environment file exists: the variable is the operator's,
// not a .env value.
func TestEnvSourceEmbedderSetVariableIsNotDotEnv(t *testing.T) {
	savedShell, savedOrigin := shellEnv, envOrigin
	t.Cleanup(func() { shellEnv, envOrigin = savedShell, savedOrigin })
	shellEnv, envOrigin = map[string]bool{}, map[string]string{}
	t.Setenv("SAP_USER", "DEVELOPER")

	l := envLoader{dir: t.TempDir(), inShell: func(string) bool { return false }, setenv: recordingSetenv(".env file", os.Setenv)}
	if _, err := l.load(); err != nil {
		t.Fatal(err)
	}
	if got := envSource("SAP_USER"); got != "SAP_USER (process environment)" {
		t.Errorf("envSource = %q, want the process environment", got)
	}
}

// A logon user from an environment file is labelled with that file. A
// working-directory .env may not set SAP_USER at all (it is refused and
// nothing is attributed); a file the operator names with VSP_ENV_FILE may.
func TestEnvSourceUserFromAnEnvironmentFile(t *testing.T) {
	savedShell, savedOrigin := shellEnv, envOrigin
	t.Cleanup(func() { shellEnv, envOrigin = savedShell, savedOrigin })
	shellEnv, envOrigin = map[string]bool{}, map[string]string{}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("SAP_USER=DEVELOPER\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	set := func(string, string) error { return nil }

	l := envLoader{dir: dir, inShell: func(string) bool { return false }, setenv: recordingSetenv(".env file", set)}
	if _, err := l.load(); err == nil {
		t.Fatal("a working-directory .env set SAP_USER")
	}
	if _, ok := envOrigin["SAP_USER"]; ok {
		t.Error("a refused .env was recorded as a source")
	}

	named := filepath.Join(dir, "logon.env")
	if err := os.WriteFile(named, []byte("SAP_USER=DEVELOPER\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	l = envLoader{dir: dir, explicit: named, inShell: func(string) bool { return false }, setenv: recordingSetenv("VSP_ENV_FILE "+named, set)}
	if _, err := l.load(); err != nil {
		t.Fatal(err)
	}
	if got, want := envSource("SAP_USER"), "SAP_USER (VSP_ENV_FILE "+named+")"; got != want {
		t.Errorf("envSource = %q, want %q", got, want)
	}
}
