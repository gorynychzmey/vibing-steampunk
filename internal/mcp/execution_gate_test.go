package mcp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// On a profile that refuses changes by its operation list (not --read-only),
// test and check runs and every debugging route are refused, and nothing
// that runs code or opens a debug session reaches the system.
func TestExecutionAndDebugRoutes_RefusedByTheOperationList(t *testing.T) {
	var mu sync.Mutex
	var sent []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-CSRF-Token", "TOKEN")
		p := r.URL.Path
		if strings.Contains(p, "/aunit/") || strings.Contains(p, "/atc/") || strings.Contains(p, "/debugger") ||
			strings.Contains(p, "/amdp/") || r.Header.Get("Upgrade") != "" {
			mu.Lock()
			sent = append(sent, r.Method+" "+r.URL.RequestURI())
			mu.Unlock()
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	t.Setenv("HOME", t.TempDir())

	s := NewServer(&Config{BaseURL: srv.URL, Username: "u", Password: "p", Client: "001", Language: "EN",
		DisallowedOps: "CDUAWLT"})
	obj := "/sap/bc/adt/oo/classes/zcl_demo_unit"
	calls := []map[string]any{
		{"action": "test", "params": map[string]any{"object_url": obj}},
		{"action": "test", "params": map[string]any{"object_url": obj, "include_dangerous": true}},
		{"action": "test", "params": map[string]any{"type": "atc", "object_url": obj}},
		{"action": "read", "target": "COVERAGE ZCL_DEMO_UNIT"},
		{"action": "debug", "target": "SET_BREAKPOINT", "params": map[string]any{"object": "ZCL_DEMO_UNIT", "line": 10}},
		{"action": "debug", "target": "GET_BREAKPOINTS"},
		{"action": "debug", "target": "LISTEN", "params": map[string]any{"user": "OTHERUSER", "timeout": 1}},
		{"action": "debug", "target": "ATTACH", "params": map[string]any{"debuggee_id": "X"}},
		{"action": "debug", "target": "STEP", "params": map[string]any{"step_type": "stepInto"}},
		{"action": "debug", "target": "GET_STACK"},
		{"action": "debug", "target": "GET_VARIABLES"},
		{"action": "debug", "target": "AMDP_START", "params": map[string]any{"user": "OTHERUSER"}},
		{"action": "debug", "target": "AMDP_SET_BREAKPOINT", "params": map[string]any{"proc_name": "X", "line": 1}},
		{"action": "debug", "target": "AMDP_ADT_START", "params": map[string]any{"user": "OTHERUSER"}},
	}
	for _, args := range calls {
		res, err := s.handleUniversalTool(context.Background(), newRequest(args))
		if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		text := uploadResultText(res)
		if !res.IsError || !strings.Contains(text, "blocked by safety configuration") {
			t.Errorf("%v: want a safety refusal, got %s", args, text)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(sent) != 0 {
		t.Errorf("refused calls reached the system: %v", sent)
	}
}

// Debugging granted by name opens the route again on such a profile.
func TestDebugRoutes_GrantedByName(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := NewServer(&Config{BaseURL: "http://127.0.0.1:1", Username: "u", Password: "p", Client: "001", Language: "EN",
		DisallowedOps: "CDUAWLT", AllowedOps: "RSQIB"})
	if err := s.checkDebug("Debugger"); err != nil {
		t.Fatalf("granted debugging refused: %v", err)
	}
	s = NewServer(&Config{BaseURL: "http://127.0.0.1:1", Username: "u", Password: "p", Client: "001", Language: "EN", ReadOnly: true})
	if err := s.checkDebug("Debugger"); err == nil {
		t.Fatal("debugging allowed under --read-only without a grant")
	}
}
