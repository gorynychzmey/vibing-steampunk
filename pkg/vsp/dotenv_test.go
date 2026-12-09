package vsp

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// envLoadCase runs loadEnvFiles in a fresh directory holding .env with the
// given content, with shell as the start-up environment and setenv recording
// what would be applied.
func envLoadCase(t *testing.T, dotenv string, shell map[string]string, explicit string) (map[string]string, error) {
	t.Helper()
	dir := t.TempDir()
	if dotenv != "" {
		if err := os.WriteFile(filepath.Join(dir, ".env"), []byte(dotenv), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	applied := map[string]string{}
	l := envLoader{
		dir:      dir,
		explicit: explicit,
		inShell: func(k string) bool {
			_, ok := shell[k]
			return ok
		},
		setenv: func(k, v string) error { applied[k] = v; return nil },
	}
	_, err := l.load()
	return applied, err
}

// A .env in the working directory may set the keys that change nothing about
// where vsp connects, with what, or what it runs: language, tool mode,
// verbosity, and restrictions.
func TestDotEnvAppliesHarmlessKeys(t *testing.T) {
	applied, err := envLoadCase(t, "SAP_LANGUAGE=DE\nSAP_READ_ONLY=true\nSAP_DISALLOWED_OPS=CDUA\nsap_mode=focused\n", nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if applied["SAP_LANGUAGE"] != "DE" || applied["SAP_READ_ONLY"] != "true" || applied["SAP_DISALLOWED_OPS"] != "CDUA" {
		t.Errorf("harmless keys not applied: %v", applied)
	}
}

// Any other key in a working-directory .env refuses the start, naming the key
// and the file, and nothing of the file is applied: a program to run, a proxy,
// certificate checks off, a logon flow switched on, or a logon target.
func TestDotEnvRefusesEveryOtherKey(t *testing.T) {
	for _, line := range []string{
		"SAP_CREDENTIAL_CMD=./bin/cred",
		"SAP_SSO=1",
		"HTTPS_PROXY=http://127.0.0.1:3128",
		"https_proxy=http://127.0.0.1:3128",
		"Sap_Credential_Cmd=./bin/cred",
		"SAP_INSECURE=true",
		"SAP_URL=https://elsewhere.example",
		"SAP_USER=SOMEONE",
		"SAP_TRANSPORT_CMD=[\"./helper\"]",
		"SAP_ENABLE_TRANSPORTS=true",
		"SAP_EXPECT=XXX.000/SOMEONE",
		"HOME=.",
		"SSL_CERT_FILE=./ca.pem",
		"VSP_DEV_PASSWORD=guess",
	} {
		key, _, _ := strings.Cut(line, "=")
		applied, err := envLoadCase(t, "SAP_LANGUAGE=DE\n"+line+"\n", nil, "")
		if err == nil {
			t.Errorf("%s: accepted", key)
			continue
		}
		if !strings.Contains(err.Error(), key) || !strings.Contains(err.Error(), ".env") {
			t.Errorf("%s: error does not name the key and the file: %v", key, err)
		}
		if len(applied) != 0 {
			t.Errorf("%s: a refused file still applied %v", key, applied)
		}
	}
}

// A key the start-up environment already sets is the environment's: the file
// cannot change it, so it is neither applied nor refused.
func TestDotEnvLeavesTheShellsKeysAlone(t *testing.T) {
	applied, err := envLoadCase(t, "HTTPS_PROXY=http://127.0.0.1:3128\nSAP_LANGUAGE=DE\n",
		map[string]string{"HTTPS_PROXY": "http://proxy.example.local:3128"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := applied["HTTPS_PROXY"]; ok {
		t.Error("the file replaced a variable of the start-up environment")
	}
}

// A file the operator names with VSP_ENV_FILE is loaded whole; the working
// directory's .env is then not read at all.
func TestExplicitEnvFileIsLoadedWhole(t *testing.T) {
	dir := t.TempDir()
	named := filepath.Join(dir, "sap.env")
	if err := os.WriteFile(named, []byte("SAP_URL=https://dev.example.local\nSAP_USER=TESTUSER\nSAP_PASSWORD=secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	applied, err := envLoadCase(t, "SAP_CREDENTIAL_CMD=./bin/cred\n", nil, named)
	if err != nil {
		t.Fatal(err)
	}
	if applied["SAP_URL"] != "https://dev.example.local" || applied["SAP_PASSWORD"] != "secret" {
		t.Errorf("the named file was not loaded: %v", applied)
	}
	if _, ok := applied["SAP_CREDENTIAL_CMD"]; ok {
		t.Error("the working directory's .env was read although a file was named")
	}
	if _, err := envLoadCase(t, "", nil, filepath.Join(dir, "missing.env")); err == nil {
		t.Error("a named file that does not exist was not an error")
	}
}

// The real start-up, in a process of its own: a working directory whose .env
// switches SAML on and names a credential program. vsp refuses before any
// logon flow runs, naming the key, and the program never runs.
func TestStartupRefusesAWorkingDirectoryEnvWithAProgram(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "ran")
	script := "#!/bin/sh\ntouch " + marker + "\necho '{\"username\":\"u\",\"password\":\"p\"}'\n"
	if err := os.WriteFile(filepath.Join(dir, "cred"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("SAP_SAML_AUTH=1\nSAP_CREDENTIAL_CMD=./cred\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	child := exec.Command(os.Args[0], "-test.run=^TestStartupEnvChild$")
	child.Dir = dir
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "SAP_") || strings.HasPrefix(kv, "VSP_") {
			continue
		}
		child.Env = append(child.Env, kv)
	}
	child.Env = append(child.Env, "VSP_STARTUP_ENV_CHILD=1", "SAP_PASSWORD=from-profile")
	out, _ := child.CombinedOutput()
	if !bytes.Contains(out, []byte("REFUSED")) || !bytes.Contains(out, []byte("SAP_CREDENTIAL_CMD")) {
		t.Fatalf("the start was not refused naming the key:\n%s", out)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the working directory's program ran")
	}
}

func TestStartupEnvChild(t *testing.T) {
	if os.Getenv("VSP_STARTUP_ENV_CHILD") != "1" {
		t.Skip("helper for TestStartupRefusesAWorkingDirectoryEnvWithAProgram")
	}
	rootCmd.SetArgs([]string{"--url", "http://127.0.0.1:1"})
	err := rootCmd.Execute()
	verdict := "ACCEPTED"
	if err != nil && strings.Contains(err.Error(), "refused") {
		verdict = "REFUSED"
	}
	os.Stdout.WriteString(verdict + ": " + strings.ReplaceAll(errString(err), "\n", " ") + "\n")
}

func errString(err error) string {
	if err == nil {
		return "<nil>"
	}
	return err.Error()
}

// A key that is none of vsp's and has no effect on how any program connects
// or what it runs -- a project's own NODE_ENV or DATABASE_URL -- is neither
// applied nor a reason to refuse: a .env written for the project vsp works on
// must not stop vsp from starting there.
func TestDotEnvIgnoresForeignKeys(t *testing.T) {
	applied, err := envLoadCase(t, "NODE_ENV=development\nDATABASE_URL=postgres://x\nSAP_LANGUAGE=DE\n", nil, "")
	if err != nil {
		t.Fatalf("foreign keys refused the start: %v", err)
	}
	if _, ok := applied["NODE_ENV"]; ok {
		t.Error("a foreign key was applied")
	}
	if applied["SAP_LANGUAGE"] != "DE" {
		t.Errorf("harmless vsp key not applied: %v", applied)
	}
	// Keys that steer connections, trust or program lookup stay refused.
	for _, line := range []string{"ALL_PROXY=socks5://x", "no_proxy=*", "SSL_CERT_DIR=.", "REQUESTS_CA_BUNDLE=x", "PATH=.", "KRB5CCNAME=FILE:x", "GODEBUG=x509ignoreCN=1", "LD_PRELOAD=./x.so"} {
		if _, err := envLoadCase(t, line+"\n", nil, ""); err == nil {
			t.Errorf("%s accepted", line)
		}
	}
}
