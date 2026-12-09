package adt

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

// readOnlyMockClient is a client whose transport records every request; with
// readOnly set, it refuses writes.
func readOnlyMockClient(readOnly bool) (*Client, *mockTransportClient) {
	mock := &mockTransportClient{responses: map[string]*http.Response{}}
	cfg := NewConfig("https://sap.example.com:44300", "user", "pass")
	cfg.Safety.ReadOnly = readOnly
	return NewClientWithTransport(cfg, NewTransportWithClient(cfg, mock)), mock
}

// assertReadOnlyRefusal runs op on a read-only client and on a writable one:
// the first must be refused before any request, the second must send.
func assertReadOnlyRefusal(t *testing.T, op func(*Client) error) {
	t.Helper()
	c, mock := readOnlyMockClient(true)
	err := op(c)
	if err == nil || !strings.Contains(err.Error(), "is blocked") {
		t.Fatalf("want a safety refusal, got %v", err)
	}
	if len(mock.requests) != 0 {
		t.Errorf("a refused operation sent %d request(s)", len(mock.requests))
	}
	c, mock = readOnlyMockClient(false)
	if err := op(c); err != nil && strings.Contains(err.Error(), "blocked") {
		t.Fatalf("refused without --read-only: %v", err)
	}
	if len(mock.requests) == 0 {
		t.Error("never reached SAP without --read-only")
	}
}

func TestServiceBindingPublish_RefusedUnderReadOnly(t *testing.T) {
	ctx := context.Background()
	t.Run("publish", func(t *testing.T) {
		assertReadOnlyRefusal(t, func(c *Client) error {
			_, err := c.PublishServiceBinding(ctx, "ZDEMO_SB", "0001")
			return err
		})
	})
	t.Run("unpublish", func(t *testing.T) {
		assertReadOnlyRefusal(t, func(c *Client) error {
			_, err := c.UnpublishServiceBinding(ctx, "ZDEMO_SB", "0001")
			return err
		})
	})
}

func TestSetPrettyPrinterSettings_RefusedUnderReadOnly(t *testing.T) {
	assertReadOnlyRefusal(t, func(c *Client) error {
		return c.SetPrettyPrinterSettings(context.Background(), &PrettyPrinterSettings{Indentation: true, Style: "keywordUpper"})
	})
}

// Under --read-only no unit test run is allowed: a run executes code on the
// system, whatever risk level its classes declare.
func TestRunUnitTests_RefusedUnderReadOnly(t *testing.T) {
	ctx := context.Background()
	for name, flags := range map[string]*UnitTestRunFlags{
		"dangerous": {Harmless: true, Dangerous: true, Short: true},
		"critical":  {Harmless: true, Critical: true, Short: true},
		"harmless":  nil,
	} {
		t.Run(name, func(t *testing.T) {
			c, mock := readOnlyMockClient(true)
			_, err := c.RunUnitTests(ctx, "/sap/bc/adt/oo/classes/zcl_demo", flags)
			if err == nil || !strings.Contains(err.Error(), "read-only mode enabled") {
				t.Fatalf("want a read-only refusal, got %v", err)
			}
			if len(mock.requests) != 0 {
				t.Errorf("a refused test run sent %d request(s)", len(mock.requests))
			}
		})
	}
	t.Run("dangerous without read-only", func(t *testing.T) {
		c, mock := readOnlyMockClient(false)
		flags := UnitTestRunFlags{Harmless: true, Dangerous: true, Short: true}
		if _, err := c.RunUnitTests(ctx, "/sap/bc/adt/oo/classes/zcl_demo", &flags); err != nil && strings.Contains(err.Error(), "blocked") {
			t.Fatalf("refused without --read-only: %v", err)
		}
		if len(mock.requests) == 0 {
			t.Error("never reached SAP")
		}
	})
}

// The operation list governs test runs too: T disallowed refuses every run,
// and U disallowed refuses one that includes dangerous or critical tests,
// which may change data.
func TestRunUnitTests_HonoursOperationList(t *testing.T) {
	ctx := context.Background()
	c, mock := readOnlyMockClient(false)
	c.config.Safety.DisallowedOps = "T"
	if _, err := c.RunUnitTests(ctx, "/sap/bc/adt/oo/classes/zcl_demo", nil); err == nil || !strings.Contains(err.Error(), "type T") {
		t.Errorf("T disallowed: got %v", err)
	}
	if _, err := c.GetCodeCoverage(ctx, "/sap/bc/adt/oo/classes/zcl_demo", nil); err == nil {
		t.Error("T disallowed: coverage ran")
	}
	if _, err := c.RunATCCheck(ctx, "/sap/bc/adt/oo/classes/zcl_demo", "", 10); err == nil {
		t.Error("T disallowed: ATC ran")
	}
	if _, err := c.CreateATCRun(ctx, "WL", "/sap/bc/adt/oo/classes/zcl_demo", 10); err == nil {
		t.Error("T disallowed: ATC run created")
	}
	c.config.Safety.DisallowedOps = "CDUAWL"
	flags := UnitTestRunFlags{Harmless: true, Dangerous: true, Short: true}
	if _, err := c.RunUnitTests(ctx, "/sap/bc/adt/oo/classes/zcl_demo", &flags); err == nil || !strings.Contains(err.Error(), "dangerous") {
		t.Errorf("U disallowed, dangerous tests: got %v", err)
	}
	if len(mock.requests) != 0 {
		t.Errorf("refused runs sent %d request(s)", len(mock.requests))
	}
}

// An ATC run is refused under --read-only before the worklist is created.
func TestATC_RefusedUnderReadOnly(t *testing.T) {
	ctx := context.Background()
	assertReadOnlyRefusal(t, func(c *Client) error {
		_, err := c.RunATCCheck(ctx, "/sap/bc/adt/oo/classes/zcl_demo", "", 10)
		return err
	})
	assertReadOnlyRefusal(t, func(c *Client) error {
		_, err := c.GetATCCheckVariant(ctx, "DEFAULT")
		return err
	})
}

// Under --read-only only a READ lock is allowed. A MODIFY lock (or any other
// mode, known or not) serves no write and strands an SM12 entry.
func TestLockObject_ModifyRefusedUnderReadOnly(t *testing.T) {
	ctx := context.Background()
	for _, mode := range []string{"MODIFY", "", "modify", "EXCLUSIVE", "SOMETHING_NEW"} {
		t.Run("mode "+mode, func(t *testing.T) {
			assertReadOnlyRefusal(t, func(c *Client) error {
				_, err := c.LockObject(ctx, "/sap/bc/adt/programs/programs/zdemo", mode)
				return err
			})
		})
	}
	t.Run("READ", func(t *testing.T) {
		c, mock := readOnlyMockClient(true)
		_, err := c.LockObject(ctx, "/sap/bc/adt/programs/programs/zdemo", "READ")
		if err != nil && strings.Contains(err.Error(), "blocked") {
			t.Fatalf("a READ lock was refused: %v", err)
		}
		if len(mock.requests) == 0 {
			t.Error("a READ lock never reached SAP")
		}
	})
}

// Overwriting a variable in a live program is refused under --read-only. This
// is the ADT-client helper behind the Lua bindings forceReplay,
// injectCheckpoint and replayFromStep. Lua's setVariable uses the debug
// session (saprfc.Debugger.SetVariable) instead, and is gated in the engine.
func TestDebuggerSetVariableValue_RefusedUnderReadOnly(t *testing.T) {
	assertReadOnlyRefusal(t, func(c *Client) error {
		_, err := c.DebuggerSetVariableValue(context.Background(), "LV_COUNT", "42")
		return err
	})
}

// GetCodeCoverage posts the same ABAP Unit run as RunUnitTests, so it takes
// the same rule: no run under --read-only.
func TestGetCodeCoverage_RefusedUnderReadOnly(t *testing.T) {
	ctx := context.Background()
	for name, flags := range map[string]*UnitTestRunFlags{
		"dangerous": {Harmless: true, Dangerous: true, Short: true},
		"critical":  {Harmless: true, Critical: true, Short: true},
		"harmless":  nil,
	} {
		t.Run(name, func(t *testing.T) {
			c, mock := readOnlyMockClient(true)
			_, err := c.GetCodeCoverage(ctx, "/sap/bc/adt/oo/classes/zcl_demo", flags)
			if err == nil || !strings.Contains(err.Error(), "read-only mode enabled") {
				t.Fatalf("want a read-only refusal, got %v", err)
			}
			if len(mock.requests) != 0 {
				t.Errorf("a refused coverage run sent %d request(s)", len(mock.requests))
			}
		})
	}
}

// Workflows that end in a test run check the test-run gate before their
// first request, so a refused run leaves nothing behind.
func TestTestRunningWorkflows_RefuseUpFront(t *testing.T) {
	ctx := context.Background()
	c, mock := readOnlyMockClient(false)
	c.config.Safety.DisallowedOps = "T"
	if _, err := c.ExecuteABAP(ctx, "lv_result = 1.", nil); err == nil || !strings.Contains(err.Error(), "type T") {
		t.Errorf("ExecuteABAP: got %v", err)
	}
	if _, err := c.CreateClassWithTests(ctx, "ZCL_DEMO_T", "demo", "$TMP", "CLASS zcl_demo_t DEFINITION. ENDCLASS.", "", ""); err == nil || !strings.Contains(err.Error(), "type T") {
		t.Errorf("CreateClassWithTests: got %v", err)
	}
	if _, err := c.TraceExecution(ctx, &TraceExecutionOptions{RunTests: true, TestObjectURI: "/sap/bc/adt/oo/classes/zcl_demo_t"}); err == nil || !strings.Contains(err.Error(), "type T") {
		t.Errorf("TraceExecution: got %v", err)
	}
	c.config.Safety.DisallowedOps = "CDUA"
	if _, err := c.ExecuteABAP(ctx, "lv_result = 1.", &ExecuteABAPOptions{RiskLevel: "dangerous"}); err == nil {
		t.Error("ExecuteABAP dangerous with U disallowed: accepted")
	}
	if len(mock.requests) != 0 {
		t.Errorf("refused workflows sent %d request(s)", len(mock.requests))
	}
}
