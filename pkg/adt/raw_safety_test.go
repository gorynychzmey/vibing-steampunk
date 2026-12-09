package adt

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// A raw request that may write names a path, not an object: it is refused
// wherever a restriction could apply to it, and a read is never refused.
func TestCheckRawWrite(t *testing.T) {
	restricted := map[string]SafetyConfig{
		"read-only":         {ReadOnly: true},
		"disallowed D":      {DisallowedOps: "D"},
		"disallowed L":      {DisallowedOps: "L"},
		"allowed RSQ":       {AllowedOps: "RSQ"},
		"allowed packages":  {AllowedPackages: []string{"$TMP"}},
		"transport ro":      {TransportReadOnly: true},
		"transport allowed": {EnableTransports: true, AllowedTransports: []string{"TR*"}},
	}
	for name, s := range restricted {
		for _, m := range []string{"PUT", "post", "DELETE", "PATCH", "LOCK"} {
			if err := s.CheckRawWrite(m, "/sap/bc/adt/programs/programs/zdemo/source/main"); err == nil || !strings.Contains(err.Error(), "blocked by safety configuration") {
				t.Errorf("%s: raw %s was not refused: %v", name, m, err)
			}
		}
		for _, m := range []string{"GET", "head", "OPTIONS"} {
			if err := s.CheckRawWrite(m, "/sap/bc/adt/discovery"); err != nil {
				t.Errorf("%s: raw %s was refused: %v", name, m, err)
			}
		}
	}

	open := UnrestrictedSafetyConfig()
	if err := open.CheckRawWrite("PUT", "/sap/bc/adt/programs/programs/zdemo/source/main"); err != nil {
		t.Errorf("an unrestricted client refused a raw write: %v", err)
	}
	// The transport organizer still needs the transport opt-in, however the
	// path is spelt.
	for _, p := range []string{"/sap/bc/adt/cts/transportrequests", "/sap/bc/adt/%63ts/transportrequests", "/sap/bc/adt/x/../cts/requests"} {
		if err := open.CheckRawWrite("POST", p); err == nil {
			t.Errorf("a raw transport write without the opt-in was allowed: %s", p)
		}
	}
	// A path that merely contains the letters is not the organizer.
	for _, p := range []string{"/sap/bc/adt/repository/informationsystem/objectstructure", "/sap/bc/adt/projects/x"} {
		if err := open.CheckRawWrite("POST", p); err != nil {
			t.Errorf("%s was taken for a transport path: %v", p, err)
		}
	}
	open.EnableTransports = true
	if err := open.CheckRawWrite("POST", "/sap/bc/adt/cts/transportrequests"); err != nil {
		t.Errorf("a raw transport write with the opt-in was refused: %v", err)
	}
}

// RawRequest applies the check before anything is sent.
func TestRawRequestRefusesWritesBeforeSending(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Method)
		mu.Unlock()
		w.Header().Set("x-csrf-token", "AbCdEfGhIjKlMnOpQrStUv==")
	}))
	defer srv.Close()
	c := NewClient(srv.URL, "TESTUSER", "x", WithSafety(SafetyConfig{DisallowedOps: "D"}))
	if _, err := c.RawRequest(context.Background(), "DELETE", "/sap/bc/adt/programs/programs/zdemo", nil, "", "", nil, false); err == nil {
		t.Fatal("a raw DELETE passed a client that disallows deletes")
	}
	if _, err := c.RawRequest(context.Background(), "PUT", "/sap/bc/adt/programs/programs/zdemo/source/main", nil, "", "", nil, false); err == nil {
		t.Fatal("a raw PUT passed a client that disallows deletes: it cannot be told apart")
	}
	mu.Lock()
	defer mu.Unlock()
	for _, m := range seen {
		if m != "GET" && m != "HEAD" {
			t.Errorf("a refused raw write was sent: %v", seen)
		}
	}
}
