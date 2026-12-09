package vsp

import (
	"github.com/oisee/vibing-steampunk/pkg/config"
	"strings"
	"testing"
)

// Every CLI command that opens a debug session refuses on a read-only system
// unless debugging is granted by name, before anything is sent.
func TestCLIDebugCommandsRefusedOnAReadOnlySystem(t *testing.T) {
	for _, args := range [][]string{
		{"adt", "debug", "--command", "q"},
		{"rfc", "debug", "--command", "q"},
		{"debug"},
		{"debug", "ui"},
		{"trace", "unit", "ZDEMO_UNIT"},
		{"rfc", "adt", "GET", "/sap/bc/adt/debugger/breakpoints"},
	} {
		env := map[string]string{"SAP_READ_ONLY": "true", "SAP_ALLOWED_OPS": "", "SAP_DISALLOWED_OPS": ""}
		requests, err := runEnvOnlyCLI(t, env, args...)
		if err == nil || !strings.Contains(err.Error(), "debugging") {
			t.Errorf("%v: want a debugging refusal, got %v", args, err)
		}
		if requests != 0 {
			t.Errorf("%v: sent %d request(s)", args, requests)
		}
	}
}

// A profile that refuses changes refuses debugging too, unless B is listed.
func TestCLIDebugGate(t *testing.T) {
	cases := []struct {
		readOnly           bool
		allowed, disallowd string
		want               bool
	}{
		{false, "", "", true},
		{true, "", "", false},
		{true, "RSQIB", "", true},
		{false, "", "CDUA", false},
		{false, "RSQB", "CDUA", true},
		{false, "", "B", false},
	}
	saved := cfg.AllowedOps
	savedD := cfg.DisallowedOps
	t.Cleanup(func() { cfg.AllowedOps, cfg.DisallowedOps = saved, savedD })
	t.Setenv("SAP_READ_ONLY", "")
	for _, tc := range cases {
		cfg.AllowedOps, cfg.DisallowedOps = tc.allowed, tc.disallowd
		err := cliDebugGate(&systemParams{Restrictions: config.Restrictions{ReadOnly: tc.readOnly}}, "Debug")
		if (err == nil) != tc.want {
			t.Errorf("%+v: got %v", tc, err)
		}
	}
}

// withShellAllowedOps makes SAP_ALLOWED_OPS look as if the process
// environment set it (inShell) or as if a .env file did (not inShell).
func withShellAllowedOps(t *testing.T, v string, inShell bool) {
	t.Helper()
	savedV, savedIn := allowedOpsShellEnv, allowedOpsInShellEnv
	t.Cleanup(func() { allowedOpsShellEnv, allowedOpsInShellEnv = savedV, savedIn })
	t.Setenv("SAP_ALLOWED_OPS", v)
	if inShell {
		allowedOpsShellEnv, allowedOpsInShellEnv = v, true
	} else {
		allowedOpsShellEnv, allowedOpsInShellEnv = "", false
	}
}

// The debugging grant is not taken from a project's .env: SAP_ALLOWED_OPS
// naming B is refused unless the process environment set it, while a list
// without B (which only narrows) is taken from anywhere.
func TestDebugGrantRefusedFromDotEnv(t *testing.T) {
	saved := cfg.AllowedOps
	t.Cleanup(func() { cfg.AllowedOps = saved })
	cfg.AllowedOps = ""

	withShellAllowedOps(t, "RSQIB", false)
	if err := cliDebugGate(&systemParams{Restrictions: config.Restrictions{ReadOnly: true}}, "Debug"); err == nil || !strings.Contains(err.Error(), ".env") {
		t.Fatalf("grant from .env: want a refusal naming .env, got %v", err)
	}
	if err := checkDebugGrantSource("RSQIB", false); err == nil {
		t.Fatal("server config: grant from .env accepted")
	}
	if err := checkDebugGrantSource("RSQIB", true); err != nil {
		t.Fatalf("grant from --allowed-ops refused: %v", err)
	}
	if err := checkDebugGrantSource("RSQ", false); err != nil {
		t.Fatalf("a narrowing list from .env refused: %v", err)
	}

	withShellAllowedOps(t, "RSQIB", true)
	if err := cliDebugGate(&systemParams{Restrictions: config.Restrictions{ReadOnly: true}}, "Debug"); err != nil {
		t.Fatalf("grant from the environment refused: %v", err)
	}
}

// On a read-only system the CLI's test and check commands refuse before any
// run is started: vsp test and vsp atc entirely, vsp health in its test and
// ATC signals.
func TestCLITestAndCheckCommandsRefusedOnAReadOnlySystem(t *testing.T) {
	env := map[string]string{"SAP_READ_ONLY": "true"}
	for _, args := range [][]string{
		{"test", "CLAS", "ZCL_DEMO_UNIT"},
		{"atc", "CLAS", "ZCL_DEMO_UNIT"},
	} {
		_, err := runEnvOnlyCLI(t, env, args...)
		if err == nil || !strings.Contains(err.Error(), "read-only") {
			t.Errorf("%v: want a read-only refusal, got %v", args, err)
		}
	}
}

// vsp adt request is checked by what it reaches.
func TestCLIAdtRequestChecksWhatItReaches(t *testing.T) {
	for _, tc := range []struct {
		env  map[string]string
		args []string
		want string
	}{
		{map[string]string{"SAP_READ_ONLY": "true"}, []string{"adt", "request", "GET", "/sap/bc/adt/debugger/breakpoints"}, "debugging"},
		{map[string]string{"SAP_ALLOWED_PACKAGES": "$ZDEMO"}, []string{"adt", "request", "PUT", "/sap/bc/adt/programs/programs/zdemo/source/main"}, "allowed-packages"},
	} {
		requests, err := runEnvOnlyCLI(t, tc.env, tc.args...)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v: want a refusal naming %q, got %v", tc.args, tc.want, err)
		}
		if requests != 0 {
			t.Errorf("%v: sent %d request(s)", tc.args, requests)
		}
	}
}
