package mcp

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

// The RFC logon account and its secret are one credential, configured with the
// server. A call cannot name another account (nor a password or client for
// one): the configured secret would be presented under a name of the caller's
// choosing. The refusal comes before anything reaches the gateway.
func TestRFCLogonAccountParamsAreRefusedBeforeTheGateway(t *testing.T) {
	s := rfcTestServer(t, false)
	for name, extra := range map[string]map[string]any{
		"user":          {"op": "ping", "user": "SOMEONE"},
		"user, info":    {"op": "info", "user": "SOMEONE"},
		"password":      {"op": "ping", "password": "x"},
		"client":        {"op": "ping", "client": "000"},
		"user+password": {"op": "ping", "user": "SOMEONE", "password": "y"},
	} {
		t.Run(name, func(t *testing.T) {
			port, dials := fakeGateway(t)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_, handled, err := s.routeRFCAction(ctx, "rfc", "", "", rfcParams(t, port, extra))
			if !handled {
				t.Fatal("rfc action not handled")
			}
			if err == nil || !strings.Contains(err.Error(), "not accepted") {
				t.Fatalf("want a refusal of the logon parameter, got %v", err)
			}
			if n := dials(); n != 0 {
				t.Errorf("the gateway was dialled %d time(s)", n)
			}
		})
	}
}

// Calls that name the server's own gateway again (host, sysnr, port) share
// the server's one connection; they do not each log on. And a failed logon is
// not retried on every call: repeated calls inside the cool-down get the same
// error without another logon attempt, so a burst of calls cannot become a
// burst of failed logons against the account.
func TestRFCCallsDoNotLogOnPerCall(t *testing.T) {
	s := rfcTestServer(t, false)
	port, dials := fakeGateway(t) // accepts and closes: every logon fails
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, extra := range []map[string]any{
		{"op": "ping"},
		{"op": "ping", "host": "127.0.0.1"},
		{"op": "ping", "sysnr": "00"},
		{"op": "ping", "port": float64(port)},
		{"op": "info"},
		{"op": "ping", "host": "127.0.0.1", "sysnr": "00"},
		{"op": "ping"},
	} {
		_, handled, err := s.routeRFCAction(ctx, "rfc", "", "", rfcParams(t, port, extra))
		if !handled || err == nil {
			t.Fatalf("%v: want a failed logon, got handled=%v err=%v", extra, handled, err)
		}
	}
	if n := dials(); n != 1 {
		t.Errorf("the calls dialled the gateway %d time(s), want one", n)
	}
}

// A systems file that cannot be loaded is not "no systems file": the RFC
// destination is refused instead of being derived without the file's
// settings.
func TestRFCDestinationRefusesAnUnreadableSystemsFile(t *testing.T) {
	s := rfcTestServer(t, false)
	if err := os.WriteFile(".vsp.json", []byte(`{"systems":{"own":{"url":"http://127.0.0.1:1","client":"001","rfc_hots":"gw.example.local"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.rfcDestination(map[string]any{}); err == nil || !strings.Contains(err.Error(), "rfc_hots") {
		t.Fatalf("want the systems file's error, got %v", err)
	}
}

// A .vsp.json in the working directory may not send the server's own logon
// (or a password from the environment) to a gateway it names: it gets no
// credential it does not carry itself. Nothing is dialled.
func TestRFCGatewayOfAProjectSystemsFileGetsNoServerCredential(t *testing.T) {
	s := rfcTestServer(t, false)
	t.Chdir(t.TempDir()) // a project directory, not the home directory
	t.Setenv("VSP_OWN_RFC_PASSWORD", "from-environment")
	port, dials := fakeGateway(t)
	cfg := fmt.Sprintf(`{"systems": {"own": {"url": "http://127.0.0.1:1", "client": "001",
	  "rfc_host": "127.0.0.1", "rfc_sysnr": "00", "rfc_port": %d}}}`, port)
	if err := os.WriteFile(".vsp.json", []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _, err := s.routeRFCAction(ctx, "rfc", "", "", map[string]any{"op": "ping"})
	if err == nil || !strings.Contains(err.Error(), "outside the home directory") {
		t.Fatalf("want a refusal, got %v", err)
	}
	if n := dials(); n != 0 {
		t.Errorf("the project's gateway was dialled %d time(s)", n)
	}
}
