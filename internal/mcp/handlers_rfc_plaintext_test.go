package mcp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/mcp"

	"github.com/oisee/vibing-steampunk/pkg/saprfc"
)

type mcpTextContent = mcp.TextContent

// writeOwnSystem writes the .vsp.json entry for the test server's own system
// with its gateway at port and rfc_allow_plaintext as given.
func writeOwnSystem(t *testing.T, port int, allow bool) {
	t.Helper()
	cfg := fmt.Sprintf(`{"systems": {"own": {"url": "http://127.0.0.1:1", "client": "001",
	  "rfc_host": "127.0.0.1", "rfc_sysnr": "00", "rfc_port": %d, "rfc_allow_plaintext": %t}}}`, port, allow)
	if err := os.WriteFile(".vsp.json", []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
}

// Without the system's acknowledgement no rfc op dials the gateway: not the
// reads, not the writes.
func TestRFCPlaintextRefusedWithoutAcknowledgement(t *testing.T) {
	for _, op := range []string{"ping", "info", "describe", "search", "read_table", "call", "run"} {
		t.Run(op, func(t *testing.T) {
			s := rfcTestServer(t, false)
			port, dials := fakeGateway(t)
			writeOwnSystem(t, port, false)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			target := map[string]string{"search": "STFC*", "read_table": "T000"}[op]
			if target == "" {
				target = "STFC_CONNECTION"
			}
			res, handled, err := s.routeRFCAction(ctx, "rfc", target, "", map[string]any{"op": op})
			if !handled {
				t.Fatal("rfc action not handled")
			}
			text := fmt.Sprint(err)
			if res != nil {
				for _, c := range res.Content {
					if tc, ok := c.(mcpTextContent); ok {
						text += tc.Text
					}
				}
			}
			if !strings.Contains(text, "rfc_allow_plaintext") {
				t.Errorf("answer does not name rfc_allow_plaintext: %s", text)
			}
			if n := dials(); n != 0 {
				t.Errorf("a refused channel dialled the gateway %d time(s)", n)
			}
		})
	}
}

// An environment acknowledgement (Config.RFCAllowPlaintext) does not speak
// for a .vsp.json entry that leaves it out.
func TestRFCPlaintextEntryWinsOverServerFlag(t *testing.T) {
	s := rfcTestServer(t, false)
	s.config.RFCAllowPlaintext = true
	port, dials := fakeGateway(t)
	writeOwnSystem(t, port, false)
	_, err := s.dialRFC(context.Background(), map[string]any{})
	if !errors.Is(err, saprfc.ErrPlaintextNotAllowed) {
		t.Fatalf("want a plaintext refusal, got %v", err)
	}
	if n := dials(); n != 0 {
		t.Errorf("dialled %d time(s)", n)
	}
}

// A server with no .vsp.json system takes the acknowledgement from its
// config (the real environment); without it, nothing is dialled.
func TestRFCPlaintextEnvOnlyServer(t *testing.T) {
	s := rfcTestServer(t, false)
	if _, err := s.rfcDestination(map[string]any{}); err != nil {
		t.Fatal(err)
	}
	dest, _ := s.rfcDestination(map[string]any{})
	if dest.AllowPlaintext {
		t.Error("acknowledged without being asked")
	}
	s.config.RFCAllowPlaintext = true
	if dest, _ = s.rfcDestination(map[string]any{}); !dest.AllowPlaintext {
		t.Error("the server's acknowledgement was dropped")
	}
}

// The debugger prefers RFC when it can have it. Without the acknowledgement it
// must not even try: that attempt is a logon, with the password, on a channel
// the system did not allow.
func TestDebuggerDoesNotDialUnacknowledgedRFC(t *testing.T) {
	s := rfcTestServer(t, false)
	port, dials := fakeGateway(t)
	writeOwnSystem(t, port, false)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _ = s.debugger(ctx) // the HTTPS fallback fails against 127.0.0.1:1; that is fine
	if n := dials(); n != 0 {
		t.Errorf("the debugger dialled an unacknowledged RFC gateway %d time(s)", n)
	}
}

func TestWarnRFCChannel(t *testing.T) {
	s := rfcTestServer(t, false)
	port, _ := fakeGateway(t)

	writeOwnSystem(t, port, true)
	var w bytes.Buffer
	s.WarnRFCChannel(&w)
	if !strings.Contains(w.String(), "UNENCRYPTED") || !strings.Contains(w.String(), fmt.Sprintf("127.0.0.1:%d", port)) {
		t.Errorf("acknowledged channel: %q", w.String())
	}

	writeOwnSystem(t, port, false)
	w.Reset()
	s.WarnRFCChannel(&w)
	if w.Len() != 0 {
		t.Errorf("refused channel, not verbose: %q", w.String())
	}
	s.config.Verbose = true
	s.WarnRFCChannel(&w)
	if !strings.Contains(w.String(), "refused") {
		t.Errorf("refused channel, verbose: %q", w.String())
	}
}
