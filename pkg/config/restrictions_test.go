package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oisee/vibing-steampunk/pkg/adt"
)

func writeSystems(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), ".vsp.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// The operation lists are part of a system's restrictions: every entry point
// that loads the system sees them.
func TestSystemOperationRestrictionsAreLoaded(t *testing.T) {
	path := writeSystems(t, `{"systems":{"devsys":{"url":"https://dev.example.local","user":"TESTUSER",
	  "read_only":true,"disallowed_ops":"CDUAWL","allowed_ops":"RSQ","allowed_packages":["$TMP"],
	  "sysid":"DEV","mode":"focused"}}}`)
	cfg, err := LoadSystemsFromFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sys, err := cfg.GetSystem("devsys")
	if err != nil {
		t.Fatal(err)
	}
	if sys.DisallowedOps != "CDUAWL" || sys.AllowedOps != "RSQ" {
		t.Errorf("operation lists not loaded: disallowed %q allowed %q", sys.DisallowedOps, sys.AllowedOps)
	}
	safety := sys.Restrictions.Safety()
	for _, op := range []adt.OperationType{adt.OpCreate, adt.OpUpdate, adt.OpDelete, adt.OpActivate, adt.OpWorkflow, adt.OpLock} {
		if safety.IsOperationAllowed(op) {
			t.Errorf("op %c allowed by the safety built from the system", op)
		}
	}
	if !safety.ReadOnly || len(safety.AllowedPackages) != 1 {
		t.Errorf("safety lost the other restrictions: %+v", safety)
	}
}

// A key vsp does not know in a system entry is refused rather than ignored: a
// misspelt or newer restriction would otherwise be silently absent.
func TestUnknownSystemKeyIsRefused(t *testing.T) {
	for _, key := range []string{"disalowed_ops", "deny_ops", "readonly", "Read_Only_X"} {
		path := writeSystems(t, `{"systems":{"devsys":{"url":"https://dev.example.local","`+key+`":"CDUA"}}}`)
		_, err := LoadSystemsFromFile(path)
		if err == nil {
			t.Errorf("%s: an unknown key was accepted", key)
			continue
		}
		for _, want := range []string{key, "devsys", path} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%s: error %q does not name %q", key, err, want)
			}
		}
	}
}

// Merging two restriction sets keeps whatever either restricts, and refuses a
// pair of allowlists it cannot intersect.
func TestMergeRestrictions(t *testing.T) {
	a := Restrictions{ReadOnly: true, DisallowedOps: "CD", AllowedOps: "RSQU", AllowedPackages: []string{"Z*"}}
	b := Restrictions{BlockFreeSQL: true, DisallowedOps: "DA", AllowedOps: "RSX", TransportReadOnly: true, AllowedPackages: []string{"z*"}}
	m, err := MergeRestrictions(a, b)
	if err != nil {
		t.Fatal(err)
	}
	if !m.ReadOnly || !m.BlockFreeSQL || !m.TransportReadOnly {
		t.Errorf("a boolean restriction was lost: %+v", m)
	}
	if m.DisallowedOps != "CDA" {
		t.Errorf("disallowed = %q, want CDA", m.DisallowedOps)
	}
	if m.AllowedOps != "RS" {
		t.Errorf("allowed = %q, want the intersection RS", m.AllowedOps)
	}
	if _, err := MergeRestrictions(Restrictions{AllowedPackages: []string{"Z*"}}, Restrictions{AllowedPackages: []string{"Y*"}}); err == nil {
		t.Error("two different package allowlists were merged")
	}
	if _, err := MergeRestrictions(Restrictions{AllowedTransports: []string{"A*"}}, Restrictions{AllowedTransports: []string{"B*"}}); err == nil {
		t.Error("two different transport allowlists were merged")
	}
	// An empty intersection of allowed operations allows nothing, not all.
	m, err = MergeRestrictions(Restrictions{AllowedOps: "R"}, Restrictions{AllowedOps: "S"})
	if err != nil {
		t.Fatal(err)
	}
	s := m.Safety()
	if s.IsOperationAllowed(adt.OpRead) || s.IsOperationAllowed(adt.OpSearch) {
		t.Errorf("an empty intersection allowed operations: %q", m.AllowedOps)
	}
}
