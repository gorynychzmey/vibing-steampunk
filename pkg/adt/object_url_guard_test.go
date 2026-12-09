package adt

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestValidateObjectURL(t *testing.T) {
	good := []string{
		"/sap/bc/adt/programs/programs/zdemo_a",
		"/sap/bc/adt/programs/programs/zdemo_a/source/main",
		"/sap/bc/adt/oo/classes/zcl_demo/includes/testclasses",
		"/sap/bc/adt/oo/classes/%2fdemo%2fcl_x/source/main",
		"/sap/bc/adt/programs/includes/zdemo_inc",
		"/sap/bc/adt/functions/groups/zdemo_fg/fmodules/z_demo_fm",
		"/sap/bc/adt/programs/programs/zdemo_a/",
	}
	for _, u := range good {
		if err := ValidateObjectURL(u); err != nil {
			t.Errorf("ValidateObjectURL(%q) = %v, want nil", u, err)
		}
	}
	bad := []string{
		"/sap/bc/adt/programs/programs/zdemo_a/includes/../../zdemo_b",
		"/sap/bc/adt/programs/programs/zdemo_a/./x",
		"/sap/bc/adt/programs/programs//zdemo_b",
		"/sap/bc/adt/programs/programs/zdemo_a/%2e%2e/zdemo_b",
		"/sap/bc/adt/programs/programs/zdemo_a/%2E./zdemo_b",
		"/sap/bc/adt/programs/programs/zdemo_a%2f..%2fzdemo_b",
		"/sap/bc/adt/programs/programs/zdemo_a%2F.%2Fx",
		"/sap/bc/adt/programs/programs/zdemo_a%252e%252e",
		"/sap/bc/adt/programs/programs/zdemo_a\\..\\zdemo_b",
		"/sap/bc/adt/programs/programs/zdemo_a?lockHandle=x",
		"/sap/bc/adt/programs/programs/zdemo_a#x",
		"/sap/bc/adt/programs/programs/zdemo_a%3flockHandle=x",
		"/sap/bc/adt/programs/programs/..",
	}
	for _, u := range bad {
		if err := ValidateObjectURL(u); err == nil {
			t.Errorf("ValidateObjectURL(%q) = nil, want an error", u)
		}
	}
}

// A sub-resource separator is cut only where it means one: below a class or
// a function group, and only when one plain name follows it.
func TestNormalizeObjectURLForPackageCheck_IncludesOnlyBelowClassesAndGroups(t *testing.T) {
	cases := map[string]string{
		"/sap/bc/adt/oo/classes/zcl_demo/includes/testclasses":     "/sap/bc/adt/oo/classes/zcl_demo",
		"/sap/bc/adt/functions/groups/zdemo_fg/includes/lzdemotop": "/sap/bc/adt/functions/groups/zdemo_fg",
		"/sap/bc/adt/programs/includes/zdemo_inc":                  "/sap/bc/adt/programs/includes/zdemo_inc",
		// Not a sub-resource of a program: left whole, so the lookup that
		// follows names exactly what the request addresses.
		"/sap/bc/adt/programs/programs/zdemo_a/includes/zdemo_b":           "/sap/bc/adt/programs/programs/zdemo_a/includes/zdemo_b",
		"/sap/bc/adt/oo/classes/zcl_demo/includes/testclasses/x/y":         "/sap/bc/adt/oo/classes/zcl_demo/includes/testclasses/x/y",
		"/sap/bc/adt/oo/classes/zcl_demo/includes/testclasses/source/main": "/sap/bc/adt/oo/classes/zcl_demo",
	}
	for in, want := range cases {
		if got := normalizeObjectURLForPackageCheck(in); got != want {
			t.Errorf("normalize(%q) = %q, want %q", in, got, want)
		}
	}
}

// packageGateServer answers the repository search with the package of each
// object named in pkgs, and records every other request it receives.
type packageGateServer struct {
	*httptest.Server
	mu   sync.Mutex
	sent []string
}

func newPackageGateServer(t *testing.T, pkgs map[string]string) *packageGateServer {
	t.Helper()
	s := &packageGateServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-CSRF-Token", "TOKEN")
		if strings.HasSuffix(r.URL.Path, "/repository/informationsystem/search") {
			name := strings.ToUpper(r.URL.Query().Get("query"))
			w.Header().Set("Content-Type", "application/xml")
			pkg, ok := pkgs[name]
			if !ok {
				fmt.Fprint(w, `<?xml version="1.0" encoding="UTF-8"?><adtcore:objectReferences xmlns:adtcore="http://www.sap.com/adt/core"/>`)
				return
			}
			typ := r.URL.Query().Get("objectType")
			if typ == "" {
				typ = "PROG/P"
			}
			fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?><adtcore:objectReferences xmlns:adtcore="http://www.sap.com/adt/core">`+
				`<adtcore:objectReference adtcore:uri="/sap/bc/adt/programs/programs/%s" adtcore:type="%s" adtcore:name="%s" adtcore:packageName="%s"/>`+
				`</adtcore:objectReferences>`, strings.ToLower(name), typ, name, pkg)
			return
		}
		if r.URL.Path == "/sap/bc/adt/discovery" || r.URL.Path == "/sap/bc/adt/core/discovery" {
			w.WriteHeader(http.StatusOK)
			return
		}
		s.mu.Lock()
		s.sent = append(s.sent, r.Method+" "+r.URL.RequestURI())
		s.mu.Unlock()
		if r.URL.Query().Get("_action") == "LOCK" {
			w.Header().Set("Content-Type", "application/vnd.sap.as+xml")
			fmt.Fprint(w, `<?xml version="1.0" encoding="utf-8"?><asx:abap xmlns:asx="http://www.sap.com/abapxml" version="1.0"><asx:values><DATA>`+
				`<LOCK_HANDLE>HANDLE-1</LOCK_HANDLE><IS_LOCAL>X</IS_LOCAL></DATA></asx:values></asx:abap>`)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *packageGateServer) requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.sent...)
}

func newPackageGateClient(s *packageGateServer, opts ...Option) *Client {
	cfg := NewConfig(s.URL, "TESTUSER", "secret", opts...)
	return NewClientWithTransport(cfg, NewTransport(cfg))
}

var gatePackages = map[string]string{"ZDEMO_IN": "$ZDEMO", "ZDEMO_OUT": "ZOTHER_PKG"}

const (
	urlIn  = "/sap/bc/adt/programs/programs/zdemo_in"
	urlOut = "/sap/bc/adt/programs/programs/zdemo_out"
)

// A dotted reference is refused by every operation that takes an object URL,
// with or without an allowlist, and nothing is sent.
func TestDottedObjectURL_RefusedEverywhere(t *testing.T) {
	dotted := []string{
		urlIn + "/includes/../../zdemo_out",
		urlIn + "/includes/%2e%2e/%2e%2e/zdemo_out",
		urlIn + "%2f..%2f..%2fzdemo_out",
	}
	for _, opts := range [][]Option{nil, {WithAllowedPackages("$ZDEMO")}} {
		srv := newPackageGateServer(t, gatePackages)
		c := newPackageGateClient(srv, opts...)
		ctx := context.Background()
		for _, u := range dotted {
			if _, err := c.LockObject(ctx, u, "MODIFY"); err == nil {
				t.Errorf("LockObject(%q) accepted", u)
			}
			if _, err := c.LockObject(ctx, u, "READ"); err == nil {
				t.Errorf("LockObject(%q, READ) accepted", u)
			}
			if err := c.UnlockObject(ctx, u, "HANDLE-1"); err == nil {
				t.Errorf("UnlockObject(%q) accepted", u)
			}
			if err := c.UpdateSource(ctx, u+"/source/main", "REPORT x.", "HANDLE-1", ""); err == nil {
				t.Errorf("UpdateSource(%q) accepted", u)
			}
			if _, err := c.Activate(ctx, u, "ZDEMO_IN"); err == nil {
				t.Errorf("Activate(%q) accepted", u)
			}
			if err := c.DeleteObject(ctx, u, "HANDLE-1", ""); err == nil {
				t.Errorf("DeleteObject(%q) accepted", u)
			}
		}
		if sent := srv.requests(); len(sent) != 0 {
			t.Errorf("opts %v: dotted references reached the server: %v", opts, sent)
		}
	}
}

// Every lock mode is checked against the allowlist and the operation list
// before the LOCK is sent.
func TestLockObject_HonoursAllowlistAndOperationList(t *testing.T) {
	ctx := context.Background()
	for _, mode := range []string{"MODIFY", "READ", ""} {
		srv := newPackageGateServer(t, gatePackages)
		c := newPackageGateClient(srv, WithAllowedPackages("$ZDEMO"))
		if _, err := c.LockObject(ctx, urlOut, mode); err == nil || !strings.Contains(err.Error(), "ZOTHER_PKG") {
			t.Errorf("lock %q outside the allowlist: want refusal naming the package, got %v", mode, err)
		}
		if sent := srv.requests(); len(sent) != 0 {
			t.Errorf("lock %q outside the allowlist sent %v", mode, sent)
		}
		if _, err := c.LockObject(ctx, urlIn, mode); err != nil {
			t.Errorf("lock %q inside the allowlist: %v", mode, err)
		}

		srv2 := newPackageGateServer(t, gatePackages)
		c2 := newPackageGateClient(srv2)
		c2.config.Safety.DisallowedOps = "L"
		if _, err := c2.LockObject(ctx, urlIn, mode); err == nil {
			t.Errorf("lock %q with L disallowed: accepted", mode)
		}
		if err := c2.UnlockObject(ctx, urlIn, "HANDLE-1"); err == nil {
			t.Errorf("unlock with L disallowed: accepted")
		}
		if sent := srv2.requests(); len(sent) != 0 {
			t.Errorf("lock %q with L disallowed sent %v", mode, sent)
		}
	}
}

// Activation resolves the package of what it activates.
func TestActivate_HonoursAllowlist(t *testing.T) {
	ctx := context.Background()
	srv := newPackageGateServer(t, gatePackages)
	c := newPackageGateClient(srv, WithAllowedPackages("$ZDEMO"))
	if _, err := c.Activate(ctx, urlOut, "ZDEMO_OUT"); err == nil || !strings.Contains(err.Error(), "ZOTHER_PKG") {
		t.Errorf("Activate outside the allowlist: got %v", err)
	}
	if _, err := c.ActivateMultiple(ctx, []ObjectRef{{URI: urlIn, Name: "ZDEMO_IN"}, {URI: urlOut, Name: "ZDEMO_OUT"}}); err == nil {
		t.Error("ActivateMultiple with one object outside the allowlist: accepted")
	}
	if _, err := c.ActivatePackage(ctx, "ZOTHER_PKG", 0); err == nil {
		t.Error("ActivatePackage of a package outside the allowlist: accepted")
	}
	if sent := srv.requests(); len(sent) != 0 {
		t.Errorf("refused activations sent %v", sent)
	}
}

// The name and URI go into the activation document as attribute values,
// escaped: a name cannot add a second object reference.
func TestActivate_EscapesTheReference(t *testing.T) {
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-CSRF-Token", "TOKEN")
		if strings.Contains(r.URL.Path, "/activation") {
			b, _ := io.ReadAll(r.Body)
			body = string(b)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	cfg := NewConfig(srv.URL, "TESTUSER", "secret")
	c := NewClientWithTransport(cfg, NewTransport(cfg))
	_, _ = c.Activate(context.Background(), urlIn, `ZDEMO_IN"/><adtcore:objectReference adtcore:uri="`+urlOut)
	if strings.Count(body, "<adtcore:objectReference ") != 1 {
		t.Errorf("activation document carries more than one reference:\n%s", body)
	}
}

// The transport refuses a request path with dot segments, whoever builds it.
func TestTransport_RefusesDotSegments(t *testing.T) {
	srv := newPackageGateServer(t, gatePackages)
	c := newPackageGateClient(srv)
	for _, p := range []string{
		urlIn + "/../zdemo_out",
		urlIn + "/%2e%2e/zdemo_out",
		urlIn + "%2f..%2fzdemo_out/source/main",
	} {
		if _, err := c.transport.Request(context.Background(), p, &RequestOptions{Method: http.MethodGet}); err == nil {
			t.Errorf("Request(%q) accepted", p)
		}
	}
	if sent := srv.requests(); len(sent) != 0 {
		t.Errorf("dotted paths reached the server: %v", sent)
	}
	// A query string is not part of the path check.
	if _, err := c.transport.Request(context.Background(), urlIn+"?x=../y", &RequestOptions{Method: http.MethodGet}); err != nil {
		t.Errorf("query with dots refused: %v", err)
	}
}

// Publishing or unpublishing a service binding resolves the binding's package
// first.
func TestServiceBindingPublish_HonoursAllowlist(t *testing.T) {
	ctx := context.Background()
	srv := newPackageGateServer(t, map[string]string{"ZDEMO_SB_IN": "$ZDEMO", "ZDEMO_SB_OUT": "ZOTHER_PKG"})
	c := newPackageGateClient(srv, WithAllowedPackages("$ZDEMO"))
	if _, err := c.PublishServiceBinding(ctx, "ZDEMO_SB_OUT", ""); err == nil || !strings.Contains(err.Error(), "ZOTHER_PKG") {
		t.Errorf("publish outside the allowlist: got %v", err)
	}
	if _, err := c.UnpublishServiceBinding(ctx, "ZDEMO_SB_OUT", ""); err == nil || !strings.Contains(err.Error(), "ZOTHER_PKG") {
		t.Errorf("unpublish outside the allowlist: got %v", err)
	}
	if sent := srv.requests(); len(sent) != 0 {
		t.Errorf("refused publish sent %v", sent)
	}
	_, _ = c.PublishServiceBinding(ctx, "ZDEMO_SB_IN", "")
	if sent := srv.requests(); len(sent) != 1 || !strings.Contains(sent[0], "publishjobs") {
		t.Errorf("publish inside the allowlist: sent %v", sent)
	}
}

// A function module is checked by the package of the group it joins, not by
// the package the caller names.
func TestCreateFunctionModule_ChecksTheGroupsPackage(t *testing.T) {
	ctx := context.Background()
	srv := newPackageGateServer(t, map[string]string{"ZDEMO_FG_OUT": "ZOTHER_PKG", "ZDEMO_FG_IN": "$ZDEMO"})
	c := newPackageGateClient(srv, WithAllowedPackages("$ZDEMO"))
	err := c.CreateObject(ctx, CreateObjectOptions{
		ObjectType: ObjectTypeFunctionMod, Name: "Z_DEMO_FM", Description: "demo",
		PackageName: "$ZDEMO", ParentName: "ZDEMO_FG_OUT",
	})
	if err == nil || !strings.Contains(err.Error(), "ZOTHER_PKG") {
		t.Errorf("function module in a foreign group: got %v", err)
	}
	if sent := srv.requests(); len(sent) != 0 {
		t.Errorf("refused create sent %v", sent)
	}
}

// Entry operations on a request check the package of each object they name.
func TestCheckTransportEntryPackages(t *testing.T) {
	ctx := context.Background()
	srv := newPackageGateServer(t, map[string]string{"ZDEMO_IN": "$ZDEMO", "ZDEMO_OUT": "ZOTHER_PKG"})
	c := newPackageGateClient(srv, WithAllowedPackages("$ZDEMO"), WithEnableTransports())
	in := TransportObjectKey{PgmID: "R3TR", Object: "PROG", Name: "ZDEMO_IN"}
	out := TransportObjectKey{PgmID: "LIMU", Object: "REPS", Name: "ZDEMO_OUT"}
	tabu := TransportObjectKey{PgmID: "R3TR", Object: "TABU", Name: "ZDEMO_CONF"}
	unknown := TransportObjectKey{PgmID: "LIMU", Object: "XXXX", Name: "ZDEMO_IN"}
	if err := c.CheckTransportEntryPackages(ctx, "AddTransportObjects", in, tabu); err != nil {
		t.Errorf("allowed entries refused: %v", err)
	}
	if err := c.CheckTransportEntryPackages(ctx, "AddTransportObjects", in, out); err == nil || !strings.Contains(err.Error(), "ZOTHER_PKG") {
		t.Errorf("foreign entry: got %v", err)
	}
	if err := c.CheckTransportEntryPackages(ctx, "MoveTransportObject", unknown); err == nil {
		t.Error("an entry whose object cannot be told was accepted")
	}
	// The client methods refuse before they need the function bridge.
	if _, err := c.AddTransportObjects(ctx, nil, "A4HK900001", []TransportEntry{{TransportObjectKey: out}}); err == nil || !strings.Contains(err.Error(), "ZOTHER_PKG") {
		t.Errorf("AddTransportObjects foreign: got %v", err)
	}
	if _, err := c.MoveTransportObject(ctx, nil, out, "A4HK900001", "A4HK900002"); err == nil || !strings.Contains(err.Error(), "ZOTHER_PKG") {
		t.Errorf("MoveTransportObject foreign: got %v", err)
	}
	if _, err := c.RemoveTransportObject(ctx, nil, "A4HK900001", out); err == nil || !strings.Contains(err.Error(), "ZOTHER_PKG") {
		t.Errorf("RemoveTransportObject foreign: got %v", err)
	}
}

// Locks a client took and never released are released when its session
// ends; a released one is not unlocked twice.
func TestReleaseHeldLocks(t *testing.T) {
	ctx := context.Background()
	srv := newPackageGateServer(t, gatePackages)
	c := newPackageGateClient(srv)
	if _, err := c.LockObject(ctx, urlIn, "MODIFY"); err != nil {
		t.Fatal(err)
	}
	if err := c.ReleaseHeldLocks(ctx); err != nil {
		t.Fatalf("ReleaseHeldLocks: %v", err)
	}
	var unlocks int
	for _, r := range srv.requests() {
		if strings.Contains(r, "_action=UNLOCK") && strings.Contains(r, "/zdemo_in") {
			unlocks++
		}
	}
	if unlocks != 1 {
		t.Errorf("want one UNLOCK of the held lock, got %d: %v", unlocks, srv.requests())
	}
	if err := c.ReleaseHeldLocks(ctx); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, r := range srv.requests() {
		if strings.Contains(r, "_action=UNLOCK") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("a released lock was unlocked again: %v", srv.requests())
	}
}

// A position after '#' in an activation reference names a place in the
// object, as SAP's own URIs do, and does not make the reference invalid; the
// part before it is still checked.
func TestActivate_AcceptsAPositionFragment(t *testing.T) {
	ctx := context.Background()
	srv := newPackageGateServer(t, gatePackages)
	c := newPackageGateClient(srv, WithAllowedPackages("$ZDEMO"))
	_, err := c.Activate(ctx, urlIn+"/source/main#start=12,0", "ZDEMO_IN")
	if err != nil && strings.Contains(err.Error(), "invalid") {
		t.Errorf("a position fragment was refused: %v", err)
	}
	if _, err := c.Activate(ctx, urlOut+"#start=1", "ZDEMO_OUT"); err == nil || !strings.Contains(err.Error(), "ZOTHER_PKG") {
		t.Errorf("a foreign object with a fragment: got %v", err)
	}
	if _, err := c.Activate(ctx, urlIn+"/../zdemo_out#x", "ZDEMO_OUT"); err == nil {
		t.Error("a dotted reference with a fragment was accepted")
	}
}
