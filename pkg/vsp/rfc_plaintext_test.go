package vsp

import (
	"errors"
	"strings"
	"testing"

	"github.com/oisee/vibing-steampunk/pkg/saprfc"
)

// A .vsp.json system without rfc_allow_plaintext gets no classic RFC from the
// command line: every RFC command is refused before the gateway is dialled,
// reads and writes alike.
func TestRFCCLI_PlaintextRefusedWithoutAcknowledgement(t *testing.T) {
	cases := map[string]rfcCLICase{
		"ping":     {rfcPingCmd, nil},
		"info":     {rfcInfoCmd, nil},
		"adt GET":  {rfcADTCmd, []string{"GET", "/sap/bc/adt/discovery"}},
		"call":     rfcWriteCommands()["call"],
		"run":      rfcWriteCommands()["run"],
		"adt POST": rfcWriteCommands()["adt POST"],
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			dials := rfcCLITestEnvAck(t, false, false)
			err := c.cmd.RunE(c.cmd, c.args)
			if !errors.Is(err, saprfc.ErrPlaintextNotAllowed) || !strings.Contains(err.Error(), "rfc_allow_plaintext") {
				t.Fatalf("want a plaintext refusal naming rfc_allow_plaintext, got %v", err)
			}
			if n := dials(); n != 0 {
				t.Errorf("a refused channel dialled the gateway %d time(s)", n)
			}
		})
	}
}

// For a system that is not a .vsp.json entry, only the real environment can
// acknowledge the channel: a SAP_RFC_ALLOW_PLAINTEXT that appeared later
// (from ./.env) does not count.
func TestRFCAllowPlaintextFromEnvIsShellOnly(t *testing.T) {
	saved := rfcPlaintextShellEnv
	t.Cleanup(func() { rfcPlaintextShellEnv = saved })

	rfcPlaintextShellEnv = ""
	t.Setenv("SAP_RFC_ALLOW_PLAINTEXT", "true") // as godotenv would set it
	if rfcAllowPlaintextFromEnv() {
		t.Error("a value that was not in the shell environment acknowledged plaintext RFC")
	}
	for v, want := range map[string]bool{"true": true, "1": true, "TRUE": true, "false": false, "0": false, "yes": false, "": false} {
		rfcPlaintextShellEnv = v
		if got := rfcAllowPlaintextFromEnv(); got != want {
			t.Errorf("SAP_RFC_ALLOW_PLAINTEXT=%q: got %v, want %v", v, got, want)
		}
	}
}
