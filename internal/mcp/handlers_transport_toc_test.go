package mcp

import (
	"errors"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/oisee/vibing-steampunk/pkg/adt"
)

// A transport of copies that exists but is incomplete is reported with what
// was done, and marked as an error: an agent must not read it as success.
func TestTransportOfCopiesResult_PartialIsAnError(t *testing.T) {
	res := &adt.TransportOfCopiesResult{
		Source: "TRXK900121", Transport: "TRXK900125", Target: "QAS",
		CopiedFrom: []string{"TRXK900123"}, CopiedEntries: []string{"R3TR PROG ZDEMO_A"},
		Failed:        []adt.TransportOfCopiesFailure{{From: "TRXK900124", Entries: []string{"R3TR PROG ZDEMO_B"}, Error: "sy-subrc 8"}},
		ReleaseStatus: "not attempted: the copy is incomplete",
	}
	out := transportOfCopiesResult(res, errors.New("transport of copies TRXK900125 of TRXK900121 is incomplete"))
	if !out.IsError {
		t.Fatal("an incomplete transport of copies was returned as success")
	}
	text := out.Content[0].(mcp.TextContent).Text
	for _, want := range []string{"TRXK900125", "TRXK900123", "R3TR PROG ZDEMO_A", "TRXK900124", "R3TR PROG ZDEMO_B", "not attempted"} {
		if !strings.Contains(text, want) {
			t.Errorf("result lacks %q:\n%s", want, text)
		}
	}

	if ok := transportOfCopiesResult(&adt.TransportOfCopiesResult{Transport: "TRXK900125"}, nil); ok.IsError {
		t.Error("a complete copy was marked as an error")
	}
	if refused := transportOfCopiesResult(nil, errors.New("refused")); !refused.IsError {
		t.Error("a refusal was not marked as an error")
	}
}
