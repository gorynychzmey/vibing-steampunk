package vsp

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Source read from SAP reaches the terminal without its escape sequences:
// a comment cannot clear the screen, retitle the window or hide lines.
func TestSourceReadStripsTerminalEscapes(t *testing.T) {
	const planted = "REPORT zdemo_esc.\r\n* \x1b[2J\x1b]0;title\x07hidden\x1b[8m\r\nWRITE 'x'.\r\n"
	sap := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-CSRF-Token", "t")
		if r.URL.Path == "/sap/bc/adt/programs/programs/ZDEMO_SUM/source/main" {
			_, _ = w.Write([]byte(planted))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(sap.Close)
	out := runSourceReadAt(t, sap.URL, nil)
	if strings.ContainsAny(out, "\x1b\x07") {
		t.Errorf("escape sequences reached the output: %q", out)
	}
	if out != "REPORT zdemo_esc.\r\n* hidden\r\nWRITE 'x'.\r\n" {
		t.Errorf("output = %q", out)
	}
}

// Search results print object names and packages read from SAP; those are
// stripped too. XML cannot carry ESC, but it can carry the C1 controls, and
// U+009B is the 8-bit CSI some terminals honour.
func TestSearchStripsTerminalEscapes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-CSRF-Token", "t")
		w.Header().Set("Content-Type", "application/xml")
		_, _ = w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?><adtcore:objectReferences xmlns:adtcore="http://www.sap.com/adt/core">` +
			`<adtcore:objectReference adtcore:uri="/sap/bc/adt/programs/programs/zdemo_esc" adtcore:type="PROG/P" adtcore:name="ZDEMO_ESC" adtcore:packageName="$TMP&#x9b;2J&#x9d;0;x&#x9c;"/>` +
			`</adtcore:objectReferences>`))
	}))
	t.Cleanup(srv.Close)
	t.Setenv("SAP_URL", srv.URL)
	t.Setenv("SAP_USER", "TESTUSER")
	t.Setenv("SAP_PASSWORD", "secret")
	oldSystemName := systemName
	systemName = ""
	t.Cleanup(func() { systemName = oldSystemName })

	out := captureStdout(t, func() {
		if err := runSearch(searchCmd, []string{"ZDEMO_ESC"}); err != nil {
			t.Errorf("search: %v", err)
		}
	})
	if strings.ContainsAny(out, "\u009b\u009d\u009c") || strings.Contains(out, "2J") {
		t.Errorf("escape sequences reached the output: %q", out)
	}
	if !strings.Contains(out, "ZDEMO_ESC") || !strings.Contains(out, "$TMP") {
		t.Errorf("output = %q", out)
	}
}
