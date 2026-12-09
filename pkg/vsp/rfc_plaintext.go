package vsp

import (
	"os"
	"strconv"
	"strings"
)

// rfcPlaintextShellEnv is SAP_RFC_ALLOW_PLAINTEXT as the process environment
// had it, read before ./.env is loaded. A project's .env must not be able to
// acknowledge, on the user's behalf, that the RFC password may cross the
// network unencrypted; like SAP_TRANSPORT_CMD, it is taken from the real
// environment only.
var rfcPlaintextShellEnv = os.Getenv("SAP_RFC_ALLOW_PLAINTEXT")

// rfcAllowPlaintextFromEnv is the acknowledgement of an unencrypted classic
// RFC channel for a system that is not a .vsp.json entry (an entry carries
// its own rfc_allow_plaintext, and the environment does not speak for it).
func rfcAllowPlaintextFromEnv() bool {
	v, err := strconv.ParseBool(strings.TrimSpace(rfcPlaintextShellEnv))
	return err == nil && v
}
