package vsp

import (
	"bytes"
	"strings"
	"testing"

	"github.com/oisee/vibing-steampunk/internal/mcp"
)

// The start-up line says where the logon goes: through which proxy, whether
// certificates are checked, and which files the settings came from.
func TestStartupLineNamesProxyTLSAndSources(t *testing.T) {
	var buf bytes.Buffer
	c := &mcp.Config{BaseURL: "https://sap.example.local:44300", InsecureSkipVerify: true}
	logServerConnection(&buf, c, connectionFacts{
		proxy: "http://127.0.0.1:3128", proxyVar: "HTTPS_PROXY", insecureSource: "SAP_INSECURE",
		envFile: "/work/sap.env (VSP_ENV_FILE: HTTPS_PROXY, SAP_INSECURE)", systemsFile: "/home/u/.vsp.json",
	})
	out := buf.String()
	for _, want := range []string{"proxy http://127.0.0.1:3128 (HTTPS_PROXY)", "certificate verification OFF (SAP_INSECURE)",
		"/work/sap.env", "/home/u/.vsp.json"} {
		if !strings.Contains(out, want) {
			t.Errorf("start-up line does not say %q:\n%s", want, out)
		}
	}

	buf.Reset()
	logServerConnection(&buf, &mcp.Config{BaseURL: "https://sap.example.local"}, connectionFacts{})
	out = buf.String()
	for _, want := range []string{"no proxy", "certificate verification on", "environment file none", "systems file none"} {
		if !strings.Contains(out, want) {
			t.Errorf("start-up line does not say %q:\n%s", want, out)
		}
	}
}
