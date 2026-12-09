package vsp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/oisee/vibing-steampunk/pkg/adt"
	"github.com/oisee/vibing-steampunk/pkg/saprfc"
)

// formRequest is a POST carrying body parameters, as the page sends them.
func formRequest(t *testing.T, path, body string) *http.Request {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return r
}

var debugUIRoutes = []string{"/api/state", "/api/bp", "/api/sys", "/api/listen", "/api/run", "/api/step", "/api/source", "/api/detach"}

// guardedUI is the UI's real handler, bound (on paper) to port 7799, over a
// debugger whose every ADT request is recorded.
func guardedUI(t *testing.T, safety adt.SafetyConfig) (http.Handler, *debugUIServer, *debugUIGuard, *recordingADT) {
	t.Helper()
	fake := &recordingADT{}
	srv := &debugUIServer{
		dbg:    saprfc.NewADTDebugger(fake, "TESTUSER"),
		dest:   saprfc.Params{Host: "127.0.0.1", Port: 1, Client: "001", User: "TESTUSER"},
		user:   "TESTUSER",
		target: "ZORIGINAL",
		line:   1,
		safety: safety,
	}
	g, err := newDebugUIGuard(7799)
	if err != nil {
		t.Fatal(err)
	}
	return newDebugUIHandler(srv, g), srv, g, fake
}

func serve(h http.Handler, r *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

// Every API route refuses a request that a foreign page, a rebound host
// name, a plain link or a caller without the token could send, and none of
// them reaches the debug session or changes the UI's fields.
func TestDebugUIGuardRefusesForeignRequests(t *testing.T) {
	h, srv, g, fake := guardedUI(t, adt.UnrestrictedSafetyConfig())
	const body = "object=ZFOREIGN&line=7&on=true&type=into&seconds=1"
	cases := []struct {
		name   string
		req    func(path string) *http.Request
		status int
	}{
		{"cross-origin", func(p string) *http.Request {
			r := formRequest(t, p, body)
			r.Host = "127.0.0.1:7799"
			r.Header.Set("Origin", "http://other-site.example")
			r.Header.Set(debugUITokenHeader, g.token)
			return r
		}, http.StatusForbidden},
		{"no Origin", func(p string) *http.Request {
			r := formRequest(t, p, body)
			r.Host = "127.0.0.1:7799"
			r.Header.Set(debugUITokenHeader, g.token)
			return r
		}, http.StatusForbidden},
		{"rebound Host", func(p string) *http.Request {
			r := formRequest(t, p, body)
			r.Host = "rebind.example:7799"
			r.Header.Set("Origin", "http://rebind.example:7799")
			r.Header.Set(debugUITokenHeader, g.token)
			return r
		}, http.StatusMisdirectedRequest},
		{"no token", func(p string) *http.Request {
			r := formRequest(t, p, body)
			r.Host = "127.0.0.1:7799"
			r.Header.Set("Origin", "http://127.0.0.1:7799")
			return r
		}, http.StatusUnauthorized},
		{"wrong token", func(p string) *http.Request {
			r := formRequest(t, p, body)
			r.Host = "127.0.0.1:7799"
			r.Header.Set("Origin", "http://127.0.0.1:7799")
			r.Header.Set(debugUITokenHeader, strings.Repeat("0", 64))
			return r
		}, http.StatusUnauthorized},
		{"GET with query", func(p string) *http.Request {
			r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, p+"?"+body, nil)
			r.Host = "127.0.0.1:7799"
			return r
		}, http.StatusMethodNotAllowed},
		{"cross-site fetch metadata", func(p string) *http.Request {
			r := formRequest(t, p, body)
			r.Host = "127.0.0.1:7799"
			r.Header.Set("Origin", "http://127.0.0.1:7799")
			r.Header.Set("Sec-Fetch-Site", "cross-site")
			r.Header.Set(debugUITokenHeader, g.token)
			return r
		}, http.StatusForbidden},
		{"preflight", func(p string) *http.Request {
			r := httptest.NewRequestWithContext(t.Context(), http.MethodOptions, p, nil)
			r.Host = "127.0.0.1:7799"
			r.Header.Set("Origin", "http://other-site.example")
			return r
		}, http.StatusMethodNotAllowed},
	}
	for _, c := range cases {
		for _, route := range debugUIRoutes {
			rec := serve(h, c.req(route))
			if rec.Code != c.status {
				t.Errorf("%s %s: status %d, want %d", c.name, route, rec.Code, c.status)
			}
			if rec.Header().Get("Access-Control-Allow-Origin") != "" {
				t.Errorf("%s %s: answered with a CORS grant", c.name, route)
			}
		}
	}
	if n := fake.count(); n != 0 {
		t.Errorf("refused requests reached the debug session %d time(s)", n)
	}
	if srv.target != "ZORIGINAL" || srv.line != 1 || srv.sysDbg {
		t.Errorf("refused requests changed the UI: target %q line %d sys %v", srv.target, srv.line, srv.sysDbg)
	}

	// The page itself needs a valid Host too.
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
	r.Host = "rebind.example:7799"
	if rec := serve(h, r); rec.Code != http.StatusMisdirectedRequest {
		t.Errorf("index on a rebound Host: %d", rec.Code)
	}
}

// A request from the UI's own page passes, and its parameters come from the
// body: the same names in the query string are ignored.
func TestDebugUIGuardAdmitsTheOwnPage(t *testing.T) {
	h, srv, g, _ := guardedUI(t, adt.UnrestrictedSafetyConfig())
	for _, host := range []string{"127.0.0.1:7799", "localhost:7799"} {
		r := formRequest(t, "/api/sys?on=true", "on=false")
		r.Host = host
		r.Header.Set("Origin", "http://"+host)
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		r.Header.Set(debugUITokenHeader, g.token)
		rec := serve(h, r)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d: %s", host, rec.Code, rec.Body.String())
		}
		if srv.sysDbg {
			t.Fatalf("%s: the query string set a parameter", host)
		}
	}
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
	r.Host = "127.0.0.1:7799"
	if rec := serve(h, r); rec.Code != http.StatusOK {
		t.Errorf("index: %d", rec.Code)
	}
}

// On a read-only system the endpoints that change or execute something are
// refused before they touch the session; reads still work.
func TestDebugUIAppliesReadOnlyToEveryChangingEndpoint(t *testing.T) {
	h, srv, g, fake := guardedUI(t, adt.SafetyConfig{ReadOnly: true})
	// Detached, so a refusal is the only thing that can stop step before
	// it says "not attached", and no snapshot reads the session.
	send := func(route, body string) string {
		r := formRequest(t, route, body)
		r.Host = "127.0.0.1:7799"
		r.Header.Set("Origin", "http://127.0.0.1:7799")
		r.Header.Set(debugUITokenHeader, g.token)
		rec := serve(h, r)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d", route, rec.Code)
		}
		return rec.Body.String()
	}
	for route, body := range map[string]string{
		"/api/bp":   "object=ZOTHER&line=5",
		"/api/sys":  "on=true",
		"/api/run":  "object=ZOTHER&line=5&seconds=1",
		"/api/step": "type=into",
	} {
		before := fake.count()
		if out := send(route, body); !strings.Contains(out, "blocked by safety configuration") {
			t.Errorf("%s on a read-only system: %s", route, out)
		}
		if fake.count() != before {
			t.Errorf("%s: a refused call reached the debug session", route)
		}
	}
	if srv.target != "ZORIGINAL" || srv.line != 1 || srv.sysDbg {
		t.Errorf("refused calls changed the UI: target %q line %d sys %v", srv.target, srv.line, srv.sysDbg)
	}
	var st uiState
	if err := json.Unmarshal([]byte(send("/api/state", "")), &st); err != nil || strings.Contains(st.Note, "blocked") {
		t.Errorf("state must stay readable on a read-only system: %+v %v", st, err)
	}
}

// The operation list reaches the reads too: a system that allows no read
// operations shows no state or source.
func TestDebugUIAppliesTheOperationList(t *testing.T) {
	h, _, g, fake := guardedUI(t, adt.SafetyConfig{DisallowedOps: "R"})
	for _, route := range []string{"/api/state", "/api/source", "/api/listen", "/api/detach"} {
		r := formRequest(t, route, "object=ZX&seconds=1")
		r.Host = "127.0.0.1:7799"
		r.Header.Set("Origin", "http://127.0.0.1:7799")
		r.Header.Set(debugUITokenHeader, g.token)
		if out := serve(h, r).Body.String(); !strings.Contains(out, "blocked by safety configuration") {
			t.Errorf("%s with reads disallowed: %s", route, out)
		}
	}
	if fake.count() != 0 {
		t.Errorf("refused reads reached the debug session %d time(s)", fake.count())
	}
}

// With a package allowlist, breakpoints and Run are allowed only on objects
// whose package is on it, and refused when the package cannot be resolved.
func TestDebugUIAppliesThePackageAllowlist(t *testing.T) {
	h, srv, g, fake := guardedUI(t, adt.SafetyConfig{AllowedPackages: []string{"$ZOK"}})
	srv.packageOf = func(_ context.Context, object string) (string, error) {
		switch object {
		case "ZINSIDE":
			return "$ZOK", nil
		case "ZOUTSIDE":
			return "$ZOTHER", nil
		}
		return "", errors.New("not found")
	}
	send := func(route, body string) string {
		r := formRequest(t, route, body)
		r.Host = "127.0.0.1:7799"
		r.Header.Set("Origin", "http://127.0.0.1:7799")
		r.Header.Set(debugUITokenHeader, g.token)
		return serve(h, r).Body.String()
	}
	for _, route := range []string{"/api/bp", "/api/run"} {
		for _, obj := range []string{"ZOUTSIDE", "ZUNKNOWN"} {
			if out := send(route, "object="+obj+"&line=3&seconds=1"); !strings.Contains(out, "blocked by safety") && !strings.Contains(out, "package allowlist is set") {
				t.Errorf("%s on %s: %s", route, obj, out)
			}
		}
	}
	if fake.count() != 0 {
		t.Errorf("refused calls reached the debug session %d time(s)", fake.count())
	}
	if srv.target != "ZORIGINAL" {
		t.Errorf("a refused call changed the target to %q", srv.target)
	}
	if out := send("/api/bp", "object=ZINSIDE&line=3"); strings.Contains(out, "blocked by safety") || strings.Contains(out, "package allowlist is set") {
		t.Errorf("a breakpoint inside the allowlist was refused: %s", out)
	}
	if fake.count() == 0 {
		t.Error("an allowed breakpoint never reached the session")
	}
}

func TestDebugUITokenIsFreshPerStart(t *testing.T) {
	a, _ := newDebugUIGuard(7799)
	b, _ := newDebugUIGuard(7799)
	if a.token == b.token || len(a.token) != 64 {
		t.Fatalf("tokens %q / %q", a.token, b.token)
	}
}

func TestFunctionGroupOfMainProgram(t *testing.T) {
	for in, want := range map[string]string{"SAPLZGRP": "ZGRP", "/NS/SAPLGRP": "/NS/GRP"} {
		if got, ok := functionGroupOfMainProgram(in); !ok || got != want {
			t.Errorf("%s -> %q %v, want %q", in, got, ok, want)
		}
	}
	for _, in := range []string{"ZPROG", "SAPL", "LZGRPU01"} {
		if _, ok := functionGroupOfMainProgram(in); ok {
			t.Errorf("%s is not a function group main program", in)
		}
	}
}
