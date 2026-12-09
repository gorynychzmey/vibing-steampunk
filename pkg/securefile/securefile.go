// Package securefile holds the rules for files vsp keeps between runs that
// carry data from a system (caches): they live in a per-user directory, are
// readable by their owner only, are never reached through a symbolic link,
// and are authenticated with a per-user key kept outside the file itself.
//
// A failed check is reported as an error; callers treat it as "run without
// the file" rather than as fatal, since a cache is never required.
package securefile

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// ErrUnsafe is wrapped by every refusal of a file or directory.
var ErrUnsafe = errors.New("unsafe cache location")

// UserCacheDir returns <user cache dir>/vsp/<sub>, created owner-only. The
// user cache dir is os.UserCacheDir: $XDG_CACHE_HOME or ~/.cache on Linux,
// ~/Library/Caches on macOS, %LocalAppData% on Windows.
func UserCacheDir(sub string) (string, error) {
	base, err := os.UserCacheDir()
	if err != nil {
		return "", fmt.Errorf("locating the user cache directory: %w", err)
	}
	return ensureDir(filepath.Join(base, "vsp", sub))
}

// userConfigDir returns <user config dir>/vsp/<sub>, created owner-only.
func userConfigDir(sub string) (string, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("locating the user config directory: %w", err)
	}
	return ensureDir(filepath.Join(base, "vsp", sub))
}

// ensureDir creates dir (and parents) with mode 0700 and checks the result.
func ensureDir(dir string) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("creating %s: %w", dir, err)
	}
	if err := CheckDir(dir); err != nil {
		return "", err
	}
	return dir, nil
}

// CheckDir refuses a directory that is a symbolic link, is not owned by the
// current user, or is writable by group or others.
func CheckDir(dir string) error {
	st, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("%w: %s: %v", ErrUnsafe, dir, err)
	}
	if st.Mode()&fs.ModeSymlink != 0 {
		return fmt.Errorf("%w: %s is a symbolic link", ErrUnsafe, dir)
	}
	if !st.IsDir() {
		return fmt.Errorf("%w: %s is not a directory", ErrUnsafe, dir)
	}
	if err := checkOwner(dir, st); err != nil {
		return err
	}
	if !permsEnforced() {
		return nil
	}
	if st.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%w: %s is writable by other users (mode %o)", ErrUnsafe, dir, st.Mode().Perm())
	}
	return nil
}

// PrepareFile makes path safe to open as a private store. A missing file is
// created empty with mode 0600 (exclusively, so a file planted in the race
// is not adopted). An existing one must be a regular file, not a symbolic
// link, owned by the current user and not accessible to group or others.
// The directory holding it must pass CheckDir. created reports whether the
// file was made by this call.
func PrepareFile(path string) (created bool, err error) {
	dir := filepath.Dir(path)
	if err := CheckDir(dir); err != nil {
		return false, err
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL|noFollow, 0o600)
	if err == nil {
		return true, f.Close()
	}
	if !errors.Is(err, fs.ErrExist) {
		return false, fmt.Errorf("%w: creating %s: %v", ErrUnsafe, path, err)
	}
	return false, CheckFile(path)
}

// CheckFile refuses a file that is a symbolic link, not regular, not owned by
// the current user, or accessible to group or others.
func CheckFile(path string) error {
	st, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("%w: %s: %v", ErrUnsafe, path, err)
	}
	if st.Mode()&fs.ModeSymlink != 0 {
		return fmt.Errorf("%w: %s is a symbolic link", ErrUnsafe, path)
	}
	if !st.Mode().IsRegular() {
		return fmt.Errorf("%w: %s is not a regular file", ErrUnsafe, path)
	}
	if err := checkOwner(path, st); err != nil {
		return err
	}
	if permsEnforced() && st.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%w: %s is accessible to other users (mode %o)", ErrUnsafe, path, st.Mode().Perm())
	}
	return nil
}

// Key returns the per-user secret named name, creating it on first use. It
// lives in the user config directory, apart from any cache it authenticates,
// so a store planted or rewritten without access to the key is detected.
// Code running as the same user can read the key; the key defends against
// files written through other channels, not against that.
func Key(name string) ([]byte, error) {
	dir, err := userConfigDir("keys")
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, sanitize(name)+".key")
	if data, err := readKey(path); err == nil {
		return data, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return nil, fmt.Errorf("generating cache key: %w", err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|noFollow, 0o600)
	if err != nil {
		if errors.Is(err, fs.ErrExist) {
			return readKey(path) // another process won the race
		}
		return nil, fmt.Errorf("%w: creating %s: %v", ErrUnsafe, path, err)
	}
	if _, err := f.WriteString(hex.EncodeToString(raw) + "\n"); err != nil {
		f.Close()
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	return raw, nil
}

func readKey(path string) ([]byte, error) {
	if _, err := os.Lstat(path); err != nil {
		return nil, err
	}
	if err := CheckFile(path); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	raw, err := hex.DecodeString(strings.TrimSpace(string(data)))
	if err != nil || len(raw) < 32 {
		return nil, fmt.Errorf("%w: %s is not a vsp key", ErrUnsafe, path)
	}
	return raw, nil
}

// MAC authenticates parts under key. Each part is length-prefixed, so the
// boundaries between parts are part of what is authenticated.
func MAC(key []byte, parts ...[]byte) []byte {
	m := hmac.New(sha256.New, key)
	var n [8]byte
	for _, p := range parts {
		l := uint64(len(p))
		for i := 0; i < 8; i++ {
			n[i] = byte(l >> (8 * i))
		}
		m.Write(n[:])
		m.Write(p)
	}
	return m.Sum(nil)
}

// Verify reports whether mac authenticates parts under key.
func Verify(key, mac []byte, parts ...[]byte) bool {
	return hmac.Equal(mac, MAC(key, parts...))
}

// InsideGitWorkTree reports whether path lies in a git working copy, found
// by looking for a .git entry in it or any parent directory.
func InsideGitWorkTree(path string) bool {
	abs, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	dir := filepath.Dir(abs)
	for {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return false
		}
		dir = parent
	}
}

// sanitize keeps a name usable as a file name on every platform.
func sanitize(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteRune('_')
		}
	}
	if b.Len() == 0 {
		return "default"
	}
	return b.String()
}

// SanitizeName is sanitize for callers building file names under UserCacheDir.
func SanitizeName(s string) string { return sanitize(s) }
