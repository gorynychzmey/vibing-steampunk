package adt

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Running tests or checks executes code on the system, and debugging stops
// and inspects other sessions: both are refused under --read-only, and by
// their own letters in the operation lists.
func TestIsOperationAllowed_TestAndDebug(t *testing.T) {
	cases := []struct {
		name string
		cfg  SafetyConfig
		op   OperationType
		want bool
	}{
		{"read-only refuses tests", SafetyConfig{ReadOnly: true}, OpTest, false},
		{"read-only refuses debugging", SafetyConfig{ReadOnly: true}, OpDebug, false},
		{"T disallowed refuses tests", SafetyConfig{DisallowedOps: "T"}, OpTest, false},
		{"B disallowed refuses debugging", SafetyConfig{DisallowedOps: "B"}, OpDebug, false},
		{"allowlist without T refuses tests", SafetyConfig{AllowedOps: "RSQ"}, OpTest, false},
		{"allowlist without B refuses debugging", SafetyConfig{AllowedOps: "RSQT"}, OpDebug, false},
		{"unrestricted runs tests", SafetyConfig{}, OpTest, true},
		{"unrestricted debugs", SafetyConfig{}, OpDebug, true},
		// A non-modifying profile refuses debugging unless it is granted by name.
		{"no-update profile refuses debugging", SafetyConfig{DisallowedOps: "CDUA"}, OpDebug, false},
		{"no-update profile with B granted debugs", SafetyConfig{DisallowedOps: "CDUA", AllowedOps: "RSQB"}, OpDebug, true},
		{"read-only with B granted debugs", SafetyConfig{ReadOnly: true, AllowedOps: "RSQIB"}, OpDebug, true},
		{"read-only with B granted still refuses writes", SafetyConfig{ReadOnly: true, AllowedOps: "RSQIBU"}, OpUpdate, false},
		{"read-only with T listed still refuses tests", SafetyConfig{ReadOnly: true, AllowedOps: "RSQT"}, OpTest, false},
		{"dry run does not open debugging", SafetyConfig{DryRun: true, ReadOnly: true}, OpDebug, false},
		{"dry run does not open tests", SafetyConfig{DryRun: true, ReadOnly: true}, OpTest, false},
	}
	for _, tc := range cases {
		if got := tc.cfg.IsOperationAllowed(tc.op); got != tc.want {
			t.Errorf("%s: IsOperationAllowed(%c) = %v, want %v", tc.name, tc.op, got, tc.want)
		}
	}
}

// Every operation class declared in safety.go is passed to a check by at least
// one call site outside the tests, so a class the operator disables always
// disables something.
func TestEveryDeclaredOperationTypeIsChecked(t *testing.T) {
	fset := token.NewFileSet()
	declared := map[string]bool{}
	f, err := parser.ParseFile(fset, "safety.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range f.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok || g.Tok != token.CONST {
			continue
		}
		for _, spec := range g.Specs {
			vs := spec.(*ast.ValueSpec)
			if id, ok := vs.Type.(*ast.Ident); ok && id.Name == "OperationType" {
				for _, n := range vs.Names {
					declared[n.Name] = true
				}
			}
		}
	}
	if len(declared) == 0 {
		t.Fatal("found no OperationType constants")
	}

	used := map[string]bool{}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	err = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".git" || name == "vendor" || name == "testdata" || (strings.HasPrefix(name, ".") && path != root) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || path == filepath.Join(root, "pkg", "adt", "safety.go") {
			return nil
		}
		af, perr := parser.ParseFile(fset, path, nil, 0)
		if perr != nil {
			return nil
		}
		ast.Inspect(af, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.Ident:
				if declared[x.Name] {
					used[x.Name] = true
				}
			case *ast.SelectorExpr:
				if declared[x.Sel.Name] {
					used[x.Sel.Name] = true
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for name := range declared {
		if !used[name] {
			t.Errorf("operation type %s is declared but no call site checks it: wire it or remove it", name)
		}
	}
}

// Every debugger operation that sets up, drives or reads a session is refused
// where debugging is not granted, before anything is sent; teardown is not.
func TestDebuggerMethods_RefusedWithoutTheDebugGrant(t *testing.T) {
	ctx := context.Background()
	calls := map[string]func(c *Client) error{
		"SetExternalBreakpoint": func(c *Client) error {
			_, err := c.SetExternalBreakpoint(ctx, &BreakpointRequest{Breakpoints: []Breakpoint{NewLineBreakpoint("/sap/bc/adt/programs/programs/zdemo", 1)}})
			return err
		},
		"GetExternalBreakpoints": func(c *Client) error { _, err := c.GetExternalBreakpoints(ctx, "TESTUSER"); return err },
		"DebuggerListen":         func(c *Client) error { _, err := c.DebuggerListen(ctx, &ListenOptions{User: "TESTUSER"}); return err },
		"DebuggerCheckListener": func(c *Client) error {
			_, err := c.DebuggerCheckListener(ctx, &ListenOptions{User: "TESTUSER"})
			return err
		},
		"DebuggerAttach":       func(c *Client) error { _, err := c.DebuggerAttach(ctx, "ID", "TESTUSER"); return err },
		"DebuggerStep":         func(c *Client) error { _, err := c.DebuggerStep(ctx, DebugStepInto, ""); return err },
		"DebuggerGetStack":     func(c *Client) error { _, err := c.DebuggerGetStack(ctx, true); return err },
		"DebuggerGetVariables": func(c *Client) error { _, err := c.DebuggerGetVariables(ctx, []string{"LV_X"}); return err },
		"DebuggerGetChildVariables": func(c *Client) error {
			_, err := c.DebuggerGetChildVariables(ctx, []string{"@ROOT"})
			return err
		},
		"DebuggerGoToStack":     func(c *Client) error { return c.DebuggerGoToStack(ctx, "/x") },
		"DebuggerBatchRequest":  func(c *Client) error { _, err := c.DebuggerBatchRequest(ctx, nil); return err },
		"DebuggerStepWithBatch": func(c *Client) error { _, _, _, err := c.DebuggerStepWithBatch(ctx, DebugStepInto, ""); return err },
	}
	for _, safety := range []SafetyConfig{{ReadOnly: true}, {DisallowedOps: "B"}, {DisallowedOps: "CDUAWLT"}, {AllowedOps: "RSQ"}} {
		for name, call := range calls {
			c, mock := readOnlyMockClient(false)
			c.config.Safety = safety
			if err := call(c); err == nil || !strings.Contains(err.Error(), "debugging") {
				t.Errorf("%+v %s: want a debugging refusal, got %v", safety, name, err)
			}
			if len(mock.requests) != 0 {
				t.Errorf("%+v %s: sent %d request(s)", safety, name, len(mock.requests))
			}
		}
	}
	// Granted by name on a read-only profile, it reaches the system.
	c, mock := readOnlyMockClient(false)
	c.config.Safety = SafetyConfig{ReadOnly: true, AllowedOps: "RSQIB"}
	_, _ = c.GetExternalBreakpoints(ctx, "TESTUSER")
	if len(mock.requests) == 0 {
		t.Error("granted debugging never reached the system")
	}
}
