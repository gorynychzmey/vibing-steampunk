package vsp

import (
	"os"
	"strings"
	"testing"

	"github.com/oisee/vibing-steampunk/internal/mcp"
	"github.com/oisee/vibing-steampunk/pkg/adt"
	"github.com/oisee/vibing-steampunk/pkg/config"
)

// The MCP server started for a named system applies that system's
// restrictions on top of its flags, as every CLI subcommand does: the
// restriction set is the system's, whichever front end loads it.
func TestServerAppliesTheNamedSystemsRestrictions(t *testing.T) {
	systems := &config.SystemsConfig{Systems: map[string]config.SystemConfig{
		"devsys": {URL: "https://dev.example.local", Restrictions: config.Restrictions{
			ReadOnly: true, DisallowedOps: "CDUAWL", AllowedPackages: []string{"$TMP"}, BlockFreeSQL: true,
		}},
	}}
	c := &mcp.Config{SystemName: "devsys", DisallowedOps: "X", EnableTransports: true}
	if err := applySystemRestrictions(c, systems); err != nil {
		t.Fatal(err)
	}
	if !c.ReadOnly || !c.BlockFreeSQL || c.DisallowedOps != "XCDUAWL" || strings.Join(c.AllowedPackages, ",") != "$TMP" {
		t.Errorf("the system's restrictions were not applied: %+v", c)
	}
	if !c.EnableTransports {
		t.Error("a permission given by flag was dropped")
	}
	s := c.Restrictions().Safety()
	if err := s.CheckOperation(adt.OpLock, "LockObject"); err == nil {
		t.Error("a lock passed the server's safety on a system that disallows it")
	}

	// Two package allowlists cannot be combined: refuse to start.
	c = &mcp.Config{SystemName: "devsys", AllowedPackages: []string{"Z*"}}
	if err := applySystemRestrictions(c, systems); err == nil {
		t.Error("two different package allowlists were accepted")
	}

	// No named system, or a name not in the file: nothing to apply.
	c = &mcp.Config{}
	if err := applySystemRestrictions(c, systems); err != nil || c.ReadOnly {
		t.Errorf("an unnamed server took restrictions: %v %+v", err, c)
	}
}

// The server refuses to start when a systems file exists but cannot be
// loaded, named system or not: the default system's pin and the tool
// settings would otherwise be dropped behind a warning.
func TestServerRefusesAnUnreadableSystemsFile(t *testing.T) {
	isolateServer(t)
	if err := os.WriteFile(".vsp.json", []byte(`{"default":"devsys","systems":{"devsys":{"url":"https://dev.example.local","expect":"DEV.001/TESTUSER","disalowed_ops":"CDUA"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	rootCmd.SetArgs([]string{"--url", "http://127.0.0.1:1", "--user", "TESTUSER", "--password", "x"})
	err := rootCmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "disalowed_ops") {
		t.Fatalf("want a refusal naming the bad key, got %v", err)
	}
}
