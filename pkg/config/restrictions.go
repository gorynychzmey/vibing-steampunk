package config

import (
	"fmt"
	"slices"
	"strings"

	"github.com/oisee/vibing-steampunk/pkg/adt"
)

// Restrictions is the one set of safety settings of a system. A system entry
// of .vsp.json carries it (the fields are part of the entry, not a nested
// object), and every entry point builds its adt.SafetyConfig from it through
// Safety, so a setting cannot exist on one path and be missing on another.
type Restrictions struct {
	ReadOnly      bool   `json:"read_only,omitempty"`
	BlockFreeSQL  bool   `json:"block_free_sql,omitempty"`
	AllowedOps    string `json:"allowed_ops,omitempty"`    // whitelist of operation types (adt.OperationType letters)
	DisallowedOps string `json:"disallowed_ops,omitempty"` // blacklist; wins over AllowedOps

	AllowedPackages []string `json:"allowed_packages,omitempty"`

	// Transport safety, per system. These exist here and not only as server
	// flags because the command line has no other way to reach them: the flags
	// belong to the root command, which is the MCP server, so a subcommand that
	// tried to pass one was told the flag does not exist. Without these fields
	// `vsp transport list` could never succeed, whatever the caller typed.
	EnableTransports        bool     `json:"enable_transports,omitempty"`
	TransportReadOnly       bool     `json:"transport_read_only,omitempty"`
	AllowedTransports       []string `json:"allowed_transports,omitempty"`
	AllowTransportableEdits bool     `json:"allow_transportable_edits,omitempty"`
	TransportChoice         string   `json:"transport_choice,omitempty"` // auto (default) or off
}

// noOps is an AllowedOps value no operation letter matches: the intersection
// of two allowlists that share nothing allows nothing (an empty AllowedOps
// would allow everything).
const noOps = "-"

// Safety is the adt.SafetyConfig these restrictions describe.
func (r Restrictions) Safety() adt.SafetyConfig {
	s := adt.UnrestrictedSafetyConfig()
	s.ReadOnly = r.ReadOnly
	s.BlockFreeSQL = r.BlockFreeSQL
	s.AllowedOps = strings.ToUpper(strings.TrimSpace(r.AllowedOps))
	s.DisallowedOps = strings.ToUpper(strings.TrimSpace(r.DisallowedOps))
	s.AllowedPackages = slices.Clone(r.AllowedPackages)
	s.EnableTransports = r.EnableTransports
	s.TransportReadOnly = r.TransportReadOnly
	s.AllowedTransports = slices.Clone(r.AllowedTransports)
	s.AllowTransportableEdits = r.AllowTransportableEdits
	s.TransportChoice = r.TransportChoice
	return s
}

// MergeRestrictions combines two sets of restrictions, keeping whatever either
// restricts: a boolean restriction holds if either sets it, the disallowed
// operations are the union and the allowed ones the intersection. Two
// different package or transport allowlists cannot be intersected as
// patterns, so they are an error rather than a guess. The permissions
// (EnableTransports, AllowTransportableEdits, TransportChoice) are taken from
// a, the caller's authoritative source.
func MergeRestrictions(a, b Restrictions) (Restrictions, error) {
	m := a
	m.ReadOnly = a.ReadOnly || b.ReadOnly
	m.BlockFreeSQL = a.BlockFreeSQL || b.BlockFreeSQL
	m.TransportReadOnly = a.TransportReadOnly || b.TransportReadOnly
	m.DisallowedOps = unionOps(a.DisallowedOps, b.DisallowedOps)
	m.AllowedOps = intersectOps(a.AllowedOps, b.AllowedOps)
	var err error
	if m.AllowedPackages, err = mergeAllowlist("allowed_packages", a.AllowedPackages, b.AllowedPackages); err != nil {
		return Restrictions{}, err
	}
	if m.AllowedTransports, err = mergeAllowlist("allowed_transports", a.AllowedTransports, b.AllowedTransports); err != nil {
		return Restrictions{}, err
	}
	return m, nil
}

func unionOps(a, b string) string {
	out := ""
	for _, r := range strings.ToUpper(a + b) {
		if r != ' ' && !strings.ContainsRune(out, r) {
			out += string(r)
		}
	}
	return out
}

func intersectOps(a, b string) string {
	a, b = strings.ToUpper(strings.TrimSpace(a)), strings.ToUpper(strings.TrimSpace(b))
	switch {
	case a == "":
		return b
	case b == "":
		return a
	}
	out := ""
	for _, r := range a {
		if strings.ContainsRune(b, r) && !strings.ContainsRune(out, r) {
			out += string(r)
		}
	}
	if out == "" {
		return noOps
	}
	return out
}

func mergeAllowlist(key string, a, b []string) ([]string, error) {
	switch {
	case len(a) == 0:
		return slices.Clone(b), nil
	case len(b) == 0:
		return slices.Clone(a), nil
	}
	norm := func(l []string) []string {
		out := make([]string, 0, len(l))
		for _, v := range l {
			if v = strings.ToUpper(strings.TrimSpace(v)); v != "" {
				out = append(out, v)
			}
		}
		slices.Sort(out)
		return slices.Compact(out)
	}
	if !slices.Equal(norm(a), norm(b)) {
		return nil, fmt.Errorf("%s is set twice, as %v and as %v: two allowlists cannot be combined safely; set one", key, a, b)
	}
	return slices.Clone(a), nil
}
