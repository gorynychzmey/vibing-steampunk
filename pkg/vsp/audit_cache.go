package vsp

import (
	"crypto/sha1"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite" // pure Go; see pkg/cache/sqlite.go and issue #157

	"github.com/oisee/vibing-steampunk/pkg/securefile"
)

// auditCache is a tiny on-disk key/value cache for cr-config-audit.
// Only static / slowly-changing DDIC system tables go here — DD02L,
// DD03L, DD04L, DD01L, DD07L, TADIR. Transport content (E070, E071,
// E071K, E070A) must NEVER be cached because its whole purpose in the
// audit is to reflect the current CR state.
//
// The audit's output can serve as evidence, so the cache is off unless the
// operator asks for it (--use-cache or --cache), and a report built with it
// says so. When it is on, the store is treated as untrusted input:
//   - it lives in the per-user cache directory (<user cache dir>/vsp/audit),
//     owner-only, never in the shared temporary directory, and a --cache
//     path inside a git working copy is refused;
//   - the file is created exclusively, a symbolic link or a file owned by
//     someone else or open to other users is refused;
//   - a store is adopted only when it carries a marker authenticated with a
//     per-user key held outside the file (securefile.Key), and every entry
//     carries an HMAC over its system, key, payload and timestamp, so its
//     age cannot be rewritten and a planted row is a miss;
//   - a timestamp in the future is a miss.
//
// Any failed check means an uncached run, never a failed one.
type auditCache struct {
	db   *sql.DB
	mu   sync.Mutex
	sys  string // system identifier — scopes every key so multiple SAP systems coexist
	key  []byte
	path string
	hits int // entries served from the store in this run
}

// cacheTTL is the default validity window for cached DDIC entries. Schemas
// do change in practice (customer field additions, new data elements), so
// we refresh daily. Users who need aggressive cache invalidation can just
// delete the file at any time — it is a cache, not a source of truth.
const cacheTTL = 24 * time.Hour

// shortCacheTTL applies to entries that can change more often than DDIC:
// per-object CROSS/WBCROSSGT symbol scans depend on ABAP source, which an
// active developer may edit multiple times a day. One hour is short
// enough to stay fresh through most dev cycles while still collapsing
// the "same CR, three re-runs in a minute" loop to a single SAP pass.
const shortCacheTTL = 1 * time.Hour

// auditCacheClockSkew is how far in the future a stored timestamp may lie
// before the entry is treated as forged.
const auditCacheClockSkew = time.Minute

// auditCacheMarker is authenticated into the meta table of every store this
// version creates; a store without it is not adopted.
const auditCacheMarker = "vsp cr-config-audit cache v2"

// defaultAuditCachePath is <user cache dir>/vsp/audit/<system>.db.
func defaultAuditCachePath(systemName string) (string, error) {
	dir, err := securefile.UserCacheDir("audit")
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, sanitizeSystemName(systemName)+".db"), nil
}

// openAuditCache opens (creating if needed) a sqlite cache file for the
// given SAP system identifier. Path resolution:
//
//  1. If override != "" → that exact path, unless it lies in a git
//     working copy.
//  2. Else <user cache dir>/vsp/audit/<system>.db.
//
// The caller is responsible for calling Close when done. On any error the
// caller runs without a cache; filterDDICTables and walkDDICMetadata then
// query directly.
func openAuditCache(systemName, override string) (*auditCache, error) {
	if systemName == "" {
		systemName = "default"
	}
	path := override
	if path == "" {
		p, err := defaultAuditCachePath(systemName)
		if err != nil {
			return nil, fmt.Errorf("audit cache: %w", err)
		}
		path = p
	} else {
		if securefile.InsideGitWorkTree(path) {
			return nil, fmt.Errorf("audit cache: refusing %s: it is inside a git working copy", path)
		}
		if dir := filepath.Dir(path); dir != "." {
			if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					return nil, fmt.Errorf("audit cache: %w", err)
				}
			}
		}
	}
	created, err := securefile.PrepareFile(path)
	if err != nil {
		return nil, fmt.Errorf("audit cache: %w", err)
	}
	// An empty file is one an interrupted run created and never filled:
	// nothing in it to distrust, so it is initialised like a new one.
	if st, err := os.Stat(path); !created && err == nil && st.Size() == 0 {
		created = true
	}
	key, err := securefile.Key("audit-cache")
	if err != nil {
		return nil, fmt.Errorf("audit cache: %w", err)
	}
	// No WAL: it leaves -wal and -shm files beside the store. The rollback
	// journal SQLite uses instead takes the store's own 0600 mode.
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, fmt.Errorf("opening audit cache %s: %w", path, err)
	}
	if err := initAuditCacheSchema(db, key, created); err != nil {
		db.Close()
		return nil, fmt.Errorf("audit cache %s: %w", path, err)
	}
	fmt.Fprintf(os.Stderr, "Audit cache: %s (cached values are not evidence)\n", path)
	return &auditCache{db: db, sys: systemName, key: key, path: path}, nil
}

// initAuditCacheSchema creates the tables and marker in a store this run
// created, and checks the marker of one it found.
func initAuditCacheSchema(db *sql.DB, key []byte, created bool) error {
	marker := securefile.MAC(key, []byte(auditCacheMarker))
	if !created {
		var got []byte
		if err := db.QueryRow(`SELECT value FROM audit_cache_meta WHERE name = 'marker'`).Scan(&got); err != nil {
			return fmt.Errorf("not a store this tool wrote (no integrity marker)")
		}
		if !securefile.Verify(key, got, []byte(auditCacheMarker)) {
			return fmt.Errorf("integrity marker does not verify")
		}
		return nil
	}
	for _, stmt := range []string{
		`CREATE TABLE audit_cache_meta (name TEXT PRIMARY KEY, value BLOB NOT NULL)`,
		`CREATE TABLE audit_cache (
			sys         TEXT    NOT NULL,
			key         TEXT    NOT NULL,
			payload     BLOB    NOT NULL,
			created_at  INTEGER NOT NULL,
			mac         BLOB    NOT NULL,
			PRIMARY KEY (sys, key)
		) WITHOUT ROWID`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			return fmt.Errorf("initialising schema: %w", err)
		}
	}
	if _, err := db.Exec(`INSERT INTO audit_cache_meta (name, value) VALUES ('marker', ?)`, marker); err != nil {
		return fmt.Errorf("writing integrity marker: %w", err)
	}
	return nil
}

func (c *auditCache) entryMAC(key string, payload []byte, createdAt int64) []byte {
	return securefile.MAC(c.key, []byte(c.sys), []byte(key), payload, []byte(strconv.FormatInt(createdAt, 10)))
}

// Hits reports how many lookups this run answered from the store.
func (c *auditCache) Hits() int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.hits
}

// sanitizeSystemName strips anything that would be awkward in a filename —
// we only keep alphanumeric, dash and underscore so the cache path stays
// portable across platforms.
func sanitizeSystemName(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteRune('_')
		}
	}
	out := b.String()
	if out == "" {
		return "default"
	}
	return out
}

// get looks up a fresh (not expired) payload using the default cacheTTL.
// Returns (payload, true) on hit, (nil, false) on miss or expiry. A miss
// means the caller should fetch from SAP and put the result back.
func (c *auditCache) get(key string) ([]byte, bool) {
	return c.getTTL(key, cacheTTL)
}

// getTTL is the TTL-parameterised form of get. Call it directly when a
// cached entry has a freshness window different from the default — e.g.
// shortCacheTTL for CROSS/WBCROSSGT per-object scans.
func (c *auditCache) getTTL(key string, ttl time.Duration) ([]byte, bool) {
	if c == nil || c.db == nil {
		return nil, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	var payload, mac []byte
	var createdAt int64
	err := c.db.QueryRow(
		`SELECT payload, created_at, mac FROM audit_cache WHERE sys = ? AND key = ?`,
		c.sys, key).Scan(&payload, &createdAt, &mac)
	if err != nil {
		return nil, false
	}
	if !securefile.Verify(c.key, mac, []byte(c.sys), []byte(key), payload, []byte(strconv.FormatInt(createdAt, 10))) {
		fmt.Fprintf(os.Stderr, "  [cache warn] entry %s does not verify — ignoring it\n", key)
		return nil, false
	}
	stored := time.Unix(createdAt, 0)
	if stored.After(time.Now().Add(auditCacheClockSkew)) {
		return nil, false
	}
	if time.Since(stored) > ttl {
		return nil, false
	}
	c.hits++
	return payload, true
}

// put stores or replaces a payload under the given key, timestamped now.
// On error we log to stderr and swallow — cache failures must never break
// the audit itself.
func (c *auditCache) put(key string, payload []byte) {
	if c == nil || c.db == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now().Unix()
	_, err := c.db.Exec(
		`INSERT OR REPLACE INTO audit_cache (sys, key, payload, created_at, mac) VALUES (?, ?, ?, ?, ?)`,
		c.sys, key, payload, now, c.entryMAC(key, payload, now))
	if err != nil {
		fmt.Fprintf(os.Stderr, "  [cache warn] put %s failed: %v\n", key, err)
	}
}

// getJSON is a convenience wrapper around get that unmarshals into v and
// returns whether the cache had a hit. Uses the default cacheTTL.
func (c *auditCache) getJSON(key string, v any) bool {
	return c.getJSONTTL(key, cacheTTL, v)
}

// getJSONTTL is the TTL-parameterised form of getJSON.
func (c *auditCache) getJSONTTL(key string, ttl time.Duration, v any) bool {
	data, ok := c.getTTL(key, ttl)
	if !ok {
		return false
	}
	if err := json.Unmarshal(data, v); err != nil {
		fmt.Fprintf(os.Stderr, "  [cache warn] corrupt entry %s: %v — refetching\n", key, err)
		return false
	}
	return true
}

// putJSON marshals v as JSON and stores it. Swallows marshal errors the
// same way put swallows sqlite errors — cache is best-effort.
func (c *auditCache) putJSON(key string, v any) {
	data, err := json.Marshal(v)
	if err != nil {
		fmt.Fprintf(os.Stderr, "  [cache warn] marshal %s failed: %v\n", key, err)
		return
	}
	c.put(key, data)
}

// Close releases the underlying sqlite handle. Safe to call on nil.
func (c *auditCache) Close() error {
	if c == nil || c.db == nil {
		return nil
	}
	return c.db.Close()
}

// hashStringList returns a stable hex digest of a sorted string slice —
// used as a cache key so a re-run of the same CR (same scope set) hits
// the cache regardless of map iteration order.
func hashStringList(items []string) string {
	h := sha1.New()
	for _, s := range items {
		h.Write([]byte(s))
		h.Write([]byte{0})
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}
