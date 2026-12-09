package adt

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Local file paths given to the file-based workflows (DeployFromFile,
// SaveToFile and their aliases) come from whoever drives the client, which
// over MCP is a model acting on text it read. They are therefore confined to
// a base directory: the working directory unless the caller names another.
//
// A path is accepted when, relative to the base, it
//   - has no ".." segment and no component starting with a dot (.git, .env,
//     .vscode and friends are never read or written),
//   - stays inside the base after every symbolic link is resolved,
//   - names a regular file (reads) or a not-yet-existing or regular,
//     non-symlink file (writes),
//   - carries one of the ABAP source suffixes the workflows understand.
//
// An absolute path is accepted only when it lies inside the base; it is then
// treated as the equivalent relative path.

// ErrLocalPathRefused is wrapped by every refusal of a local path.
var ErrLocalPathRefused = errors.New("local file path refused")

// localSourceSuffixes are the file suffixes the deploy and save workflows
// read and write. Anything else is not ABAP source and is refused.
var localSourceSuffixes = []string{".abap", ".asddls", ".asbdef", ".srvdsrv"}

// maxLocalSourceBytes bounds a source file read for deployment.
const maxLocalSourceBytes = 64 << 20

func refusePath(path, why string) error {
	return fmt.Errorf("%w: %s: %s", ErrLocalPathRefused, path, why)
}

// localBase returns the absolute, symlink-resolved base directory.
func localBase(base string) (lexical, real string, err error) {
	if base == "" {
		base = "."
	}
	lexical, err = filepath.Abs(base)
	if err != nil {
		return "", "", fmt.Errorf("resolving base directory %s: %w", base, err)
	}
	real, err = filepath.EvalSymlinks(lexical)
	if err != nil {
		return "", "", fmt.Errorf("resolving base directory %s: %w", base, err)
	}
	for _, pseudo := range []string{"/proc", "/sys", "/dev"} {
		if real == pseudo || strings.HasPrefix(real, pseudo+"/") {
			return "", "", refusePath(base, "base directory is inside a pseudo file system")
		}
	}
	return lexical, real, nil
}

// localRel turns a caller-supplied path into a clean path relative to the
// base, refusing anything that could leave it lexically.
func localRel(baseLexical, baseReal, path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", refusePath(path, "empty path")
	}
	if strings.ContainsRune(path, 0) {
		return "", refusePath(path, "NUL in path")
	}
	for _, seg := range strings.FieldsFunc(path, func(r rune) bool { return r == '/' || r == '\\' }) {
		if seg == ".." {
			return "", refusePath(path, "parent-directory segments are not allowed")
		}
	}
	rel := path
	if filepath.IsAbs(path) || filepath.VolumeName(path) != "" {
		clean := filepath.Clean(path)
		r, err := filepath.Rel(baseLexical, clean)
		if err != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
			// The caller may have spelled the base through its real path.
			r, err = filepath.Rel(baseReal, clean)
			if err != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
				return "", refusePath(path, "absolute path outside the working directory "+baseLexical)
			}
		}
		rel = r
	}
	rel = filepath.Clean(rel)
	if rel == "." {
		return rel, nil
	}
	for _, comp := range strings.Split(filepath.ToSlash(rel), "/") {
		if strings.HasPrefix(comp, ".") {
			return "", refusePath(path, "hidden files and directories are not allowed")
		}
	}
	return rel, nil
}

// hasHiddenComponent reports whether a relative path has a component
// starting with a dot.
func hasHiddenComponent(rel string) bool {
	if rel == "." {
		return false
	}
	for _, comp := range strings.Split(filepath.ToSlash(rel), "/") {
		if strings.HasPrefix(comp, ".") {
			return true
		}
	}
	return false
}

func hasLocalSourceSuffix(name string) bool {
	lower := strings.ToLower(name)
	for _, s := range localSourceSuffixes {
		if strings.HasSuffix(lower, s) {
			return true
		}
	}
	return false
}

// insideReal reports whether a resolved path is the base or below it.
func insideReal(baseReal, p string) bool {
	if p == baseReal {
		return true
	}
	r, err := filepath.Rel(baseReal, p)
	return err == nil && r != ".." && !strings.HasPrefix(r, ".."+string(filepath.Separator)) && !filepath.IsAbs(r)
}

// ResolveLocalSourceFile checks a source file path for a deployment against
// base (the working directory when empty) and returns the absolute path to
// read. The returned path keeps the caller's file name, which the parser
// derives the object type and name from; its resolved target is guaranteed
// to be a regular file inside base.
func ResolveLocalSourceFile(base, path string) (string, error) {
	baseLexical, baseReal, err := localBase(base)
	if err != nil {
		return "", err
	}
	rel, err := localRel(baseLexical, baseReal, path)
	if err != nil {
		return "", err
	}
	if rel == "." || !hasLocalSourceSuffix(rel) {
		return "", refusePath(path, "not an ABAP source file (want "+strings.Join(localSourceSuffixes, ", ")+")")
	}
	full := filepath.Join(baseLexical, rel)
	real, err := filepath.EvalSymlinks(full)
	if err != nil {
		return "", fmt.Errorf("reading %s: %w", path, err)
	}
	if !insideReal(baseReal, real) {
		return "", refusePath(path, "resolves outside the working directory "+baseLexical)
	}
	// A symbolic link inside the base must not lead to what the name rules
	// keep out: the resolved file is held to them as well.
	if rr, err := filepath.Rel(baseReal, real); err != nil || hasHiddenComponent(rr) || !hasLocalSourceSuffix(rr) {
		return "", refusePath(path, "resolves to a hidden or non-source file")
	}
	// Open through an os.Root as well: it refuses an escape that appears
	// between the check above and the open.
	root, err := os.OpenRoot(baseReal)
	if err != nil {
		return "", fmt.Errorf("opening base directory: %w", err)
	}
	defer root.Close()
	realRel, err := filepath.Rel(baseReal, real)
	if err != nil {
		return "", refusePath(path, "resolves outside the working directory")
	}
	f, err := root.Open(realRel)
	if err != nil {
		return "", fmt.Errorf("%w: %s: %v", ErrLocalPathRefused, path, err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", fmt.Errorf("reading %s: %w", path, err)
	}
	if !st.Mode().IsRegular() {
		return "", refusePath(path, "not a regular file")
	}
	if st.Size() > maxLocalSourceBytes {
		return "", refusePath(path, "file too large for ABAP source")
	}
	head := make([]byte, 8192)
	n, err := io.ReadFull(f, head)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return "", fmt.Errorf("reading %s: %w", path, err)
	}
	if bytes.IndexByte(head[:n], 0) >= 0 {
		return "", refusePath(path, "binary content is not ABAP source")
	}
	return full, nil
}

// readLocalSource reads a path ResolveLocalSourceFile accepted, refusing
// binary content anywhere in it.
func readLocalSource(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return nil, refusePath(path, "binary content is not ABAP source")
	}
	return data, nil
}

// writeLocalSource writes data to path under base. The parent directories are
// created inside base only, the final component must not be a symbolic link,
// and an existing file is replaced only when overwrite is set.
func writeLocalSource(base, path string, data []byte, overwrite bool) (string, error) {
	baseLexical, baseReal, err := localBase(base)
	if err != nil {
		return "", err
	}
	rel, err := localRel(baseLexical, baseReal, path)
	if err != nil {
		return "", err
	}
	if rel == "." || !hasLocalSourceSuffix(rel) {
		return "", refusePath(path, "not an ABAP source file name (want "+strings.Join(localSourceSuffixes, ", ")+")")
	}
	if err := checkLocalWritePath(base, path, overwrite); err != nil {
		return "", err
	}
	root, err := os.OpenRoot(baseReal)
	if err != nil {
		return "", fmt.Errorf("opening base directory: %w", err)
	}
	defer root.Close()
	if dir := filepath.Dir(rel); dir != "." {
		// os.Root refuses a directory symlink that leads out of the base.
		if err := root.MkdirAll(dir, 0o755); err != nil {
			return "", fmt.Errorf("%w: creating %s: %v", ErrLocalPathRefused, dir, err)
		}
	}
	flags := os.O_WRONLY | os.O_CREATE | os.O_EXCL
	if st, err := root.Lstat(rel); err == nil {
		if st.Mode()&fs.ModeSymlink != 0 {
			return "", refusePath(path, "refusing to write through a symbolic link")
		}
		if !st.Mode().IsRegular() {
			return "", refusePath(path, "not a regular file")
		}
		if !overwrite {
			return "", refusePath(path, "file exists (pass overwrite=true to replace it)")
		}
		flags = os.O_WRONLY | os.O_TRUNC
	}
	f, err := root.OpenFile(rel, flags, 0o644)
	if err != nil {
		if errors.Is(err, fs.ErrExist) {
			return "", refusePath(path, "file exists (pass overwrite=true to replace it)")
		}
		return "", fmt.Errorf("%w: %s: %v", ErrLocalPathRefused, path, err)
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return "", fmt.Errorf("writing %s: %w", path, err)
	}
	if err := f.Close(); err != nil {
		return "", fmt.Errorf("writing %s: %w", path, err)
	}
	return filepath.Join(baseLexical, rel), nil
}

// checkLocalWritePath is writeLocalSource's refusal logic without the write,
// so a workflow can refuse a path before it asks SAP for anything.
func checkLocalWritePath(base, path string, overwrite bool) error {
	baseLexical, baseReal, err := localBase(base)
	if err != nil {
		return err
	}
	rel, err := localRel(baseLexical, baseReal, path)
	if err != nil {
		return err
	}
	if rel == "." || !hasLocalSourceSuffix(rel) {
		return refusePath(path, "not an ABAP source file name (want "+strings.Join(localSourceSuffixes, ", ")+")")
	}
	// The deepest existing ancestor must resolve inside the base.
	probe := filepath.Join(baseLexical, rel)
	for {
		if _, err := os.Lstat(probe); err == nil {
			break
		}
		parent := filepath.Dir(probe)
		if parent == probe {
			break
		}
		probe = parent
	}
	real, err := filepath.EvalSymlinks(probe)
	if err != nil {
		return fmt.Errorf("%w: %s: %v", ErrLocalPathRefused, path, err)
	}
	if !insideReal(baseReal, real) {
		return refusePath(path, "resolves outside the working directory "+baseLexical)
	}
	// A directory symlink inside the base must not lead into a hidden one.
	if rr, err := filepath.Rel(baseReal, real); err != nil || hasHiddenComponent(rr) {
		return refusePath(path, "resolves into a hidden directory")
	}
	full := filepath.Join(baseLexical, rel)
	if probe != full {
		if st, err := os.Stat(real); err != nil || !st.IsDir() {
			return refusePath(path, filepath.Base(probe)+" exists and is not a directory")
		}
	}
	if st, err := os.Lstat(full); err == nil {
		if st.Mode()&fs.ModeSymlink != 0 {
			return refusePath(path, "refusing to write through a symbolic link")
		}
		if !st.Mode().IsRegular() {
			return refusePath(path, "not a regular file")
		}
		if !overwrite {
			return refusePath(path, "file exists (pass overwrite=true to replace it)")
		}
	}
	return nil
}
