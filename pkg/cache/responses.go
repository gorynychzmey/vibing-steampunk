package cache

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"

	_ "modernc.org/sqlite" // pure Go; see sqlite.go and issue #157

	"github.com/oisee/vibing-steampunk/pkg/adt"
	"github.com/oisee/vibing-steampunk/pkg/securefile"
)

// ResponseStore keeps the ADT client's cached responses in SQLite, so a
// CLI run can reuse what the previous one read. Entries carry their expiry;
// a write through the client clears the whole table, as it clears the
// in-memory store.
//
// The file holds data read from a system, so it is treated as private and
// as untrusted input at once:
//   - only the body and the headers adt.PersistableHeaders keeps are
//     written; session cookies, CSRF tokens and authorization never reach
//     the disk;
//   - the file and a directory created for it are owner-only, and a
//     symbolic link at the path is refused;
//   - every row carries an HMAC under a per-user key kept outside the file
//     (securefile.Key), and a row that does not verify is dropped, so a
//     store planted or edited by anything without that key supplies nothing.
type ResponseStore struct {
	db  *sql.DB
	key []byte
}

// responseStoreVersion marks the row format above. A store with another
// user_version predates it (whole header sets, no MAC) and is emptied.
const responseStoreVersion = 2

// DefaultResponseStorePath is where a system's response cache lives when no
// path is configured: the per-user cache directory, never the working
// directory.
func DefaultResponseStorePath(system string) (string, error) {
	dir, err := securefile.UserCacheDir("responses")
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, securefile.SanitizeName(system)+".db"), nil
}

// NewResponseStore opens (creating as needed) the store at path.
func NewResponseStore(path string) (*ResponseStore, error) {
	if path == "" {
		return nil, fmt.Errorf("cache: a path is required")
	}
	if dir := filepath.Dir(path); dir != "." {
		if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return nil, fmt.Errorf("cache: %w", err)
			}
		}
	}
	tightenLegacyMode(path)
	if _, err := securefile.PrepareFile(path); err != nil {
		return nil, fmt.Errorf("cache: %w", err)
	}
	key, err := securefile.Key("response-cache")
	if err != nil {
		return nil, fmt.Errorf("cache: %w", err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("cache: opening %s: %w", path, err)
	}
	if err := initResponseSchema(db); err != nil {
		db.Close()
		return nil, err
	}
	// Expired rows are worth nothing to anyone; drop them on open.
	_, _ = db.Exec(`DELETE FROM responses WHERE expires < ?`, time.Now().Unix())
	return &ResponseStore{db: db, key: key}, nil
}

// tightenLegacyMode makes a store an earlier version left world-readable
// owner-only before anything else reads it. Files owned by someone else are
// left alone; PrepareFile refuses them.
func tightenLegacyMode(path string) {
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0o077 == 0 {
		return
	}
	if securefile.CheckFile(path) == nil {
		return
	}
	_ = os.Chmod(path, 0o600) // fails harmlessly on a file that is not ours
}

func initResponseSchema(db *sql.DB) error {
	var version int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		return fmt.Errorf("cache: reading the store version: %w", err)
	}
	if version != responseStoreVersion {
		// An older store kept whole responses, cookies included: drop it
		// and reclaim the pages so the bytes do not linger in the file.
		if _, err := db.Exec(`DROP TABLE IF EXISTS responses`); err != nil {
			return fmt.Errorf("cache: dropping an old store: %w", err)
		}
		_, _ = db.Exec(`VACUUM`)
	}
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS responses (
		key TEXT PRIMARY KEY,
		status INTEGER NOT NULL,
		headers TEXT NOT NULL,
		body BLOB NOT NULL,
		expires INTEGER NOT NULL,
		mac BLOB NOT NULL
	)`); err != nil {
		return fmt.Errorf("cache: creating the responses table: %w", err)
	}
	if _, err := db.Exec(`PRAGMA user_version = ` + strconv.Itoa(responseStoreVersion)); err != nil {
		return fmt.Errorf("cache: marking the store version: %w", err)
	}
	return nil
}

var _ adt.ResponseStore = (*ResponseStore)(nil)

func (s *ResponseStore) mac(key string, status int, headers string, body []byte, expires int64) []byte {
	return securefile.MAC(s.key, []byte(key), []byte(strconv.Itoa(status)), []byte(headers), body, []byte(strconv.FormatInt(expires, 10)))
}

func (s *ResponseStore) Get(key string) (*adt.CachedResponse, bool) {
	var status int
	var headers string
	var body, mac []byte
	var expires int64
	err := s.db.QueryRow(`SELECT status, headers, body, expires, mac FROM responses WHERE key = ?`, key).Scan(&status, &headers, &body, &expires, &mac)
	if err != nil {
		return nil, false
	}
	if !securefile.Verify(s.key, mac, []byte(key), []byte(strconv.Itoa(status)), []byte(headers), body, []byte(strconv.FormatInt(expires, 10))) {
		_, _ = s.db.Exec(`DELETE FROM responses WHERE key = ?`, key)
		return nil, false
	}
	exp := time.Unix(expires, 0)
	if time.Now().After(exp) {
		_, _ = s.db.Exec(`DELETE FROM responses WHERE key = ?`, key)
		return nil, false
	}
	var h http.Header
	_ = json.Unmarshal([]byte(headers), &h)
	return &adt.CachedResponse{StatusCode: status, Headers: adt.PersistableHeaders(h), Body: body, Expires: exp}, true
}

func (s *ResponseStore) Put(key string, r *adt.CachedResponse) {
	raw, _ := json.Marshal(adt.PersistableHeaders(r.Headers))
	headers := string(raw)
	expires := r.Expires.Unix()
	_, _ = s.db.Exec(`INSERT OR REPLACE INTO responses (key, status, headers, body, expires, mac) VALUES (?, ?, ?, ?, ?, ?)`,
		key, r.StatusCode, headers, r.Body, expires, s.mac(key, r.StatusCode, headers, r.Body, expires))
}

func (s *ResponseStore) Clear() {
	_, _ = s.db.Exec(`DELETE FROM responses`)
}

func (s *ResponseStore) Len() int {
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM responses WHERE expires >= ?`, time.Now().Unix()).Scan(&n); err != nil {
		return 0
	}
	return n
}

// Close releases the database.
func (s *ResponseStore) Close() error { return s.db.Close() }
