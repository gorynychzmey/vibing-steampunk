//go:build !windows

package vsp

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/oisee/vibing-steampunk/pkg/graph"
)

// The default store is in the per-user cache directory, owner-only, and
// never in the shared temporary directory.
func TestAuditCacheDefaultsToAPrivateUserDirectory(t *testing.T) {
	privateAuditDir(t)
	c, err := openAuditCache("dev", "")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if strings.HasPrefix(c.path, os.TempDir()+string(filepath.Separator)+"vsp-audit-cache") {
		t.Fatalf("store %s is in the shared temporary directory", c.path)
	}
	if ucd, _ := os.UserCacheDir(); !strings.HasPrefix(c.path, ucd+string(filepath.Separator)) {
		t.Fatalf("store %s is not under the user cache dir", c.path)
	}
	c.putJSON("k", "v")
	dir := filepath.Dir(c.path)
	st, _ := os.Stat(dir)
	if st.Mode().Perm() != 0o700 {
		t.Errorf("cache dir mode %o, want 700", st.Mode().Perm())
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		st, _ := os.Stat(filepath.Join(dir, e.Name()))
		if st.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s mode %o: accessible to others", e.Name(), st.Mode().Perm())
		}
	}
}

// A store this tool did not create (no authenticated marker) is not adopted,
// even when its table has the expected shape.
func TestAuditCacheRefusesAStoreWithoutItsMarker(t *testing.T) {
	path := filepath.Join(privateAuditDir(t), "planted.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE audit_cache (sys TEXT NOT NULL, key TEXT NOT NULL, payload BLOB NOT NULL, created_at INTEGER NOT NULL, PRIMARY KEY (sys, key)) WITHOUT ROWID`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO audit_cache VALUES ('sys', 'k', '"planted"', ?)`, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if c, err := openAuditCache("sys", path); err == nil {
		c.Close()
		t.Fatal("a store without the integrity marker was adopted")
	}
}

// An empty file left by an interrupted run is initialised, not refused.
func TestAuditCacheInitialisesAnEmptyFile(t *testing.T) {
	path := filepath.Join(privateAuditDir(t), "empty.db")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := openAuditCache("sys", path)
	if err != nil {
		t.Fatalf("an empty store was refused: %v", err)
	}
	defer c.Close()
	c.putJSON("k", "v")
	var v string
	if !c.getJSON("k", &v) || v != "v" {
		t.Error("the initialised store does not work")
	}
}

// Rows that were not written by this tool, or whose timestamp was changed,
// or that claim to come from the future, are misses.
func TestAuditCacheIgnoresForgedEntries(t *testing.T) {
	c := newTempCache(t)
	c.putJSON("genuine", "value")

	// A row inserted behind the tool's back.
	if _, err := c.db.Exec(`INSERT INTO audit_cache (sys, key, payload, created_at, mac) VALUES (?, 'planted', '"x"', ?, ?)`,
		c.sys, time.Now().Unix(), []byte("forged")); err != nil {
		t.Fatal(err)
	}
	var v string
	if c.getJSON("planted", &v) {
		t.Error("a planted row was served")
	}

	// A genuine row whose age was rewritten.
	if _, err := c.db.Exec(`UPDATE audit_cache SET created_at = created_at + 3600 WHERE key = 'genuine'`); err != nil {
		t.Fatal(err)
	}
	if c.getJSON("genuine", &v) {
		t.Error("a row with a rewritten timestamp was served")
	}

	// A correctly authenticated row dated in the future.
	future := time.Now().Add(48 * time.Hour).Unix()
	payload := []byte(`"future"`)
	if _, err := c.db.Exec(`INSERT INTO audit_cache (sys, key, payload, created_at, mac) VALUES (?, 'future', ?, ?, ?)`,
		c.sys, payload, future, c.entryMAC("future", payload, future)); err != nil {
		t.Fatal(err)
	}
	if c.getJSON("future", &v) {
		t.Error("an entry dated in the future was served")
	}
	if c.Hits() != 0 {
		t.Errorf("hits = %d, want 0", c.Hits())
	}
}

func TestAuditCacheRefusesUnsafePaths(t *testing.T) {
	dir := privateAuditDir(t)
	target := filepath.Join(dir, "target.db")
	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.db")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if c, err := openAuditCache("sys", link); err == nil {
		c.Close()
		t.Error("a symbolic link at the store path was opened")
	}

	open := filepath.Join(dir, "open.db")
	if err := os.WriteFile(open, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(open, 0o666); err != nil {
		t.Fatal(err)
	}
	if c, err := openAuditCache("sys", open); err == nil {
		c.Close()
		t.Error("a store writable by others was opened")
	}

	repo := filepath.Join(dir, "repo")
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	if c, err := openAuditCache("sys", filepath.Join(repo, "cache.db")); err == nil {
		c.Close()
		t.Error("a --cache path inside a git working copy was opened")
	}
}

// cr-config-audit uses no cache unless asked, and --no-cache wins.
func TestCRConfigAuditCacheIsOptIn(t *testing.T) {
	privateAuditDir(t)
	newCmd := func(args ...string) *cobra.Command {
		cmd := &cobra.Command{}
		cmd.Flags().Bool("use-cache", false, "")
		cmd.Flags().String("cache", "", "")
		cmd.Flags().Bool("no-cache", false, "")
		if err := cmd.Flags().Parse(args); err != nil {
			t.Fatal(err)
		}
		return cmd
	}
	if c, on := openRequestedAuditCache(newCmd(), "dev"); c != nil || on {
		t.Fatal("the cache opened without being asked for")
	}
	if c, on := openRequestedAuditCache(newCmd("--use-cache", "--no-cache"), "dev"); c != nil || on {
		t.Fatal("--no-cache did not win")
	}
	c, on := openRequestedAuditCache(newCmd("--use-cache"), "dev")
	if c == nil || !on {
		t.Fatal("--use-cache did not open the cache")
	}
	c.Close()
}

// Every report format states the origin of its data, and one that used
// cached values says it is not evidence.
func TestCRConfigAuditReportStatesItsOrigin(t *testing.T) {
	live := &graph.CRConfigAuditReport{CRID: "CR1", DataSource: auditDataSource(false, nil)}
	cached := &graph.CRConfigAuditReport{CRID: "CR1", DataSource: &graph.AuditDataSource{CacheEnabled: true, CacheHits: 3, CachePath: "/x.db"}}
	for name, print := range map[string]func(*graph.CRConfigAuditReport, bool){
		"text": printCRConfigAuditText, "md": printCRConfigAuditMarkdown, "html": printCRConfigAuditHTML,
		"json": func(r *graph.CRConfigAuditReport, _ bool) { b, _ := json.Marshal(r); _, _ = os.Stdout.Write(b) },
	} {
		if out := captureStdout(t, func() { print(live, false) }); !strings.Contains(out, "live") {
			t.Errorf("%s: a live report does not say so:\n%s", name, out)
		}
		out := captureStdout(t, func() { print(cached, false) })
		if name != "json" && !strings.Contains(out, "NOT EVIDENCE") {
			t.Errorf("%s: a cached report is not marked as such", name)
		}
		if name == "json" && !strings.Contains(out, `"cache_hits":3`) {
			t.Errorf("json: cache hits missing: %s", out)
		}
	}
}
