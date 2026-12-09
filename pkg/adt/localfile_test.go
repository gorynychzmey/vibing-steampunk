package adt

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// countingClient returns a client whose every request is counted; the
// server answers a plain source body for any GET.
func countingClient(t *testing.T) (*Client, *atomic.Int64) {
	t.Helper()
	var n atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		w.Header().Set("X-CSRF-Token", "t")
		_, _ = w.Write([]byte("REPORT zdemo.\n"))
	}))
	t.Cleanup(srv.Close)
	return NewClient(srv.URL, "u", "p"), &n
}

// workspace makes a working directory with one source file in it and a
// secret file outside it, and changes into the working directory.
func workspace(t *testing.T) (ws, outside string) {
	t.Helper()
	root := t.TempDir()
	ws = filepath.Join(root, "ws")
	outside = filepath.Join(root, "outside")
	for _, d := range []string{ws, outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(ws, "zdemo.prog.abap"), []byte("REPORT zdemo.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "secret.prog.abap"), []byte("REPORT zsecret.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(ws)
	return ws, outside
}

func wantPathRefused(t *testing.T, err error) {
	t.Helper()
	if err == nil || !errors.Is(err, ErrLocalPathRefused) {
		t.Fatalf("want a local path refusal, got %v", err)
	}
}

func TestDeployFromFileRefusesPathsOutsideTheWorkingDirectory(t *testing.T) {
	ws, outside := workspace(t)
	if err := os.Symlink(filepath.Join(outside, "secret.prog.abap"), filepath.Join(ws, "zlink.prog.abap")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(ws, "sub")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "notes.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "zbin.prog.abap"), []byte("REPORT z.\x00\x01"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(ws, ".hidden"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, ".hidden", "zh.prog.abap"), []byte("REPORT zh.\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Links that stay inside the working directory but lead to what the
	// name rules keep out.
	if err := os.WriteFile(filepath.Join(ws, ".env"), []byte("SAP_PASSWORD=x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(ws, ".env"), filepath.Join(ws, "zenv.prog.abap")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(ws, "notes.txt"), filepath.Join(ws, "znotes.prog.abap")); err != nil {
		t.Fatal(err)
	}

	for _, path := range []string{
		"zenv.prog.abap",                           // in-base link to a hidden file
		"znotes.prog.abap",                         // in-base link to a non-source file
		filepath.Join(outside, "secret.prog.abap"), // absolute, outside
		"../outside/secret.prog.abap",              // parent segment
		"zlink.prog.abap",                          // symlink leading out
		"sub/secret.prog.abap",                     // directory symlink leading out
		"notes.txt",                                // not ABAP source
		"zbin.prog.abap",                           // binary content
		".hidden/zh.prog.abap",                     // hidden component
		"/proc/self/environ",                       // pseudo file system
	} {
		t.Run(path, func(t *testing.T) {
			c, n := countingClient(t)
			_, err := c.DeployFromFile(context.Background(), path, "$TMP", "")
			wantPathRefused(t, err)
			_, err = c.CreateFromFile(context.Background(), path, "$TMP", "")
			wantPathRefused(t, err)
			_, err = c.UpdateFromFile(context.Background(), path, "")
			wantPathRefused(t, err)
			if got := n.Load(); got != 0 {
				t.Errorf("a refused path still sent %d request(s)", got)
			}
		})
	}
}

func TestDeployFromFileAcceptsASourceInsideTheWorkingDirectory(t *testing.T) {
	ws, _ := workspace(t)
	for _, p := range []string{"zdemo.prog.abap", filepath.Join(ws, "zdemo.prog.abap")} {
		got, err := ResolveLocalSourceFile("", p)
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		if filepath.Base(got) != "zdemo.prog.abap" {
			t.Errorf("%s resolved to %s", p, got)
		}
	}
}

func TestDeployFromFileHonoursAnExplicitBaseDirectory(t *testing.T) {
	_, outside := workspace(t)
	if _, err := ResolveLocalSourceFile(outside, filepath.Join(outside, "secret.prog.abap")); err != nil {
		t.Fatalf("a file inside the named base must be accepted: %v", err)
	}
}

func TestDeployFromFileOnReadOnlyDoesNotOpenTheFile(t *testing.T) {
	workspace(t)
	c, n := countingClient(t)
	c.config.Safety = SafetyConfig{ReadOnly: true}
	// The path does not exist: a read-only refusal must come first.
	_, err := c.DeployFromFile(context.Background(), "zmissing.prog.abap", "$TMP", "")
	if err == nil || errors.Is(err, ErrLocalPathRefused) || !strings.Contains(err.Error(), "blocked by safety") {
		t.Fatalf("want the read-only refusal before any file access, got %v", err)
	}
	if n.Load() != 0 {
		t.Error("a read-only refusal still sent a request")
	}
}

func TestSaveToFileRefusesPathsOutsideTheWorkingDirectory(t *testing.T) {
	ws, outside := workspace(t)
	if err := os.Symlink(outside, filepath.Join(ws, "out")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "secret.prog.abap"), filepath.Join(ws, "zlink.prog.abap")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(ws, ".git", "hooks"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(ws, ".git"), filepath.Join(ws, "gitlink")); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, out string }{
		{"in-base link into a hidden directory", "gitlink/hooks"},
		{"absolute outside", outside},
		{"parent segment", "../outside"},
		{"directory symlink leading out", "out"},
		{"nested under a symlink leading out", "out/new/deeper"},
		{"hidden directory", ".git/hooks"},
		{"existing file without overwrite", "zdemo.prog.abap"},
		{"symlink as the file", "zlink.prog.abap"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, n := countingClient(t)
			_, err := c.SaveToFile(context.Background(), ObjectTypeProgram, "ZDEMO", "", tc.out)
			wantPathRefused(t, err)
			_, err = c.SaveClassIncludeToFile(context.Background(), "ZCL_DEMO", ClassIncludeTestClasses, tc.out)
			if tc.name != "symlink as the file" {
				wantPathRefused(t, err)
			}
			if got := n.Load(); got != 0 {
				t.Errorf("a refused path still sent %d request(s)", got)
			}
		})
	}
	if _, err := os.Stat(filepath.Join(outside, "new")); err == nil {
		t.Error("a directory was created outside the working directory")
	}
	if entries, _ := os.ReadDir(filepath.Join(ws, ".git", "hooks")); len(entries) != 0 {
		t.Error("a file was written into a hidden directory")
	}
	if b, _ := os.ReadFile(filepath.Join(outside, "secret.prog.abap")); string(b) != "REPORT zsecret.\n" {
		t.Error("the file behind the symlink was overwritten")
	}
}

func TestSaveToFileWritesInsideAndOverwritesOnlyWhenAsked(t *testing.T) {
	ws, _ := workspace(t)
	c, _ := countingClient(t)
	res, err := c.SaveToFile(context.Background(), ObjectTypeProgram, "ZNEW", "", "src/sub")
	if err != nil || !res.Success {
		t.Fatalf("save inside the working directory: %+v, %v", res, err)
	}
	if _, err := os.Stat(filepath.Join(ws, "src", "sub", "znew.prog.abap")); err != nil {
		t.Fatalf("file not written: %v", err)
	}
	if _, err := c.SaveToFile(context.Background(), ObjectTypeProgram, "ZNEW", "", "src/sub"); !errors.Is(err, ErrLocalPathRefused) {
		t.Fatalf("a second save without overwrite must be refused, got %v", err)
	}
	res, err = c.SaveToFileWithOptions(context.Background(), ObjectTypeProgram, "ZNEW", "", "src/sub", &SaveToFileOptions{Overwrite: true})
	if err != nil || !res.Success {
		t.Fatalf("save with overwrite: %+v, %v", res, err)
	}
	st, err := os.Stat(filepath.Join(ws, "src", "sub", "znew.prog.abap"))
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm()&0o111 != 0 {
		t.Errorf("saved source must not be executable: %v", st.Mode())
	}
}
