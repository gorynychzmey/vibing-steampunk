package adt

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// A raw request is checked by what it reaches, not only by its method: the
// debugger needs B, ABAP Unit and ATC runs need T, a lock or unlock needs L
// and an activation A; a write under a package allowlist is refused, since
// its package cannot be checked.
func TestRawRequest_ChecksWhatItReaches(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name         string
		safety       SafetyConfig
		method, path string
		query        url.Values
		wantRefusal  string
	}{
		{"debugger GET without the grant", SafetyConfig{ReadOnly: true}, http.MethodGet, "/sap/bc/adt/debugger/breakpoints", nil, "debugging"},
		{"debugger POST on a no-change profile", SafetyConfig{DisallowedOps: "CDUAWLT", AllowedOps: ""}, http.MethodPost, "/sap/bc/adt/debugger/listeners", nil, "debugging"},
		{"unit run with T disallowed", SafetyConfig{DisallowedOps: "T"}, http.MethodPost, "/sap/bc/adt/abapunit/testruns", nil, "type T"},
		{"ATC run with T disallowed", SafetyConfig{DisallowedOps: "T"}, http.MethodPost, "/sap/bc/adt/atc/runs", nil, "type T"},
		{"lock with L disallowed", SafetyConfig{DisallowedOps: "L"}, http.MethodPost, "/sap/bc/adt/programs/programs/zdemo", url.Values{"_action": {"LOCK"}}, "type L"},
		{"activation with A disallowed", SafetyConfig{DisallowedOps: "A"}, http.MethodPost, "/sap/bc/adt/activation", nil, "type A"},
		{"write under an allowlist", SafetyConfig{AllowedPackages: []string{"$ZDEMO"}}, http.MethodPut, "/sap/bc/adt/programs/programs/zdemo/source/main", nil, "allowed-packages"},
	}
	for _, tc := range cases {
		c, mock := readOnlyMockClient(false)
		c.config.Safety = tc.safety
		_, err := c.RawRequest(ctx, tc.method, tc.path, tc.query, "", "", nil, false)
		if err == nil || !strings.Contains(err.Error(), tc.wantRefusal) {
			t.Errorf("%s: want a refusal naming %q, got %v", tc.name, tc.wantRefusal, err)
		}
		if len(mock.requests) != 0 {
			t.Errorf("%s: sent %d request(s)", tc.name, len(mock.requests))
		}
	}
	// A plain read still goes through under an allowlist.
	c, mock := readOnlyMockClient(false)
	c.config.Safety = SafetyConfig{AllowedPackages: []string{"$ZDEMO"}}
	_, _ = c.RawRequest(ctx, http.MethodGet, "/sap/bc/adt/programs/programs/zdemo", nil, "", "", nil, false)
	if len(mock.requests) == 0 {
		t.Error("a read did not reach the system")
	}
}

// The check does not change the query the caller passes.
func TestRawRequest_LeavesTheCallersQueryAlone(t *testing.T) {
	c, _ := readOnlyMockClient(false)
	q := url.Values{"a": {"1"}}
	_, _ = c.RawRequest(context.Background(), http.MethodGet, "/sap/bc/adt/discovery?b=2", q, "", "", nil, false)
	if len(q) != 1 || q.Get("a") != "1" {
		t.Errorf("caller's query changed: %v", q)
	}
}
