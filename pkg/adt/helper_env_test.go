package adt

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// A helper program gets a minimal environment: none of vsp's logon variables,
// nothing named like a secret, unless the operator names it.
func TestHelperEnvCarriesNoCredentials(t *testing.T) {
	t.Setenv("SAP_PASSWORD", "secret-1")
	t.Setenv("VSP_DEV_PASSWORD", "secret-2")
	t.Setenv("SAP_SAML_PASSWORD", "secret-3")
	t.Setenv("SOME_API_TOKEN", "secret-4")
	t.Setenv("PATH", "/usr/bin:/bin")
	t.Setenv("KRB5CCNAME", "FILE:/tmp/krb5cc_test")
	t.Setenv("VSP_HELPER_ENV", "")
	env := strings.Join(HelperEnv(), "\n")
	if strings.Contains(env, "secret-") {
		t.Errorf("a credential reached the helper environment:\n%s", env)
	}
	if !strings.Contains(env, "PATH=/usr/bin:/bin") {
		t.Errorf("PATH is missing from the helper environment:\n%s", env)
	}
	if !strings.Contains(env, "KRB5CCNAME=FILE:/tmp/krb5cc_test") {
		t.Errorf("the Kerberos credential cache location is missing from the helper environment:\n%s", env)
	}

	t.Setenv("VSP_HELPER_ENV", "SOME_API_TOKEN")
	if env := strings.Join(HelperEnv(), "\n"); !strings.Contains(env, "SOME_API_TOKEN=secret-4") {
		t.Errorf("a variable named in VSP_HELPER_ENV was not passed:\n%s", env)
	}

	// For launchers that can only add to the environment, every other
	// variable is blanked.
	t.Setenv("VSP_HELPER_ENV", "")
	blank := strings.Join(BlankedEnv(), "\n")
	for _, k := range []string{"SAP_PASSWORD=", "VSP_DEV_PASSWORD=", "SAP_SAML_PASSWORD="} {
		if !strings.Contains(blank, k) {
			t.Errorf("%s is not blanked:\n%s", k, blank)
		}
	}
	for _, line := range BlankedEnv() {
		if line == "PATH=" {
			t.Error("PATH was blanked")
		}
	}
}

// A credential program must be named by an absolute path, and it runs without
// the process's passwords.
func TestRunCredentialCmd(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script helper")
	}
	if _, _, err := RunCredentialCmd(context.Background(), []string{"./bin/cred"}, false); err == nil || !strings.Contains(err.Error(), "absolute") {
		t.Errorf("a relative program was run: %v", err)
	}
	if _, _, err := RunCredentialCmd(context.Background(), []string{"helper"}, false); err == nil || !strings.Contains(err.Error(), "absolute") {
		t.Errorf("a bare program name was run: %v", err)
	}

	dir := t.TempDir()
	script := filepath.Join(dir, "cred.sh")
	// The password it reports is whatever SAP_PASSWORD it sees.
	body := "#!/bin/sh\nprintf '{\"username\":\"u\",\"password\":\"%s\"}' \"${SAP_PASSWORD:-none}\"\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SAP_PASSWORD", "secret")
	_, pass, err := RunCredentialCmd(context.Background(), []string{script}, false)
	if err != nil {
		t.Fatal(err)
	}
	if pass != "none" {
		t.Errorf("the credential program saw SAP_PASSWORD=%q", pass)
	}
}

// An SSO helper is never picked up from the working directory, and one that is
// named must be named by an absolute path.
func TestFindSSOHelperIgnoresTheWorkingDirectory(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.WriteFile(filepath.Join(dir, SSOHelperName), []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "build"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "build", SSOHelperName), []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got, err := FindSSOHelper(""); err == nil && strings.HasPrefix(got, dir) {
		t.Errorf("the helper was taken from the working directory: %s", got)
	}
	if _, err := FindSSOHelper(SSOHelperName); err == nil || !strings.Contains(err.Error(), "absolute") {
		t.Errorf("a relative helper path was accepted: %v", err)
	}
	if got, err := FindSSOHelper(filepath.Join(dir, SSOHelperName)); err != nil || got != filepath.Join(dir, SSOHelperName) {
		t.Errorf("an absolute helper path was refused: %q %v", got, err)
	}
}

// A browser named for the logon must be named by an absolute path.
func TestBrowserLoginRefusesARelativeBrowser(t *testing.T) {
	_, err := BrowserLogin(context.Background(), "https://sap.example.local", false, 0, "chromium", false, "001")
	if err == nil || !strings.Contains(err.Error(), "absolute") {
		t.Errorf("a relative browser path was accepted: %v", err)
	}
}
