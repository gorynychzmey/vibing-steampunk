//go:build !windows

package securefile

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func isolate(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", filepath.Join(root, "cache"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	t.Setenv("HOME", root)
	return root
}

func TestUserCacheDirIsOwnerOnly(t *testing.T) {
	isolate(t)
	dir, err := UserCacheDir("responses")
	if err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o700 {
		t.Errorf("cache dir mode = %o, want 700", st.Mode().Perm())
	}
}

func TestPrepareFileCreatesOwnerOnly(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "store.db")
	created, err := PrepareFile(path)
	if err != nil || !created {
		t.Fatalf("PrepareFile = %v, %v", created, err)
	}
	st, _ := os.Stat(path)
	if st.Mode().Perm() != 0o600 {
		t.Errorf("mode = %o, want 600", st.Mode().Perm())
	}
	created, err = PrepareFile(path)
	if err != nil || created {
		t.Fatalf("second PrepareFile = %v, %v; want existing file accepted", created, err)
	}
}

func TestPrepareFileRefusesUnsafeFiles(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "elsewhere.db")
	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.db")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	open := filepath.Join(dir, "open.db")
	if err := os.WriteFile(open, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(open, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{link, open} {
		if _, err := PrepareFile(p); !errors.Is(err, ErrUnsafe) {
			t.Errorf("%s: want ErrUnsafe, got %v", filepath.Base(p), err)
		}
	}

	shared := filepath.Join(t.TempDir(), "shared")
	if err := os.Mkdir(shared, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(shared, 0o777); err != nil {
		t.Fatal(err)
	}
	if _, err := PrepareFile(filepath.Join(shared, "x.db")); !errors.Is(err, ErrUnsafe) {
		t.Errorf("a store in a world-writable directory: want ErrUnsafe, got %v", err)
	}
}

func TestKeyIsStableAndPrivate(t *testing.T) {
	root := isolate(t)
	k1, err := Key("audit")
	if err != nil {
		t.Fatal(err)
	}
	k2, err := Key("audit")
	if err != nil {
		t.Fatal(err)
	}
	if string(k1) != string(k2) || len(k1) != 32 {
		t.Fatal("the key must be created once and read back unchanged")
	}
	st, err := os.Stat(filepath.Join(root, "config", "vsp", "keys", "audit.key"))
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Errorf("key mode = %o, want 600", st.Mode().Perm())
	}
	mac := MAC(k1, []byte("a"), []byte("bc"))
	if !Verify(k1, mac, []byte("a"), []byte("bc")) {
		t.Error("MAC does not verify")
	}
	if Verify(k1, mac, []byte("ab"), []byte("c")) {
		t.Error("MAC must bind part boundaries")
	}
}

func TestInsideGitWorkTree(t *testing.T) {
	repo := t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	if !InsideGitWorkTree(filepath.Join(repo, "sub", "x.db")) {
		t.Error("a path under a .git directory's parent is in a work tree")
	}
}
