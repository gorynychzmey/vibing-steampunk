package vsp

import (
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
		err := cliDebugGate(&systemParams{ReadOnly: tc.readOnly}, "Debug")
		if (err == nil) != tc.want {
			t.Errorf("%+v: got %v", tc, err)
		}
	}
}
