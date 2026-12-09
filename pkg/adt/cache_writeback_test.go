package adt

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// An edit reads the source it changes from SAP, never from the response
// cache: a cached body (stale, or planted in a persistent store) must not
// become the base of what is written back.
func TestEditSourceReadsFreshSourceDespiteTheCache(t *testing.T) {
	var version atomic.Int32
	version.Store(1)
	var written atomic.Value
	written.Store("")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("x-csrf-token", "TOKEN")
		switch {
		case strings.Contains(r.URL.Path, "checkruns"):
			w.Header().Set("Content-Type", "application/xml")
			_, _ = w.Write([]byte(`<?xml version="1.0"?><chkrun:checkRunReports xmlns:chkrun="http://www.sap.com/adt/checkrun"/>`))
		case r.URL.Query().Get("_action") == "LOCK":
			w.Header().Set("Content-Type", "application/xml")
			_, _ = w.Write([]byte(`<?xml version="1.0"?><asx:abap xmlns:asx="http://www.sap.com/abapxml">
			  <asx:values><DATA><LOCK_HANDLE>HANDLE-1</LOCK_HANDLE>
			  <MODIFICATION_SUPPORT>Modification</MODIFICATION_SUPPORT></DATA></asx:values></asx:abap>`))
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/source/main"):
			if version.Load() == 1 {
				_, _ = w.Write([]byte("REPORT zdemo.\nWRITE / 'cached'.\n"))
			} else {
				_, _ = w.Write([]byte("REPORT zdemo.\nWRITE / 'current'.\n"))
			}
		case r.Method == http.MethodPut:
			b, _ := io.ReadAll(r.Body)
			written.Store(string(b))
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()

	c := NewClient(srv.URL, "TESTUSER", "pw", WithCache(time.Hour))
	const url = "/sap/bc/adt/programs/programs/ZDEMO"
	if _, err := c.transport.Request(context.Background(), url+"/source/main", &RequestOptions{Method: http.MethodGet, Accept: "text/plain"}); err != nil {
		t.Fatal(err)
	}
	version.Store(2) // the object changed after the cache was filled

	res, err := c.EditSourceWithOptions(context.Background(), url, "WRITE / 'current'.", "WRITE / 'edited'.", &EditSourceOptions{})
	if err != nil {
		t.Fatalf("EditSourceWithOptions: %v", err)
	}
	if !res.Success {
		t.Fatalf("the edit was based on the cached source: %q", res.Message)
	}
	if got := written.Load().(string); strings.Contains(got, "cached") || !strings.Contains(got, "edited") {
		t.Fatalf("written source %q was not built on the current source", got)
	}
}

// The cache key carries the identity: an answer obtained as one user is not
// served to a client logged on as another, even through a shared store.
func TestResponseCacheIsKeyedByUser(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte("body"))
	}))
	defer srv.Close()
	store := &plainStore{entries: map[string]*CachedResponse{}}
	a := NewClient(srv.URL, "ALICE", "pw", WithCacheStore(store, time.Hour))
	b := NewClient(srv.URL, "BOB", "pw", WithCacheStore(store, time.Hour))
	for _, c := range []*Client{a, b} {
		if _, err := c.transport.Request(context.Background(), "/sap/bc/adt/x", &RequestOptions{Method: http.MethodGet}); err != nil {
			t.Fatal(err)
		}
	}
	if hits.Load() != 2 {
		t.Fatalf("SAP saw %d request(s); the second user was served the first user's answer", hits.Load())
	}
	// Without a known identity a persistent store is bypassed altogether.
	anon := NewClient(srv.URL, "", "", WithCacheStore(store, time.Hour), WithCookies(map[string]string{"MYSAPSSO2": "x"}))
	before := store.puts
	_, _ = anon.transport.Request(context.Background(), "/sap/bc/adt/x", &RequestOptions{Method: http.MethodGet})
	if store.puts != before {
		t.Error("an unidentified logon wrote to a shared store")
	}
}

// The cache keeps only the headers that describe the body.
func TestResponseCacheDropsSessionHeaders(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.Header().Add("Set-Cookie", "SAP_SESSIONID_X_001=secret; path=/")
		w.Header().Set("X-CSRF-Token", "secret")
		w.Header().Set("sap-contextid", "secret")
		_, _ = w.Write([]byte("body"))
	}))
	defer srv.Close()
	store := &plainStore{entries: map[string]*CachedResponse{}}
	c := NewClient(srv.URL, "ALICE", "pw", WithCacheStore(store, time.Hour))
	if _, err := c.transport.Request(context.Background(), "/sap/bc/adt/x", &RequestOptions{Method: http.MethodGet}); err != nil {
		t.Fatal(err)
	}
	for _, e := range store.entries {
		if e.Headers.Get("Content-Type") != "text/plain" {
			t.Error("Content-Type was not kept")
		}
		for name := range e.Headers {
			if name != "Content-Type" {
				t.Errorf("header %s reached the store", name)
			}
		}
	}
}

// plainStore is a store that is not the in-memory one, as a persistent store
// would be.
type plainStore struct {
	entries map[string]*CachedResponse
	puts    int
}

func (p *plainStore) Get(k string) (*CachedResponse, bool) { r, ok := p.entries[k]; return r, ok }
func (p *plainStore) Put(k string, r *CachedResponse)      { p.puts++; p.entries[k] = r }
func (p *plainStore) Clear()                               { p.entries = map[string]*CachedResponse{} }
func (p *plainStore) Len() int                             { return len(p.entries) }
