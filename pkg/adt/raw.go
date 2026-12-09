package adt

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// RawRequest sends one ADT request as given — method, path, query, headers,
// body — through the client's transport, with its session, CSRF token and
// cache, and returns the response as it came. It is the door for a resource
// this package has no method for yet: exploration, and the odd one-off.
func (c *Client) RawRequest(ctx context.Context, method, path string, query url.Values, accept, contentType string, body []byte, stateful bool) (*Response, error) {
	// First by what the request reaches (debugger, test runs, locks,
	// activation), then: a request that may write names a path, not an
	// object, so it is sent only where no restriction could apply to it
	// (SafetyConfig.CheckRawWrite).
	if err := c.checkRawRequest(method, path, query); err != nil {
		return nil, err
	}
	if err := c.config.Safety.CheckRawWrite(method, path); err != nil {
		return nil, err
	}
	return c.transport.Request(ctx, path, &RequestOptions{
		Method:      method,
		Query:       query,
		Accept:      accept,
		ContentType: contentType,
		Body:        body,
		Stateful:    stateful,
	})
}

// checkRawRequest classifies a raw request by what it reaches as well as by
// its method, so the door for one-off requests does not route around a gate
// a named method would apply:
//   - the ABAP and AMDP debugger is debugging (B), whatever the method;
//   - an ABAP Unit or ATC run, or an ATC worklist, is a test run (T);
//   - _action=LOCK / UNLOCK is a lock operation (L);
//   - an activation is A;
//   - any other method than GET or HEAD is an update (U), and is refused
//     under a package allowlist, because the package of a raw path cannot
//     be checked.
func (c *Client) checkRawRequest(method, path string, query url.Values) error {
	op := "RawRequest " + method
	pathOnly, rawQuery, _ := strings.Cut(path, "?")
	lower := strings.ToLower(pathOnly)
	// The query the request carries is the caller's plus any in the path;
	// merged into a copy, so the caller's values are not changed.
	merged := url.Values{}
	for k, v := range query {
		merged[k] = append([]string(nil), v...)
	}
	if q, err := url.ParseQuery(rawQuery); err == nil {
		for k, v := range q {
			merged[k] = append(merged[k], v...)
		}
	}
	query = merged
	read := method == http.MethodGet || method == http.MethodHead
	if strings.Contains(lower, "/debugger") {
		if err := c.checkSafety(OpDebug, op); err != nil {
			return err
		}
	}
	if strings.Contains(lower, "/abapunit/") || strings.Contains(lower, "/aunit/") ||
		(!read && (strings.Contains(lower, "/atc/runs") || strings.Contains(lower, "/atc/worklists"))) {
		if err := c.checkSafety(OpTest, op); err != nil {
			return err
		}
	}
	switch strings.ToUpper(query.Get("_action")) {
	case "LOCK", "UNLOCK":
		if err := c.checkSafety(OpLock, op); err != nil {
			return err
		}
	}
	if !read && strings.HasSuffix(strings.TrimSuffix(lower, "/"), "/activation") {
		if err := c.checkSafety(OpActivate, op); err != nil {
			return err
		}
	}
	if read {
		return nil
	}
	if err := c.checkSafety(OpUpdate, op); err != nil {
		return err
	}
	if len(c.config.Safety.AllowedPackages) > 0 {
		return fmt.Errorf("operation '%s' is blocked: a raw write's package cannot be checked against --allowed-packages %v", op, c.config.Safety.AllowedPackages)
	}
	return nil
}
