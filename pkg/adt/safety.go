package adt

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

// SafetyConfig defines protection parameters to prevent unintended system modifications
type SafetyConfig struct {
	// ReadOnly blocks all write operations (create, update, delete, activate)
	// When true, only read operations are allowed
	ReadOnly bool

	// BlockFreeSQL prevents execution of arbitrary SQL queries via RunQuery
	// Recommended for production to prevent accidental data access
	BlockFreeSQL bool

	// AllowedOps is a whitelist of operation types (if non-empty, only these are allowed)
	// Operation types:
	//   R - Read operations (GetClass, GetProgram, etc.)
	//   S - Search operations (SearchObject)
	//   Q - Query operations (GetTable, GetTableContents with predefined queries)
	//   F - Free SQL queries (RunQuery)
	//   C - Create operations (CreateObject, CreateTestInclude)
	//   U - Update operations (UpdateSource, UpdateClassInclude)
	//   D - Delete operations (DeleteObject)
	//   A - Activation operations (Activate)
	//   T - Test and check runs: ABAP Unit (RunUnitTests, coverage, traces
	//       that run tests, health analysis) and ATC runs. They execute code
	//       on the system, so --read-only refuses them too.
	//   L - Lock/Unlock operations (every lock mode, and unlock)
	//   I - Code intelligence (FindDefinition, CodeCompletion, etc.)
	//   W - Workflow operations (WriteClass, WriteProgram, CreateClassWithTests)
	//   X - Transport management (requires EnableTransports=true)
	//   B - Debugging: breakpoints, listeners, attaching, stepping, reading
	//       a stopped session's stack and variables (ADT, RFC and AMDP). It
	//       is a capability granted on purpose: refused under --read-only and
	//       on a profile that refuses changes (C, D, U, A or W disallowed)
	//       unless AllowedOps names B explicitly.
	// Example: "RSQ" = only reads, searches, and queries allowed
	AllowedOps string

	// DisallowedOps is a blacklist of operation types (takes precedence over AllowedOps)
	// Example: "CDUA" = block create, delete, update, activate
	DisallowedOps string

	// AllowedPackages restricts operations to specific packages (empty = all packages allowed)
	// Example: []string{"$TMP", "ZTEST", "Z*"} - only allow local and test packages
	// Supports wildcards: "Z*" matches all packages starting with Z
	AllowedPackages []string

	// DryRun mode - log operations but don't execute them (useful for testing)
	DryRun bool

	// EnableTransports explicitly enables transport management operations
	// By default false - requires conscious opt-in to work with transports
	// When false, all transport operations (create, release, list) are blocked
	EnableTransports bool

	// TransportReadOnly allows only read operations on transports (list, get)
	// When true, create/release/delete operations are blocked
	TransportReadOnly bool

	// AllowedTransports restricts transport operations to specific transports
	// Example: []string{"A4HK900110", "A4HK*", "DEV*"}
	// Supports wildcards: "A4HK*" matches all transports starting with A4HK
	// Empty = all transports allowed (within other restrictions)
	AllowedTransports []string

	// AllowTransportableEdits enables editing objects that require transport requests
	// By default false - only allows editing local objects ($TMP, $* packages)
	// When false:
	//   - Providing a transport parameter to EditSource/WriteSource will be rejected
	//   - Objects in transportable packages will fail at SAP level (no transport)
	// When true:
	//   - Transport parameter is accepted and passed to SAP
	//   - User takes responsibility for transport management
	// Use --allow-transportable-edits or SAP_ALLOW_TRANSPORTABLE_EDITS=true to enable
	AllowTransportableEdits bool

	// TransportChoice says what a write to a transportable object does when
	// no request is named: "auto" (or empty) picks one the way the editor
	// would — the object's own, else an open request of the user's that
	// fits — and creates one when none does and transports are enabled;
	// "off" leaves the choice to SAP, which generates a request per write.
	TransportChoice string
}

// DefaultSafetyConfig returns a safe default configuration (read-only, no free SQL)
func DefaultSafetyConfig() SafetyConfig {
	return SafetyConfig{
		ReadOnly:     true,
		BlockFreeSQL: true,
		AllowedOps:   "RSQI", // Read, Search, Query, Intelligence only
	}
}

// UnrestrictedSafetyConfig returns a configuration with no restrictions
// WARNING: Use with caution - allows all operations including destructive ones
func UnrestrictedSafetyConfig() SafetyConfig {
	return SafetyConfig{
		ReadOnly:     false,
		BlockFreeSQL: false,
		AllowedOps:   "", // Empty = all allowed
	}
}

// DevelopmentSafetyConfig returns a config suitable for development (local packages only)
func DevelopmentSafetyConfig() SafetyConfig {
	return SafetyConfig{
		ReadOnly:        false,
		BlockFreeSQL:    true,
		AllowedPackages: []string{"$TMP", "$TEST"},
	}
}

// OperationType represents different operation categories
type OperationType rune

const (
	OpRead         OperationType = 'R' // Read operations
	OpSearch       OperationType = 'S' // Search operations
	OpQuery        OperationType = 'Q' // Query operations (predefined)
	OpFreeSQL      OperationType = 'F' // Free SQL queries
	OpCreate       OperationType = 'C' // Create operations
	OpUpdate       OperationType = 'U' // Update operations
	OpDelete       OperationType = 'D' // Delete operations
	OpActivate     OperationType = 'A' // Activation
	OpTest         OperationType = 'T' // Unit tests
	OpLock         OperationType = 'L' // Lock/Unlock
	OpIntelligence OperationType = 'I' // Code intelligence
	OpWorkflow     OperationType = 'W' // High-level workflows
	OpTransport    OperationType = 'X' // Transport management (requires explicit opt-in)
	OpDebug        OperationType = 'B' // Debugging (explicitly granted where changes are refused)
)

// IsOperationAllowed checks if an operation type is allowed by the safety config
func (s *SafetyConfig) IsOperationAllowed(op OperationType) bool {
	opChar := rune(op)

	// Debugging is decided on its own: see isDebugAllowed.
	if op == OpDebug {
		return s.isDebugAllowed()
	}

	// Check DryRun - all operations are "allowed" but won't execute. A test
	// run cannot be dry: it executes the code it tests.
	if s.DryRun && op != OpTest {
		return true
	}

	// Check ReadOnly mode - blocks all write operations, and test and check
	// runs, which execute code on the system.
	if s.ReadOnly {
		writeOps := "CDUAWT" // Create, Delete, Update, Activate, Workflow, Test
		if strings.ContainsRune(writeOps, opChar) {
			return false
		}
	}

	// Check BlockFreeSQL
	if s.BlockFreeSQL && op == OpFreeSQL {
		return false
	}

	// Check EnableTransports - transport operations require explicit opt-in
	if op == OpTransport && !s.EnableTransports {
		return false
	}

	// Check DisallowedOps (blacklist takes precedence)
	if s.DisallowedOps != "" && strings.ContainsRune(s.DisallowedOps, opChar) {
		return false
	}

	// Check AllowedOps (whitelist)
	if s.AllowedOps != "" && !strings.ContainsRune(s.AllowedOps, opChar) {
		return false
	}

	return true
}

// isDebugAllowed decides OpDebug. Debugging stops a work process and shows
// its memory, someone else's included, so it is a capability granted on
// purpose rather than a read:
//   - DisallowedOps naming B refuses it, and so does an AllowedOps list that
//     does not name it;
//   - a non-modifying profile -- --read-only, or DisallowedOps refusing any
//     of C, D, U, A, W -- refuses it unless AllowedOps names B explicitly;
//   - otherwise it is allowed. DryRun does not open it: a debugger cannot be
//     driven dry.
func (s *SafetyConfig) isDebugAllowed() bool {
	granted := strings.ContainsRune(s.AllowedOps, rune(OpDebug))
	if strings.ContainsRune(s.DisallowedOps, rune(OpDebug)) {
		return false
	}
	if s.AllowedOps != "" && !granted {
		return false
	}
	nonModifying := s.ReadOnly || strings.ContainsAny(s.DisallowedOps, "CDUAW")
	if nonModifying && !granted {
		return false
	}
	return true
}

// CheckOperation returns an error if the operation is not allowed
func (s *SafetyConfig) CheckOperation(op OperationType, opName string) error {
	if !s.IsOperationAllowed(op) {
		if op == OpDebug {
			return fmt.Errorf("operation '%s' (type %c, debugging) is blocked by safety configuration: debugging is refused under --read-only and where changes are disallowed unless --allowed-ops names B", opName, op)
		}
		if s.ReadOnly && op == OpTest {
			return fmt.Errorf("operation '%s' (type %c) is blocked by safety configuration: read-only mode enabled (test and check runs execute code on the system)", opName, op)
		}
		return fmt.Errorf("operation '%s' (type %c) is blocked by safety configuration", opName, op)
	}
	return nil
}

// IsPackageAllowed checks if operations on a given package are allowed
func (s *SafetyConfig) IsPackageAllowed(pkg string) bool {
	// Empty AllowedPackages = all packages allowed
	if len(s.AllowedPackages) == 0 {
		return true
	}

	pkg = strings.ToUpper(pkg)

	for _, allowed := range s.AllowedPackages {
		allowed = strings.ToUpper(allowed)

		// Exact match
		if allowed == pkg {
			return true
		}

		// Wildcard match (e.g., "Z*" matches "ZTEST", "ZRAY", etc.)
		if strings.HasSuffix(allowed, "*") {
			prefix := strings.TrimSuffix(allowed, "*")
			if strings.HasPrefix(pkg, prefix) {
				return true
			}
		}
	}

	return false
}

// CheckPackage returns an error if the package is not allowed
func (s *SafetyConfig) CheckPackage(pkg string) error {
	if !s.IsPackageAllowed(pkg) {
		return fmt.Errorf("operations on package '%s' are blocked by safety configuration (allowed: %v)",
			pkg, s.AllowedPackages)
	}
	return nil
}

// IsTransportAllowed checks if operations on a given transport are allowed
func (s *SafetyConfig) IsTransportAllowed(transport string) bool {
	// First check if transports are enabled at all
	if !s.EnableTransports {
		return false
	}
	return s.isTransportInWhitelist(transport)
}

// IsTransportWriteAllowed checks if write operations on transports are allowed
func (s *SafetyConfig) IsTransportWriteAllowed() bool {
	if !s.EnableTransports {
		return false
	}
	return !s.TransportReadOnly
}

// CheckTransport returns an error if the transport operation is not allowed
func (s *SafetyConfig) CheckTransport(transport, opName string, isWrite bool) error {
	// A named request must be well-formed before any other decision: the
	// allowlist matches it, and the operation puts it into a URL.
	if transport != "" && transport != "*" {
		if err := ValidateTransportNumber(transport); err != nil {
			return fmt.Errorf("operation '%s': %w", opName, err)
		}
	}

	// For read operations (ListTransports, GetTransport), allow if:
	// - EnableTransports is true, OR
	// - AllowTransportableEdits is true (user needs to discover transports)
	if !isWrite && (s.EnableTransports || s.AllowTransportableEdits) {
		// Read operation allowed, check transport whitelist if specified
		if transport != "" && transport != "*" && len(s.AllowedTransports) > 0 {
			if !s.isTransportInWhitelist(transport) {
				return fmt.Errorf("operation '%s' on transport '%s' is blocked by safety configuration (allowed: %v)",
					opName, transport, s.AllowedTransports)
			}
		}
		return nil
	}

	// For write operations or when neither flag is set, require EnableTransports
	if !s.EnableTransports {
		if s.AllowTransportableEdits && isWrite {
			return fmt.Errorf("transport write operation '%s' requires --enable-transports flag (--allow-transportable-edits only enables read operations)", opName)
		}
		return fmt.Errorf("transport operation '%s' is blocked: transports not enabled (use --enable-transports or SAP_ENABLE_TRANSPORTS=true)", opName)
	}

	// Check write permissions. --read-only covers transports too: creating,
	// releasing, deleting, merging or moving a request changes the system as
	// surely as an edit does.
	if isWrite && s.ReadOnly {
		return fmt.Errorf("transport write operation '%s' is blocked: read-only mode enabled", opName)
	}
	if isWrite && s.TransportReadOnly {
		return fmt.Errorf("transport write operation '%s' is blocked: transport read-only mode enabled", opName)
	}

	// Check transport whitelist (only for specific transport operations, not for list)
	if transport != "" && transport != "*" && len(s.AllowedTransports) > 0 {
		if !s.IsTransportAllowed(transport) {
			return fmt.Errorf("operation '%s' on transport '%s' is blocked by safety configuration (allowed: %v)",
				opName, transport, s.AllowedTransports)
		}
	}

	return nil
}

// CheckTransportableEdit returns an error if editing transportable objects is not allowed
// This should be called when a transport parameter is provided to write operations
func (s *SafetyConfig) CheckTransportableEdit(transport, opName string) error {
	if transport == "" {
		return nil // No transport = local object, always allowed
	}
	if err := ValidateTransportNumber(transport); err != nil {
		return fmt.Errorf("operation '%s': %w", opName, err)
	}

	if !s.AllowTransportableEdits {
		return fmt.Errorf(
			"operation '%s' with transport '%s' is blocked: editing transportable objects is disabled.\n"+
				"Objects in transportable packages require explicit opt-in.\n"+
				"Use --allow-transportable-edits or SAP_ALLOW_TRANSPORTABLE_EDITS=true to enable.\n"+
				"WARNING: This allows modifications to non-local objects that may affect production systems.",
			opName, transport)
	}

	// If transportable edits are allowed, also check transport whitelist
	if len(s.AllowedTransports) > 0 && !s.isTransportInWhitelist(transport) {
		return fmt.Errorf("operation '%s' with transport '%s' is blocked by safety configuration (allowed transports: %v)",
			opName, transport, s.AllowedTransports)
	}

	return nil
}

// isTransportInWhitelist checks if a transport matches the AllowedTransports whitelist
// This is a helper that doesn't check EnableTransports (unlike IsTransportAllowed)
//
// The value must be a well-formed request number (ValidateTransportNumber):
// anything else matches no entry, so a value that starts with an allowed
// prefix and goes on with path or query syntax is not admitted. An entry is a
// request number, or a prefix of request-number characters followed by '*'
// (a lone '*' allows every request); an entry of any other shape matches
// nothing.
func (s *SafetyConfig) isTransportInWhitelist(transport string) bool {
	number, err := NormalizeTransportNumber(transport)
	if err != nil {
		return false
	}
	if len(s.AllowedTransports) == 0 {
		return true // Empty whitelist = all allowed
	}

	for _, allowed := range s.AllowedTransports {
		allowed = strings.ToUpper(strings.TrimSpace(allowed))
		prefix, wildcard := strings.CutSuffix(allowed, "*")
		if !transportAllowEntryRe.MatchString(prefix) {
			continue
		}
		if wildcard {
			if strings.HasPrefix(number, prefix) {
				return true
			}
		} else if prefix == number {
			return true
		}
	}

	return false
}

// transportAllowEntryRe is the part of an AllowedTransports entry before an
// optional trailing '*': request-number characters only, or nothing at all.
var transportAllowEntryRe = regexp.MustCompile(`^[A-Z0-9]{0,10}$`)

// NormalizeTransportNumber trims and upper-cases a transport request (or
// task) number and checks it against the request number format,
// <SID>K<6 alphanumerics> -- the same expression transport import uses. It is
// the one validation every component that accepts a request number shares:
// the value goes into URL paths and query strings, so it is refused rather
// than escaped or normalised when it carries anything else.
func NormalizeTransportNumber(transport string) (string, error) {
	number := strings.ToUpper(strings.TrimSpace(transport))
	if !requestRe.MatchString(number) {
		return "", fmt.Errorf("transport request number %q is not <SID>K followed by 6 letters or digits (e.g. A4HK900001)", transport)
	}
	return number, nil
}

// ValidateTransportNumber reports whether transport is a well-formed request
// number; see NormalizeTransportNumber.
func ValidateTransportNumber(transport string) error {
	_, err := NormalizeTransportNumber(transport)
	return err
}

// String returns a human-readable description of the safety configuration
func (s *SafetyConfig) String() string {
	var parts []string

	if s.ReadOnly {
		parts = append(parts, "READ-ONLY")
	}

	if s.BlockFreeSQL {
		parts = append(parts, "NO-FREE-SQL")
	}

	if s.DryRun {
		parts = append(parts, "DRY-RUN")
	}

	if s.AllowedOps != "" {
		parts = append(parts, fmt.Sprintf("AllowedOps=%s", s.AllowedOps))
	}

	if s.DisallowedOps != "" {
		parts = append(parts, fmt.Sprintf("DisallowedOps=%s", s.DisallowedOps))
	}

	if len(s.AllowedPackages) > 0 {
		parts = append(parts, fmt.Sprintf("AllowedPackages=%v", s.AllowedPackages))
	}

	if s.EnableTransports {
		parts = append(parts, "TRANSPORTS-ENABLED")
		if s.TransportReadOnly {
			parts = append(parts, "TRANSPORT-READ-ONLY")
		}
		if len(s.AllowedTransports) > 0 {
			parts = append(parts, fmt.Sprintf("AllowedTransports=%v", s.AllowedTransports))
		}
	}

	if s.AllowTransportableEdits {
		parts = append(parts, "TRANSPORTABLE-EDITS-ALLOWED")
	}

	if len(parts) == 0 {
		return "UNRESTRICTED"
	}

	return strings.Join(parts, ", ")
}

// rawWriteOps are the operation types a raw request that writes may amount
// to: a PUT may update source, a POST may lock, create, activate or run
// anything, a DELETE deletes.
var rawWriteOps = []OperationType{OpCreate, OpUpdate, OpDelete, OpActivate, OpLock, OpWorkflow}

// CheckRawWrite decides whether a raw request (one sent by method and path,
// such as `vsp adt request` or a request through the RFC tunnel) may be sent.
// GET, HEAD and OPTIONS only read and always may. Anything else names a path,
// not an object: the package and transport allowlists and the per-operation
// lists have nothing to match, so such a request is allowed only where none
// of them restrict anything it could do.
func (s *SafetyConfig) CheckRawWrite(method, path string) error {
	m := strings.ToUpper(strings.TrimSpace(method))
	switch m {
	case "GET", "HEAD", "OPTIONS":
		return nil
	}
	const why = "a raw request names a path, not an object, so it is sent only where no restriction could apply to it"
	name := "raw " + m + " " + path
	for _, op := range rawWriteOps {
		if err := s.CheckOperation(op, name); err != nil {
			return fmt.Errorf("%w; %s", err, why)
		}
	}
	if len(s.AllowedPackages) > 0 {
		return fmt.Errorf("operation '%s' is blocked by safety configuration: allowed packages are set; %s", name, why)
	}
	// Any write may name a request (corrNr), so a transport restriction
	// applies to all of them; the transport organizer itself also needs the
	// transport opt-in.
	if s.TransportReadOnly || len(s.AllowedTransports) > 0 {
		return fmt.Errorf("operation '%s' is blocked by safety configuration: transports are restricted; %s", name, why)
	}
	if rawTransportPath(path) {
		if err := s.CheckOperation(OpTransport, name); err != nil {
			return fmt.Errorf("%w; %s", err, why)
		}
	}
	return nil
}

// rawTransportPath says whether a raw request's path may reach the transport
// organizer. It errs on the side of yes: the path is unescaped until it stops
// changing, and a segment "cts", a segment mentioning "transport", a dot
// segment or a backslash counts.
func rawTransportPath(path string) bool {
	p := path
	for i := 0; i < 4; i++ {
		u, err := url.PathUnescape(p)
		if err != nil {
			return true
		}
		if u == p {
			break
		}
		p = u
	}
	p, _, _ = strings.Cut(strings.ToLower(p), "?")
	if strings.Contains(p, "\\") {
		return true
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "cts" || seg == "." || seg == ".." || strings.Contains(seg, "transport") {
			return true
		}
	}
	return false
}
