package adt

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestValidateTransportNumber(t *testing.T) {
	good := []string{"A4HK900001", "a4hk900001", " DEVK9A0ZSA ", "S4DK9A0ZSA"}
	for _, n := range good {
		if err := ValidateTransportNumber(n); err != nil {
			t.Errorf("ValidateTransportNumber(%q) = %v, want nil", n, err)
		}
	}
	bad := []string{
		"", "A4HK90000", "A4HK9000011", "A4HX900001",
		"A4HK900001/../A4HK900002", "A4HK900001/x", "A4HK90000.",
		"A4HK900001?x=1", "A4HK900001#f", "A4HK%2e%2e01", "A4HK900001%2F",
		"A4HK9000\\1", "A4H-900001", "TR-EXAMPLE",
	}
	for _, n := range bad {
		if err := ValidateTransportNumber(n); err == nil {
			t.Errorf("ValidateTransportNumber(%q) = nil, want an error", n)
		}
	}
}

// An allowlist entry with a wildcard covers request-number characters only: a
// value that starts with an allowed prefix and goes on with path syntax is
// refused by its format before the allowlist is consulted.
func TestCheckTransport_PrefixDoesNotAdmitPathSyntax(t *testing.T) {
	s := SafetyConfig{EnableTransports: true, AllowedTransports: []string{"A4HK*"}}
	for _, write := range []bool{true, false} {
		for _, n := range []string{
			"A4HK900001/../B5XK900002",
			"a4hk900001/./b5xk900002",
			"A4HK900001%2F..%2FB5XK900002",
			"A4HK900001?_action=x",
			"A4HK",
		} {
			err := s.CheckTransport(n, "ReleaseTransport", write)
			if err == nil {
				t.Errorf("CheckTransport(%q, write=%v) = nil, want refusal", n, write)
			}
		}
		if err := s.CheckTransport("A4HK900001", "ReleaseTransport", write); err != nil {
			t.Errorf("CheckTransport(valid, write=%v) = %v", write, err)
		}
		if err := s.CheckTransport("B5XK900002", "ReleaseTransport", write); err == nil {
			t.Errorf("CheckTransport(other SID, write=%v) = nil, want refusal", write)
		}
	}
	// The list sentinels keep working.
	for _, n := range []string{"", "*"} {
		if err := s.CheckTransport(n, "ListTransports", false); err != nil {
			t.Errorf("CheckTransport(%q) = %v", n, err)
		}
	}
}

func TestCheckTransportableEdit_RejectsMalformedNumber(t *testing.T) {
	s := SafetyConfig{AllowTransportableEdits: true}
	if err := s.CheckTransportableEdit("A4HK900001&corrNr=B5XK900002", "EditSource"); err == nil {
		t.Error("malformed corrNr accepted")
	}
	if err := s.CheckTransportableEdit("a4hk900001", "EditSource"); err != nil {
		t.Errorf("valid lower-case corrNr refused: %v", err)
	}
}

// An allowlist entry that is not a request number or a prefix of one followed
// by '*' never matches: it cannot be used to widen the list with path syntax.
func TestTransportAllowlist_EntryFormat(t *testing.T) {
	for _, entry := range []string{"A4HK*/..", "A4HK?", "A4H*K", "A4HK9000*1"} {
		s := SafetyConfig{EnableTransports: true, AllowedTransports: []string{entry}}
		if err := s.CheckTransport("A4HK900001", "GetTransport", false); err == nil {
			t.Errorf("entry %q admitted A4HK900001", entry)
		}
	}
	for _, entry := range []string{"*", "A4HK*", "a4hk900001", "A4HK9*"} {
		s := SafetyConfig{EnableTransports: true, AllowedTransports: []string{entry}}
		if err := s.CheckTransport("A4HK900001", "GetTransport", false); err != nil {
			t.Errorf("entry %q refused A4HK900001: %v", entry, err)
		}
	}
}

// Every transport operation that puts the request number into a URL path
// refuses a malformed number before anything is sent, whichever allowlist is
// configured, and escapes the number it does send.
func TestTransportPathOperations_RefuseMalformedNumber(t *testing.T) {
	var mu sync.Mutex
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-CSRF-Token", "TOKEN")
		if strings.Contains(r.URL.Path, "/cts/") {
			mu.Lock()
			paths = append(paths, r.Method+" "+r.URL.EscapedPath())
			mu.Unlock()
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	ctx := context.Background()
	for _, allowed := range [][]string{nil, {"A4HK*"}} {
		cfg := NewConfig(srv.URL, "TESTUSER", "secret", WithEnableTransports())
		cfg.Safety.AllowedTransports = allowed
		c := NewClientWithTransport(cfg, NewTransport(cfg))
		for _, n := range []string{"A4HK900001/../B5XK900002", "A4HK900001%2F..%2FB5XK900002", "A4HK900001?x=y", "A4HK90000"} {
			if _, err := c.GetTransport(ctx, n); err == nil {
				t.Errorf("GetTransport(%q) accepted", n)
			}
			if err := c.ReleaseTransportV2(ctx, n, ReleaseTransportOptions{}); err == nil {
				t.Errorf("ReleaseTransportV2(%q) accepted", n)
			}
			if _, err := c.ReleaseTransport(ctx, n, false); err == nil {
				t.Errorf("ReleaseTransport(%q) accepted", n)
			}
			if err := c.DeleteTransport(ctx, n); err == nil {
				t.Errorf("DeleteTransport(%q) accepted", n)
			}
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(paths) != 0 {
		t.Fatalf("malformed numbers reached the server: %v", paths)
	}
}

// The legacy release entry point honours the allowlist and --read-only like
// the others.
func TestReleaseTransport_Legacy_HonoursPolicy(t *testing.T) {
	cfg := NewConfig("http://127.0.0.1:1", "TESTUSER", "secret", WithEnableTransports())
	cfg.Safety.AllowedTransports = []string{"A4HK*"}
	c := NewClientWithTransport(cfg, NewTransport(cfg))
	if _, err := c.ReleaseTransport(context.Background(), "B5XK900002", false); err == nil ||
		!strings.Contains(err.Error(), "blocked") {
		t.Errorf("foreign request: want allowlist refusal, got %v", err)
	}
	cfg.Safety.AllowedTransports = nil
	cfg.Safety.ReadOnly = true
	if _, err := c.ReleaseTransport(context.Background(), "A4HK900001", false); err == nil ||
		!strings.Contains(err.Error(), "read-only") {
		t.Errorf("read-only: want refusal, got %v", err)
	}
}
