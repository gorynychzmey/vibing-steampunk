package adt

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

// classNameRe is a class name as the class runner takes it: an optional
// namespace and up to 30 name characters.
var classNameRe = regexp.MustCompile(`^(/[A-Z0-9_]{1,10}/)?[A-Z0-9_]{1,30}$`)

// RunClass runs a class that implements IF_OO_ADT_CLASSRUN through ADT's
// class runner, as Eclipse does on F9, and returns what the class wrote to
// its output.
//
// It executes code on the system, so it is a workflow operation (W):
// read-only mode and a list of disallowed operations naming W refuse it
// before anything is sent, and with a package allowlist the class must be in
// an allowed package.
func (c *Client) RunClass(ctx context.Context, className string) (string, error) {
	name := strings.ToUpper(strings.TrimSpace(className))
	if !classNameRe.MatchString(name) {
		return "", fmt.Errorf("RunClass: %q is not a class name", className)
	}
	if err := c.checkSafety(OpWorkflow, "RunClass"); err != nil {
		return "", err
	}
	objectURL := "/sap/bc/adt/oo/classes/" + url.PathEscape(strings.ToLower(name))
	if err := c.checkObjectPackageSafety(ctx, objectURL, false); err != nil {
		return "", err
	}
	resp, err := c.transport.Request(ctx, "/sap/bc/adt/oo/classrun/"+url.PathEscape(name), &RequestOptions{
		Method: http.MethodPost,
		Accept: "text/plain",
	})
	if err != nil {
		return "", fmt.Errorf("running class %s: %w", name, err)
	}
	return string(resp.Body), nil
}
