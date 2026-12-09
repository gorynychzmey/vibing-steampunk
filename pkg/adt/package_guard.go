package adt

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

// checkSafety checks if an operation is allowed by the safety configuration.
func (c *Client) checkSafety(op OperationType, opName string) error {
	return c.config.Safety.CheckOperation(op, opName)
}

// checkDebug is the gate of every debugger operation that sets up, drives or
// reads a debug session (OpDebug). Tearing one down -- deleting breakpoints,
// stopping a listener, detaching -- is not gated: it only ever reduces what is
// exposed.
func (c *Client) checkDebug(opName string) error {
	return c.checkSafety(OpDebug, opName)
}

// checkPackageSafety checks if operations on a package are allowed.
func (c *Client) checkPackageSafety(pkg string) error {
	return c.config.Safety.CheckPackage(pkg)
}

// checkObjectPackageSafety resolves the package for an existing object and
// validates it against the configured package whitelist. inLockSession sends
// the lookup in the session of the lock the calling write already holds (see
// getObjectPackage).
func (c *Client) checkObjectPackageSafety(ctx context.Context, objectURL string, inLockSession bool) error {
	if len(c.config.Safety.AllowedPackages) == 0 {
		return nil
	}

	pkg, err := c.getObjectPackage(ctx, objectURL, inLockSession)
	if err != nil {
		return fmt.Errorf("resolving package for %s: %w", normalizeObjectURLForPackageCheck(objectURL), err)
	}

	return c.checkPackageSafety(pkg)
}

// CheckObjectPackageByName checks the package an existing object is in
// against the configured package whitelist, for a caller that knows the
// object by its TADIR type and name rather than by an ADT URL (MoveObject,
// which reassigns the package through ZADT_VSP). It resolves the package the
// way checkObjectPackageSafety does, through the repository search, and fails
// closed when no hit of that type and name carries a package. Without a
// whitelist it does nothing and sends nothing.
func (c *Client) CheckObjectPackageByName(ctx context.Context, objectType, name string) error {
	if len(c.config.Safety.AllowedPackages) == 0 {
		return nil
	}
	objectType = strings.ToUpper(strings.TrimSpace(objectType))
	name = strings.ToUpper(strings.TrimSpace(name))
	results, err := c.SearchObjectByType(ctx, name, objectType, 50)
	if err != nil {
		return fmt.Errorf("resolving package for %s %s: %w", objectType, name, err)
	}
	for _, r := range results {
		kind, _, _ := strings.Cut(strings.ToUpper(r.Type), "/")
		if strings.EqualFold(r.Name, name) && kind == objectType && r.PackageName != "" {
			return c.checkPackageSafety(r.PackageName)
		}
	}
	// The repository search knows only what ADT models. Smart Forms (SSFO),
	// SAPscript forms (FORM) and other objects ADT has no editor for are in
	// TADIR all the same, with their package: read it there.
	pkg, terr := c.tadirPackage(ctx, objectType, name)
	if terr != nil {
		return fmt.Errorf("resolving package for %s %s: package metadata not found (TADIR: %v)", objectType, name, terr)
	}
	if pkg == "" {
		return fmt.Errorf("resolving package for %s %s: package metadata not found", objectType, name)
	}
	return c.checkPackageSafety(pkg)
}

// tadirPackage is the package TADIR records for R3TR objectType name, or ""
// when TADIR has no entry. It is the package check's own fixed lookup -- one
// key, nothing from the caller but a quoted name -- so it does not go through
// the freestyle-SQL gate, any more than the repository search does: refusing
// it would only turn a verifiable object into an unverifiable one.
func (c *Client) tadirPackage(ctx context.Context, objectType, name string) (string, error) {
	for _, r := range objectType {
		if (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '_' {
			return "", fmt.Errorf("object type %q", objectType)
		}
	}
	res, err := c.runQueryRaw(ctx, fmt.Sprintf(
		"SELECT devclass FROM tadir WHERE pgmid = 'R3TR' AND object = '%s' AND obj_name = '%s'",
		objectType, sqlQuote(name)), 1)
	if err != nil {
		return "", err
	}
	if res == nil || len(res.Rows) == 0 {
		return "", nil
	}
	return strings.TrimSpace(cell(res.Rows[0], "DEVCLASS")), nil
}

// checkTransportableEdit checks if editing objects that require transports is allowed.
func (c *Client) checkTransportableEdit(transport, opName string) error {
	return c.config.Safety.CheckTransportableEdit(transport, opName)
}

func (c *Client) getObjectPackage(ctx context.Context, objectURL string, inLockSession bool) (string, error) {
	normalized := normalizeObjectURLForPackageCheck(objectURL)
	objectName, err := objectNameFromURL(normalized)
	if err != nil {
		return "", err
	}

	// inLockSession is set when the write that runs this lookup carries a
	// caller-supplied lock handle (MutationContext.LockHandle): its gate then
	// runs after the LOCK, and the lookup is sent stateful so it joins that
	// lock's context instead of relying on stateless-request isolation to leave
	// the context alone. It follows the handle, not the age of any lock record,
	// so neither a long-held lock nor a stale unrelated record changes it.
	results, err := c.searchObjectByType(ctx, objectName, "", 20, inLockSession)
	if err != nil {
		return "", err
	}

	canonicalURL := canonicalizeObjectURL(normalized)
	for _, result := range results {
		if result.PackageName == "" {
			continue
		}
		if canonicalizeObjectURL(result.URI) == canonicalURL {
			return result.PackageName, nil
		}
	}

	return "", fmt.Errorf("package metadata not found")
}

func normalizeObjectURLForPackageCheck(objectURL string) string {
	normalized := strings.TrimSuffix(objectURL, "/")

	if strings.HasSuffix(normalized, "/source/main") {
		normalized = strings.TrimSuffix(normalized, "/source/main")
	}

	// An include of a class (/oo/classes/ZCL_FOO/includes/testclasses) or of
	// a function group (/functions/groups/ZFG/includes/LZFGTOP) belongs to
	// its parent, which is what the package lookup names. Nothing else is
	// cut: /programs/includes/NAME is the include collection itself, and a
	// remainder that is not one plain name is left whole, so the lookup
	// names exactly what the request addresses (and fails closed when that
	// is no object).
	if idx := strings.Index(normalized, "/includes/"); idx >= 0 {
		prefix, rest := normalized[:idx], normalized[idx+len("/includes/"):]
		if isIncludeParent(prefix) && rest != "" && !strings.Contains(rest, "/") && !strings.Contains(rest, "%") {
			return prefix
		}
	}

	return normalized
}

// isIncludeParent reports whether prefix is the URL of a class or a function
// group: <...>/oo/classes/<name> or <...>/functions/groups/<name>.
func isIncludeParent(prefix string) bool {
	i := strings.LastIndex(prefix, "/")
	if i <= 0 || i == len(prefix)-1 {
		return false
	}
	collection := strings.ToLower(prefix[:i])
	return strings.HasSuffix(collection, "/oo/classes") || strings.HasSuffix(collection, "/functions/groups")
}

// ValidateObjectURL refuses an object URL that does not name one resource
// plainly: a "." or ".." segment, an empty segment, a percent-encoded dot,
// percent or slash that decodes into a dot segment, a backslash, or a query
// or fragment. The package check and the request must address the same
// object, and a reference the server would rewrite cannot promise that, so
// it is refused rather than normalised. A namespaced name keeps its encoded
// slashes (/oo/classes/%2fNS%2fCL_X).
func ValidateObjectURL(objectURL string) error {
	if objectURL == "" {
		return nil
	}
	if strings.ContainsAny(objectURL, "?#\\") {
		return fmt.Errorf("invalid object URL %q: query, fragment or backslash", objectURL)
	}
	lower := strings.ToLower(objectURL)
	for _, enc := range []string{"%2e", "%25", "%5c", "%3f", "%23"} {
		if strings.Contains(lower, enc) {
			return fmt.Errorf("invalid object URL %q: encoded %s", objectURL, enc)
		}
	}
	trimmed := strings.TrimPrefix(strings.TrimSuffix(objectURL, "/"), "/")
	for _, seg := range strings.Split(trimmed, "/") {
		if seg == "" {
			return fmt.Errorf("invalid object URL %q: empty path segment", objectURL)
		}
	}
	return rejectDotSegments(objectURL)
}

// rejectDotSegments refuses a URL path with a "." or ".." segment, raw or
// after one round of percent-decoding (which also splits an encoded slash).
func rejectDotSegments(path string) error {
	for _, seg := range strings.Split(path, "/") {
		if seg == "." || seg == ".." {
			return fmt.Errorf("invalid path %q: dot segment", path)
		}
		decoded, err := url.PathUnescape(seg)
		if err != nil {
			return fmt.Errorf("invalid path %q: %w", path, err)
		}
		if decoded == seg {
			continue
		}
		for _, part := range strings.FieldsFunc(decoded, func(r rune) bool { return r == '/' || r == '\\' }) {
			if part == "." || part == ".." {
				return fmt.Errorf("invalid path %q: encoded dot segment", path)
			}
		}
	}
	return nil
}

func canonicalizeObjectURL(objectURL string) string {
	normalized := normalizeObjectURLForPackageCheck(objectURL)
	if decoded, err := url.PathUnescape(normalized); err == nil {
		normalized = decoded
	}
	return strings.ToLower(strings.TrimSuffix(normalized, "/"))
}

func objectNameFromURL(objectURL string) (string, error) {
	normalized := normalizeObjectURLForPackageCheck(objectURL)
	parts := strings.Split(strings.Trim(normalized, "/"), "/")
	if len(parts) == 0 {
		return "", fmt.Errorf("invalid object URL")
	}

	name, err := url.PathUnescape(parts[len(parts)-1])
	if err != nil {
		return "", fmt.Errorf("decoding object name: %w", err)
	}
	if name == "" {
		return "", fmt.Errorf("invalid object URL")
	}

	return strings.ToUpper(name), nil
}

// AllowPackageTemporarily adds a package to the allowed list for the duration of
// an install/bootstrap operation. Returns a cleanup function that removes it.
// This is used by the ZADT_VSP install, a self-contained bootstrap of vsp's
// own objects into its own package, which should not be blocked by
// SAP_ALLOWED_PACKAGES restrictions.
//
// It adds exactly one package, matched by name: a value with a wildcard or
// any other character a package name cannot hold is refused, so it can never
// widen the list beyond that package. Callers pass a fixed package, never one
// a caller of theirs chose.
func (c *Client) AllowPackageTemporarily(pkg string) (func(), error) {
	pkg = strings.ToUpper(strings.TrimSpace(pkg))
	if !IsPlainPackageName(pkg) {
		return nil, fmt.Errorf("package %q is not a single package name", pkg)
	}

	// If no package restrictions are configured, nothing to do
	if len(c.config.Safety.AllowedPackages) == 0 {
		return func() {}, nil
	}

	// If already allowed, nothing to do
	if c.config.Safety.IsPackageAllowed(pkg) {
		return func() {}, nil
	}

	// Add to allowed packages
	c.config.Safety.AllowedPackages = append(c.config.Safety.AllowedPackages, pkg)

	// Return cleanup function
	return func() {
		// Remove the temporarily added package
		for i, p := range c.config.Safety.AllowedPackages {
			if strings.EqualFold(p, pkg) {
				c.config.Safety.AllowedPackages = append(
					c.config.Safety.AllowedPackages[:i],
					c.config.Safety.AllowedPackages[i+1:]...,
				)
				return
			}
		}
	}, nil
}

// plainPackageName is one package: an optional leading $ or namespace, then
// letters, digits and underscores -- no wildcard.
var plainPackageName = regexp.MustCompile(`^(\$|/[A-Z0-9_]{1,10}/)?[A-Z0-9_]{1,30}$`)

// IsPlainPackageName reports whether pkg names exactly one package (no
// wildcard, no separator other than a namespace's slashes).
func IsPlainPackageName(pkg string) bool {
	return plainPackageName.MatchString(strings.ToUpper(strings.TrimSpace(pkg)))
}
