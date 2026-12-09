package adt

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// RunClass posts to the class runner and returns what the class wrote.
func TestRunClassReturnsTheOutput(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Method+" "+r.URL.Path)
		w.Header().Set("X-CSRF-Token", "TOKEN")
		if strings.HasPrefix(r.URL.Path, "/sap/bc/adt/oo/classrun/") && r.Method == http.MethodPost {
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("line one\nline two\n"))
		}
	}))
	t.Cleanup(srv.Close)
	c := NewClient(srv.URL, "TESTUSER", "secret")
	out, err := c.RunClass(context.Background(), "ztemp_jobr_1")
	if err != nil {
		t.Fatal(err)
	}
	if out != "line one\nline two\n" {
		t.Errorf("output = %q", out)
	}
	if last := got[len(got)-1]; last != "POST /sap/bc/adt/oo/classrun/ZTEMP_JOBR_1" {
		t.Errorf("last request %q", last)
	}
}

// Running a class executes code on the system: read-only mode and a list of
// disallowed operations naming W refuse it before anything is sent, and a
// name that is not a class name is refused outright.
func TestRunClassIsGated(t *testing.T) {
	for name, safety := range map[string]SafetyConfig{
		"read-only":    {ReadOnly: true},
		"W disallowed": {DisallowedOps: "W"},
	} {
		c, mock := readOnlyMockClient(false)
		c.config.Safety = safety
		if _, err := c.RunClass(context.Background(), "ZTEMP_JOBR_1"); err == nil {
			t.Errorf("%s: accepted", name)
		}
		if len(mock.requests) != 0 {
			t.Errorf("%s: sent %d request(s)", name, len(mock.requests))
		}
	}
	for _, bad := range []string{"", "ZCL/../X", "ZCL X", "ZCL_A?x=1", "ZCL_%2E%2E", strings.Repeat("Z", 31)} {
		c, mock := readOnlyMockClient(false)
		if _, err := c.RunClass(context.Background(), bad); err == nil || len(mock.requests) != 0 {
			t.Errorf("%q: err=%v, requests=%d", bad, err, len(mock.requests))
		}
	}
}
