package mcp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
)

// fileIOServer is a server whose SAP counts every request it receives.
func fileIOServer(t *testing.T, mode string) (*Server, *atomic.Int64) {
	t.Helper()
	var n atomic.Int64
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		w.Header().Set("X-CSRF-Token", "t")
		_, _ = w.Write([]byte("REPORT zdemo.\n"))
	}))
	t.Cleanup(ts.Close)
	return NewServer(&Config{BaseURL: ts.URL, Username: "u", Password: "p", Client: "001", Language: "EN", Mode: mode}), &n
}

// The file-based tools read and write only inside the server's working
// directory, on every entry point: the dedicated tools (DeployFromFile and
// its alias ImportFromFile share one handler, as do SaveToFile and
// ExportToFile) and the universal tool's edit and system routes.
func TestFileToolsRefusePathsOutsideTheWorkingDirectory(t *testing.T) {
	root := t.TempDir()
	ws := filepath.Join(root, "ws")
	outside := filepath.Join(root, "outside")
	for _, d := range []string{ws, outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	secret := filepath.Join(outside, "zsecret.prog.abap")
	if err := os.WriteFile(secret, []byte("REPORT zsecret.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(ws, "zlink.prog.abap")); err != nil {
		t.Fatal(err)
	}
	// Links inside the working directory to what the name rules keep out.
	if err := os.WriteFile(filepath.Join(ws, ".env"), []byte("SAP_PASSWORD=x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(ws, ".env"), filepath.Join(ws, "zenv.prog.abap")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(ws, ".vscode"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(ws, ".vscode"), filepath.Join(ws, "editor")); err != nil {
		t.Fatal(err)
	}
	t.Chdir(ws)

	deployPaths := []string{secret, "../outside/zsecret.prog.abap", "zlink.prog.abap", "zenv.prog.abap", "/proc/self/environ"}
	saveDirs := []string{outside, "../outside", ".git/hooks", "editor"}

	s, n := fileIOServer(t, "expert")
	call := func(h func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error), args map[string]any) string {
		res, err := h(context.Background(), newRequest(args))
		if err != nil {
			t.Fatal(err)
		}
		if !res.IsError {
			t.Fatalf("args %v: want a refusal, got %q", args, resultText(res))
		}
		return resultText(res)
	}
	universal := func(action string, params map[string]any) string {
		res, err := s.handleUniversalTool(context.Background(), newRequest(map[string]any{"action": action, "params": params}))
		if err != nil {
			t.Fatal(err)
		}
		if !res.IsError {
			t.Fatalf("%s %v: want a refusal, got %q", action, params, resultText(res))
		}
		return resultText(res)
	}
	wantRefusal := func(where, text string) {
		t.Helper()
		if !strings.Contains(text, "local file path refused") {
			t.Errorf("%s: want a path refusal, got %q", where, text)
		}
	}

	for _, p := range deployPaths {
		wantRefusal("DeployFromFile "+p, call(s.handleDeployFromFile, map[string]any{"file_path": p, "package_name": "$TMP"}))
		for _, action := range []string{"edit", "system"} {
			wantRefusal(action+" deploy_from_file "+p, universal(action, map[string]any{"type": "deploy_from_file", "file_path": p, "package_name": "$TMP"}))
		}
	}
	for _, d := range saveDirs {
		wantRefusal("SaveToFile "+d, call(s.handleSaveToFile, map[string]any{"objType": "PROG/P", "objectName": "ZDEMO", "outputPath": d}))
		wantRefusal("ExportToFile "+d, call(s.handleSaveToFile, map[string]any{"object_type": "CLAS", "object_name": "ZCL_DEMO", "output_dir": d, "include": "testclasses"}))
		for _, action := range []string{"edit", "system"} {
			wantRefusal(action+" save_to_file "+d, universal(action, map[string]any{"type": "save_to_file", "object_type": "PROG", "object_name": "ZDEMO", "output_dir": d}))
		}
	}
	if got := n.Load(); got != 0 {
		t.Errorf("refused paths still sent %d request(s) to SAP", got)
	}
	if b, _ := os.ReadFile(secret); string(b) != "REPORT zsecret.\n" {
		t.Error("the file outside the working directory changed")
	}
	if _, err := os.Stat(filepath.Join(ws, ".git")); err == nil {
		t.Error("a hidden directory was created")
	}
	if entries, _ := os.ReadDir(filepath.Join(ws, ".vscode")); len(entries) != 0 {
		t.Error("a file was written into a hidden directory through a link")
	}
}

// save_to_file writes inside the working directory and replaces an existing
// file only when asked to.
func TestSaveToFileOverwriteIsExplicit(t *testing.T) {
	ws := t.TempDir()
	t.Chdir(ws)
	s, _ := fileIOServer(t, "expert")
	args := map[string]any{"object_type": "PROG", "object_name": "ZDEMO", "output_dir": "src"}
	res, _ := s.handleSaveToFile(context.Background(), newRequest(args))
	if res.IsError || !strings.Contains(resultText(res), `"success": true`) {
		t.Fatalf("first save: %q", resultText(res))
	}
	res, _ = s.handleSaveToFile(context.Background(), newRequest(args))
	if !res.IsError || !strings.Contains(resultText(res), "file exists") {
		t.Fatalf("second save without overwrite: %q", resultText(res))
	}
	args["overwrite"] = true
	res, _ = s.handleSaveToFile(context.Background(), newRequest(args))
	if res.IsError {
		t.Fatalf("save with overwrite: %q", resultText(res))
	}
}
