package mcp

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// packageGateADT answers the repository search with the package of each name
// in pkgs and records every other request, so a test can assert that a
// refused call sent nothing beyond the lookup.
func packageGateADT(t *testing.T, pkgs map[string]string) (*httptest.Server, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var sent []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-CSRF-Token", "TOKEN")
		if strings.HasSuffix(r.URL.Path, "/repository/informationsystem/search") {
			name := strings.ToUpper(r.URL.Query().Get("query"))
			typ := r.URL.Query().Get("objectType")
			if typ == "" {
				typ = "PROG/P"
			}
			w.Header().Set("Content-Type", "application/xml")
			if pkg, ok := pkgs[name]; ok {
				fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?><adtcore:objectReferences xmlns:adtcore="http://www.sap.com/adt/core">`+
					`<adtcore:objectReference adtcore:uri="/sap/bc/adt/programs/programs/%s" adtcore:type="%s" adtcore:name="%s" adtcore:packageName="%s"/>`+
					`</adtcore:objectReferences>`, strings.ToLower(name), typ, name, pkg)
				return
			}
			fmt.Fprint(w, `<?xml version="1.0" encoding="UTF-8"?><adtcore:objectReferences xmlns:adtcore="http://www.sap.com/adt/core"/>`)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/discovery") {
			w.WriteHeader(http.StatusOK)
			return
		}
		mu.Lock()
		sent = append(sent, r.Method+" "+r.URL.RequestURI())
		mu.Unlock()
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(srv.Close)
	return srv, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), sent...)
	}
}

func packageGateServer(t *testing.T, base string, cfg func(*Config)) *Server {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	c := &Config{BaseURL: base, Username: "u", Password: "p", Client: "001", Language: "EN",
		AllowedPackages: []string{"$ZDEMO"}, EnableTransports: true}
	if cfg != nil {
		cfg(c)
	}
	return NewServer(c)
}

var routeGatePackages = map[string]string{"ZDEMO_IN": "$ZDEMO", "ZDEMO_OUT": "ZOTHER_PKG"}

// LOCK, UNLOCK and ACTIVATE through SAP(action="edit") refuse a dotted
// reference and an object outside the allowlist, and send nothing.
func TestEditRoutes_RefuseDottedAndForeignObjects(t *testing.T) {
	srv, sent := packageGateADT(t, routeGatePackages)
	s := packageGateServer(t, srv.URL, nil)
	ctx := context.Background()
	calls := []map[string]any{
		{"action": "edit", "target": "LOCK", "params": map[string]any{"object_url": "/sap/bc/adt/programs/programs/zdemo_in/includes/../../zdemo_out"}},
		{"action": "edit", "target": "LOCK", "params": map[string]any{"object_url": "/sap/bc/adt/programs/programs/zdemo_out"}},
		{"action": "edit", "target": "LOCK", "params": map[string]any{"object_url": "/sap/bc/adt/programs/programs/zdemo_out", "access_mode": "READ"}},
		{"action": "edit", "target": "UNLOCK", "params": map[string]any{"object_url": "/sap/bc/adt/programs/programs/zdemo_in/%2e%2e/zdemo_out", "lock_handle": "H"}},
		{"action": "edit", "target": "ACTIVATE", "params": map[string]any{"object_url": "/sap/bc/adt/programs/programs/zdemo_out", "object_name": "ZDEMO_OUT"}},
		{"action": "edit", "target": "ACTIVATE", "params": map[string]any{"object_url": "/sap/bc/adt/programs/programs/zdemo_in/includes/../../zdemo_out", "object_name": "ZDEMO_OUT"}},
	}
	for _, args := range calls {
		res, err := s.handleUniversalTool(ctx, newRequest(args))
		if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		if !res.IsError {
			t.Errorf("%v: accepted: %s", args, uploadResultText(res))
		}
	}
	if got := sent(); len(got) != 0 {
		t.Errorf("refused edits sent %v", got)
	}
}

// SetTextElements checks the program's package before it connects anything.
func TestSetTextElements_RefusesAForeignProgram(t *testing.T) {
	srv, sent := packageGateADT(t, routeGatePackages)
	s := packageGateServer(t, srv.URL, nil)
	res, err := s.handleSetTextElements(context.Background(), newRequest(map[string]any{
		"program": "ZDEMO_OUT", "text_symbols": `{"001":"x"}`,
	}))
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError || !strings.Contains(uploadResultText(res), "ZOTHER_PKG") {
		t.Errorf("want a package refusal, got %s", uploadResultText(res))
	}
	if got := sent(); len(got) != 0 {
		t.Errorf("refused text write sent %v", got)
	}
}

// Entry operations on a request check each object's package before the
// function bridge is dialled.
func TestTransportEntryRoutes_RefuseForeignObjects(t *testing.T) {
	srv, sent := packageGateADT(t, routeGatePackages)
	s := packageGateServer(t, srv.URL, nil)
	ctx := context.Background()
	for _, p := range []map[string]any{
		{"type": "add_transport_object", "transport": "A4HK900001", "objects": []any{"R3TR PROG ZDEMO_IN", "R3TR PROG ZDEMO_OUT"}},
		{"type": "move_transport_object", "object": "LIMU REPS ZDEMO_OUT", "from": "A4HK900001", "to": "A4HK900002"},
		{"type": "remove_transport_object", "transport": "A4HK900001", "object": "R3TR PROG ZDEMO_OUT"},
	} {
		res, err := s.handleUniversalTool(ctx, newRequest(map[string]any{"action": "system", "params": p}))
		if err != nil {
			t.Fatal(err)
		}
		if !res.IsError || !strings.Contains(uploadResultText(res), "ZOTHER_PKG") {
			t.Errorf("%v: want a package refusal, got %s", p["type"], uploadResultText(res))
		}
	}
	if got := sent(); len(got) != 0 {
		t.Errorf("refused entry operations sent %v", got)
	}
}

// The ZADT_VSP install never widens the allowlist with a package the caller
// names: a wildcard is refused, and a named package must be allowed already.
func TestInstallZADTVSP_DoesNotWidenTheAllowlist(t *testing.T) {
	srv, sent := packageGateADT(t, routeGatePackages)
	s := packageGateServer(t, srv.URL, nil)
	for _, pkg := range []string{"$*", "$Z*", "$ZOTHER"} {
		res, err := s.handleInstallZADTVSP(context.Background(), newRequest(map[string]any{"package": pkg}))
		if err != nil {
			t.Fatal(err)
		}
		if !res.IsError {
			t.Errorf("install into %q accepted: %s", pkg, uploadResultText(res))
		}
	}
	if got := s.adtClient.Safety().AllowedPackages; len(got) != 1 || got[0] != "$ZDEMO" {
		t.Errorf("allowlist changed: %v", got)
	}
	if got := sent(); len(got) != 0 {
		t.Errorf("refused installs sent %v", got)
	}
}
