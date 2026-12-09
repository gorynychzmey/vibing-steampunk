package mcp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// A request number that starts with an allowed prefix and goes on with path,
// query or encoded syntax is refused by its format on every transport action
// that names one, and nothing reaches the server.
func TestTransportActions_RefuseMalformedNumbers(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-CSRF-Token", "TOKEN")
		if strings.Contains(r.URL.Path, "/cts/") {
			mu.Lock()
			seen = append(seen, r.Method+" "+r.URL.RequestURI())
			mu.Unlock()
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	s := NewServer(&Config{
		BaseURL: ts.URL, Username: "u", Password: "p", Client: "001", Language: "EN",
		EnableTransports: true, AllowedTransports: []string{"A4HK*"},
	})
	values := []string{
		"A4HK900001/../B5XK900002",
		"a4hk900001/./b5xk900002",
		"A4HK900001%2F..%2FB5XK900002",
		"A4HK900001?_action=x",
	}
	for _, typ := range []string{"get_transport", "release_transport", "delete_transport"} {
		for _, v := range values {
			res, err := s.handleUniversalTool(context.Background(), newRequest(map[string]any{
				"action": "system", "params": map[string]any{"type": typ, "transport": v},
			}))
			if err != nil {
				t.Fatalf("%s %q: %v", typ, v, err)
			}
			if !res.IsError || !strings.Contains(uploadResultText(res), "is not <SID>K") {
				t.Errorf("%s %q: want a format refusal, got %s", typ, v, uploadResultText(res))
			}
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 0 {
		t.Fatalf("malformed request numbers reached the server: %v", seen)
	}
}
