package saprfc

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
)

// Classic RFC is plain TCP. A system that has not acknowledged that is
// refused before anything is dialled, so not even the logon frame is sent.
func TestRFCPlaintextRefusedByDefault(t *testing.T) {
	dials, _, _ := fakeLogon(t, "A4H")
	_, err := Open(context.Background(), Params{Host: "gw.example.local", Port: 3300, Client: "001", User: "TESTUSER", Password: "secret"})
	if !errors.Is(err, ErrPlaintextNotAllowed) {
		t.Fatalf("want a plaintext refusal, got %v", err)
	}
	for _, want := range []string{"gw.example.local:3300", "rfc_allow_plaintext", "unencrypted"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not mention %q: %v", want, err)
		}
	}
	if strings.Contains(err.Error(), "secret") {
		t.Error("the refusal carries the password")
	}
	if *dials != 0 {
		t.Errorf("a refused channel dialled %d time(s)", *dials)
	}
}

// With the acknowledgement the logon proceeds, and the channel is named as
// unencrypted on stderr once per destination.
func TestRFCPlaintextAcknowledgedWarnsOnce(t *testing.T) {
	dials, _, _ := fakeLogon(t, "A4H")
	var warn bytes.Buffer
	prev := PlaintextWarnings
	PlaintextWarnings = &warn
	t.Cleanup(func() { PlaintextWarnings = prev })
	p := Params{Host: "gw-warn.example.local", Port: 3301, Client: "001", User: "TESTUSER", Password: "x", AllowPlaintext: true}
	for i := 0; i < 2; i++ {
		if _, err := Open(context.Background(), p); err != nil {
			t.Fatal(err)
		}
	}
	if *dials != 2 {
		t.Errorf("dials = %d, want 2", *dials)
	}
	if n := strings.Count(warn.String(), "UNENCRYPTED"); n != 1 {
		t.Errorf("warning printed %d times, want once: %q", n, warn.String())
	}
	if !strings.Contains(warn.String(), "gw-warn.example.local:3301") {
		t.Errorf("warning does not name the destination: %q", warn.String())
	}
}

// Resolve carries the acknowledgement from the system's settings.
func TestResolveCarriesPlaintextAcknowledgement(t *testing.T) {
	for _, allow := range []bool{false, true} {
		dest, err := Resolve(Input{URL: "http://h:50000", User: "TESTUSER", Password: "x", Client: "001", AllowPlaintext: allow})
		if err != nil {
			t.Fatal(err)
		}
		if dest.AllowPlaintext != allow {
			t.Errorf("AllowPlaintext = %v, want %v", dest.AllowPlaintext, allow)
		}
	}
}
