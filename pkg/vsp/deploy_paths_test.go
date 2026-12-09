package vsp

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/oisee/vibing-steampunk/pkg/adt"
)

// vsp deploy confines the file to its own directory: a symbolic link there
// that leads elsewhere, or a file that is not ABAP source, is refused before
// anything is sent.
func TestDeployCommandRefusesFilesThatAreNotLocalSource(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "src")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(root, "zsecret.prog.abap")
	if err := os.WriteFile(secret, []byte("REPORT zsecret.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(dir, "zlink.prog.abap")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("SAP_PASSWORD=x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, ".env"), filepath.Join(dir, "zenv.prog.abap")); err != nil {
		t.Fatal(err)
	}

	var n atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	client := adt.NewClient(srv.URL, "u", "p")

	for _, p := range []string{filepath.Join(dir, "zlink.prog.abap"), filepath.Join(dir, "zenv.prog.abap"), filepath.Join(dir, "notes.txt"), "/proc/self/environ"} {
		_, err := deployLocalFile(context.Background(), client, p, "$TMP", "")
		if !errors.Is(err, adt.ErrLocalPathRefused) {
			t.Errorf("%s: want a path refusal, got %v", p, err)
		}
	}
	if n.Load() != 0 {
		t.Errorf("refused files still sent %d request(s)", n.Load())
	}
}
