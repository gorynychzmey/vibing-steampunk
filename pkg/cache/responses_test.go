package cache

import (
	"database/sql"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oisee/vibing-steampunk/pkg/adt"
)

// privateDir is an owner-only directory, with the per-user key directory
// pointed inside the test's own temporary tree.
func privateDir(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	t.Setenv("HOME", root) // macOS ignores the XDG variables
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(root, "cache"))
	dir := filepath.Join(root, "store")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestResponseStore(t *testing.T) {
	path := filepath.Join(privateDir(t), "responses.db")
	s, err := NewResponseStore(path)
	if err != nil {
		t.Fatal(err)
	}
	s.Put("k1", &adt.CachedResponse{StatusCode: 200, Headers: http.Header{"Content-Type": {"text/plain"}}, Body: []byte("hello"), Expires: time.Now().Add(time.Minute)})
	s.Put("k2", &adt.CachedResponse{StatusCode: 200, Body: []byte("gone"), Expires: time.Now().Add(-time.Minute)})
	if r, ok := s.Get("k1"); !ok || string(r.Body) != "hello" || r.Headers.Get("Content-Type") != "text/plain" {
		t.Errorf("k1: %+v %v", r, ok)
	}
	if _, ok := s.Get("k2"); ok {
		t.Error("expired entry returned")
	}
	if s.Len() != 1 {
		t.Errorf("len %d", s.Len())
	}
	s.Close()

	// The next process finds what the last one stored, and not what expired.
	s2, err := NewResponseStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if r, ok := s2.Get("k1"); !ok || string(r.Body) != "hello" {
		t.Error("entry did not survive reopening")
	}
	s2.Clear()
	if s2.Len() != 0 {
		t.Error("Clear left entries")
	}
}

// The store never writes session material: only the headers that describe
// the body survive a Put, and the file stays owner-only.
func TestResponseStoreKeepsNoSessionHeaders(t *testing.T) {
	dir := privateDir(t)
	path := filepath.Join(dir, "responses.db")
	s, err := NewResponseStore(path)
	if err != nil {
		t.Fatal(err)
	}
	h := http.Header{}
	h.Set("Content-Type", "text/plain")
	h.Add("Set-Cookie", "SAP_SESSIONID_XYZ_001=xxxxxxxxxxxxxxxxxxxx-xxxx; path=/")
	h.Set("X-CSRF-Token", "csrfsecretvalue")
	h.Set("Authorization", "Basic c2VjcmV0")
	h.Set("sap-contextid", "contextsecretvalue")
	s.Put("k", &adt.CachedResponse{StatusCode: 200, Headers: h, Body: []byte("body"), Expires: time.Now().Add(time.Minute)})
	r, ok := s.Get("k")
	if !ok || r.Headers.Get("Content-Type") != "text/plain" {
		t.Fatalf("entry: %+v %v", r, ok)
	}
	for _, name := range []string{"Set-Cookie", "X-Csrf-Token", "Authorization", "Sap-Contextid"} {
		if r.Headers.Get(name) != "" {
			t.Errorf("%s came back from the store", name)
		}
	}
	s.Close()
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		data, _ := os.ReadFile(filepath.Join(dir, e.Name()))
		for _, secret := range []string{"xxxxxxxxxxxxxxxxxxxx-xxxx", "csrfsecretvalue", "contextsecretvalue", "c2VjcmV0"} {
			if strings.Contains(string(data), secret) {
				t.Errorf("%s holds %s", e.Name(), secret)
			}
		}
		st, _ := os.Stat(filepath.Join(dir, e.Name()))
		if st.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s mode %o: readable by others", e.Name(), st.Mode().Perm())
		}
	}
}

// A row the store did not write itself (no valid MAC) is never served.
func TestResponseStoreRejectsPlantedRows(t *testing.T) {
	path := filepath.Join(privateDir(t), "responses.db")
	s, err := NewResponseStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.db.Exec(`INSERT INTO responses (key, status, headers, body, expires, mac) VALUES (?, 200, '{}', ?, ?, ?)`,
		"planted", []byte("REPORT zplanted."), time.Now().Add(time.Hour).Unix(), []byte("not a mac")); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Get("planted"); ok {
		t.Fatal("a planted row was served")
	}
}

// A store an earlier version wrote (whole header sets, world-readable) is
// made owner-only and emptied on open.
func TestResponseStoreDropsALegacyStore(t *testing.T) {
	dir := privateDir(t)
	path := filepath.Join(dir, "legacy.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE responses (key TEXT PRIMARY KEY, status INTEGER NOT NULL, headers TEXT NOT NULL, body BLOB NOT NULL, expires INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO responses VALUES ('k', 200, '{"Set-Cookie":["SAP_SESSIONID=legacysecretvalue"]}', 'x', ?)`, time.Now().Add(time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := NewResponseStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if s.Len() != 0 {
		t.Error("a legacy store kept its rows")
	}
	s.Close()
	st, _ := os.Stat(path)
	if st.Mode().Perm() != 0o600 {
		t.Errorf("legacy store mode %o, want 600", st.Mode().Perm())
	}
	data, _ := os.ReadFile(path)
	if strings.Contains(string(data), "legacysecretvalue") {
		t.Error("the legacy cookie is still in the file")
	}
}

func TestResponseStoreRefusesASymlink(t *testing.T) {
	dir := privateDir(t)
	target := filepath.Join(dir, "target.db")
	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.db")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if _, err := NewResponseStore(link); err == nil {
		t.Fatal("a symbolic link at the store path was opened")
	}
}

func TestDefaultResponseStorePathIsPerUser(t *testing.T) {
	privateDir(t)
	p, err := DefaultResponseStorePath("DEV")
	if err != nil {
		t.Fatal(err)
	}
	cache, _ := os.UserCacheDir()
	if !strings.HasPrefix(p, cache+string(filepath.Separator)) || !filepath.IsAbs(p) {
		t.Errorf("default path %s is not under the user cache dir %s", p, cache)
	}
}
