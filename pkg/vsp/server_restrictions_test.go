package vsp

import (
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
