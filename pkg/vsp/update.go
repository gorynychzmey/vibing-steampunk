package vsp

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

// The update channel. An embedding binary (one that links pkg/vsp and calls
// Run with its own extensions) sets these before Run, so that `update` fetches
// its own releases, names its own assets and trusts its own signing key
// instead of replacing itself with a plain vsp.
var (
	// UpdatePublicKeys holds the Ed25519 public keys a release's
	// checksums.txt must be signed with: base64 of the 32-byte raw key,
	// several separated by commas or white space (for a key rotation). It is
	// meant to be set at build time (-X main.UpdatePublicKeys=... in
	// cmd/vsp, which hands it over). Without a key, `update` refuses to
	// install unless --insecure-unsigned is given.
	UpdatePublicKeys = ""

	// UpdateAssetName names the release asset for a tag and platform. Nil
	// means vsp's own naming, vsp-<os>-<arch>[.exe].
	UpdateAssetName func(tag, goos, goarch string) string

	// UpdateProgramName is the name `update` uses in its messages and in
	// the User-Agent of its requests.
	UpdateProgramName = "vsp"
)

// defaultReleaseRepo is the repository releases are fetched from when the
// binary carries no ReleaseRepo build stamp and --repo is not given.
const defaultReleaseRepo = "oisee/vibing-steampunk"

// checksumsAsset and signatureAsset are the release assets the verification
// rests on: the sha256 list of every binary, and a detached Ed25519
// signature over that file exactly as published.
const (
	checksumsAsset = "checksums.txt"
	signatureAsset = "checksums.txt.sig"
)

// Download bounds. A release binary is tens of megabytes; anything past
// maxUpdateBinary is refused rather than written to disk.
const (
	maxUpdateBinary    = 256 << 20
	maxUpdateMetadata  = 4 << 20
	maxUpdateChecksums = 64 << 10
	maxUpdateSignature = 4 << 10

	updateMetadataTimeout = 60 * time.Second
	updateDownloadTimeout = 15 * time.Minute
)

// updateEndpoints is where release metadata and assets may come from. Every
// URL the updater requests, including each redirect hop, must be https and
// name one of these hosts exactly (with no explicit port), so a release
// answer cannot send the download, or the token, anywhere else.
type updateEndpoints struct {
	apiRoot       string          // base of the release lookups
	apiHosts      map[string]bool // hosts the metadata request may reach
	downloadHosts map[string]bool // hosts the asset requests may reach
	assetHosts    map[string]bool // hosts an asset's own URL may name
	transport     http.RoundTripper
}

func defaultUpdateEndpoints() updateEndpoints {
	return updateEndpoints{
		apiRoot:  "https://api.github.com",
		apiHosts: map[string]bool{"api.github.com": true},
		downloadHosts: map[string]bool{
			"github.com":                           true,
			"objects.githubusercontent.com":        true,
			"release-assets.githubusercontent.com": true,
		},
		assetHosts: map[string]bool{"github.com": true},
	}
}

// updatePolicy is a variable so a test can point the whole flow at an
// httptest TLS server; the https and host rules still apply there.
var updatePolicy = defaultUpdateEndpoints()

// releaseRepoRe matches an owner/name GitHub repository slug.
var releaseRepoRe = regexp.MustCompile(`^[A-Za-z0-9-]+/[A-Za-z0-9._-]+$`)

// resolveReleaseRepo picks the repository to update from: the --repo flag
// wins, then the build-time ReleaseRepo stamp, then defaultReleaseRepo. The
// result is validated as owner/name shaped before any HTTP request is made.
func resolveReleaseRepo(flag, stamped string) (string, error) {
	repo := defaultReleaseRepo
	if stamped != "" {
		repo = stamped
	}
	if flag != "" {
		repo = flag
	}
	// "." and ".." fit the character class but are path segments, not
	// repository names: "owner/.." would turn /repos/owner/../releases/latest
	// into a request against a different API endpoint.
	if !releaseRepoRe.MatchString(repo) || strings.HasSuffix(repo, "/.") || strings.HasSuffix(repo, "/..") {
		return "", fmt.Errorf("repository %q is not owner/name", repo)
	}
	return repo, nil
}

type releaseAsset struct {
	Name string `json:"name"`
	URL  string `json:"browser_download_url"`
	Size int64  `json:"size"`
}

type release struct {
	TagName    string         `json:"tag_name"`
	Draft      bool           `json:"draft"`
	Prerelease bool           `json:"prerelease"`
	Assets     []releaseAsset `json:"assets"`
}

// updateReport is what --json prints and what the tests inspect.
type updateReport struct {
	Repo         string `json:"repo"`
	Current      string `json:"current"`
	CurrentKnown bool   `json:"current_known"`
	Latest       string `json:"latest"`
	Prerelease   bool   `json:"prerelease,omitempty"`
	Asset        string `json:"asset"`
	Available    bool   `json:"update_available"`
	Installed    bool   `json:"installed"`
	Signed       bool   `json:"signature_verified,omitempty"`
	Path         string `json:"path,omitempty"`
	Size         int64  `json:"size,omitempty"`
}

type updateOptions struct {
	Current string // the running version, normally main.Version
	Repo    string // --repo; empty means resolveReleaseRepo picks it
	Tag     string // a specific release tag; empty means latest
	Target  string // the file to replace; empty means the running executable
	Check   bool
	Force   bool
	JSON    bool

	Prerelease       bool // --prerelease: a pre-release or suffixed version may install
	InsecureUnsigned bool // --insecure-unsigned: install on checksums alone when no key is built in
	FollowSymlink    bool // --follow-symlink: replace the file a symlinked executable points at
}

var updateCmd = &cobra.Command{
	Use:   "update",
	Short: "Replace this binary with the latest signed GitHub release",
	Long: `Download the release built for this OS and architecture from the
repository this binary was released from (github.com/oisee/vibing-steampunk
unless the build stamped another one), verify the signature of its
checksums.txt against the release key built into this binary, verify the
binary against checksums.txt, and swap it in place of the running executable.

  vsp update                  # install the latest release if it is newer
  vsp update --check          # only report what would happen
  vsp update --version v2.57.0
  vsp update --repo owner/name
  vsp update --force          # install even if not newer, or from a dev build

Trust: checksums.txt must carry a detached Ed25519 signature
(checksums.txt.sig) made with a key whose public half was compiled into this
binary. A build without such a key refuses to install; --insecure-unsigned
installs on the checksums alone, which proves only that the download is the
file the release names, not who published it.

Releases are fetched over https from api.github.com and github.com (and
GitHub's release-asset hosts) only; a redirect anywhere else, or to plain
http, is refused, and the token is never sent on a redirect. Drafts are never
installed; pre-releases and versions with a suffix (2.60.0-rc1) only with
--prerelease.

A symlinked executable is refused unless --follow-symlink says to replace
the file it points at. On Unix the new binary replaces the old one in a
single rename; on Windows the running executable cannot be overwritten, so it
is moved aside to <path>.old first and that file stays behind for you to
remove.

GITHUB_TOKEN or GH_TOKEN, when set, is sent to the GitHub API (only) to lift
the anonymous rate limit.`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		opts := updateOptions{Current: Version}
		opts.Check, _ = cmd.Flags().GetBool("check")
		opts.Force, _ = cmd.Flags().GetBool("force")
		opts.JSON, _ = cmd.Flags().GetBool("json")
		opts.Tag, _ = cmd.Flags().GetString("version")
		opts.Repo, _ = cmd.Flags().GetString("repo")
		opts.Prerelease, _ = cmd.Flags().GetBool("prerelease")
		opts.InsecureUnsigned, _ = cmd.Flags().GetBool("insecure-unsigned")
		opts.FollowSymlink, _ = cmd.Flags().GetBool("follow-symlink")
		_, err := runUpdate(cmd.Context(), opts, os.Stdout)
		return err
	},
}

func init() {
	updateCmd.Flags().Bool("check", false, "Only report the current and latest version")
	updateCmd.Flags().Bool("force", false, "Install even if the release is not newer or the current version is unknown")
	updateCmd.Flags().String("version", "", "Install this release tag instead of the latest (e.g. v2.57.0)")
	updateCmd.Flags().String("repo", "", "Release repository to update from (default: the one this binary was built for)")
	updateCmd.Flags().Bool("json", false, "Print the result as JSON")
	updateCmd.Flags().Bool("prerelease", false, "Allow a pre-release, or a version with a suffix such as -rc1")
	updateCmd.Flags().Bool("insecure-unsigned", false, "Install without a signature check when this build has no release key (checksums only)")
	updateCmd.Flags().Bool("follow-symlink", false, "If the executable is a symlink, replace the file it points at")
	rootCmd.AddCommand(updateCmd)
}

func progName() string {
	if UpdateProgramName != "" {
		return UpdateProgramName
	}
	return "vsp"
}

func releaseAssetName(tag string) string {
	if UpdateAssetName != nil {
		return UpdateAssetName(tag, runtime.GOOS, runtime.GOARCH)
	}
	return assetName(runtime.GOOS, runtime.GOARCH)
}

// runUpdate is the whole command behind a testable seam: the release comes
// from updatePolicy and the repository resolved by resolveReleaseRepo, and
// the binary goes to opts.Target.
func runUpdate(ctx context.Context, opts updateOptions, out io.Writer) (*updateReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	prog := progName()
	repo, err := resolveReleaseRepo(opts.Repo, ReleaseRepo)
	if err != nil {
		return nil, err
	}
	// Parsed before any request: a malformed built-in key is a broken
	// build, and must not surface only after a download.
	keys, err := parsePublicKeys(UpdatePublicKeys)
	if err != nil {
		return nil, fmt.Errorf("release signing key built into this binary: %w", err)
	}
	if opts.Repo != "" && ReleaseRepo != "" && !strings.EqualFold(ReleaseRepo, opts.Repo) && !opts.JSON {
		fmt.Fprintf(out, "note: this build was released from %s; --repo points at %s\n", ReleaseRepo, opts.Repo)
	}
	rel, err := fetchRelease(ctx, repo, opts.Tag)
	if err != nil {
		return nil, err
	}
	if rel.Draft {
		return nil, fmt.Errorf("release %s in %s is a draft; drafts are never installed", rel.TagName, repo)
	}

	asset := releaseAssetName(rel.TagName)
	rep := &updateReport{
		Repo:    repo,
		Current: strings.TrimPrefix(opts.Current, "v"),
		Latest:  strings.TrimPrefix(rel.TagName, "v"),
		Asset:   asset,
	}
	cur, curOK := parseVersion(opts.Current)
	latest, latestOK := parseVersion(rel.TagName)
	if !latestOK {
		return nil, fmt.Errorf("release tag %q is not a version", rel.TagName)
	}
	rep.Prerelease = rel.Prerelease || latest.pre != ""
	rep.CurrentKnown = curOK
	rep.Available = !curOK || newerThan(latest, cur)

	if opts.Check {
		if opts.JSON {
			return rep, printJSONTo(out, rep)
		}
		pre := ""
		if rep.Prerelease {
			pre = ", a pre-release: --prerelease installs it"
		}
		switch {
		case !curOK:
			fmt.Fprintf(out, "%s %s: version unknown, latest in %s is %s (%s%s); --force installs it\n", prog, rep.Current, repo, rep.Latest, asset, pre)
		case rep.Available:
			fmt.Fprintf(out, "%s %s, latest in %s is %s (%s%s): update available\n", prog, rep.Current, repo, rep.Latest, asset, pre)
		default:
			fmt.Fprintf(out, "%s %s is the latest in %s\n", prog, rep.Current, repo)
		}
		if len(keys) == 0 {
			fmt.Fprintf(out, "note: this build has no release signing key; installing needs --insecure-unsigned\n")
		}
		return rep, nil
	}

	if rep.Prerelease && !opts.Prerelease {
		return rep, fmt.Errorf("release %s in %s is a pre-release; --prerelease installs it", rel.TagName, repo)
	}
	if !opts.Force {
		if !curOK {
			return rep, fmt.Errorf("%s %s is not a release version; --force installs %s from %s (%s)", prog, rep.Current, rep.Latest, repo, asset)
		}
		if !rep.Available {
			if opts.JSON {
				return rep, printJSONTo(out, rep)
			}
			if newerThan(cur, latest) {
				fmt.Fprintf(out, "%s %s is newer than %s in %s; --force installs it anyway\n", prog, rep.Current, rep.Latest, repo)
			} else {
				fmt.Fprintf(out, "%s %s is the latest in %s\n", prog, rep.Current, repo)
			}
			return rep, nil
		}
	}
	if len(keys) == 0 && !opts.InsecureUnsigned {
		return rep, fmt.Errorf("this build of %s has no release signing key, so the publisher of %s cannot be verified; refusing to install (--insecure-unsigned installs on checksums alone)", prog, rel.TagName)
	}

	dl := findAsset(rel, asset)
	if dl == nil {
		return rep, missingAssetError(rel.TagName, asset, runtime.GOOS, runtime.GOARCH)
	}
	sums := findAsset(rel, checksumsAsset)
	if sums == nil {
		return rep, fmt.Errorf("release %s has no %s; refusing to install unverified", rel.TagName, checksumsAsset)
	}
	var sig *releaseAsset
	if len(keys) > 0 {
		if sig = findAsset(rel, signatureAsset); sig == nil {
			return rep, fmt.Errorf("release %s has no %s; refusing to install unsigned", rel.TagName, signatureAsset)
		}
	}
	// Every asset must be one of this repository's own release downloads,
	// on the release host, before anything is fetched.
	for _, a := range []*releaseAsset{dl, sums, sig} {
		if a == nil {
			continue
		}
		if err := checkAssetURL(a.URL, repo); err != nil {
			return rep, fmt.Errorf("asset %s: %w", a.Name, err)
		}
	}

	sumsText, err := fetchBody(ctx, sums.URL, maxUpdateChecksums)
	if err != nil {
		return rep, fmt.Errorf("%s: %w", checksumsAsset, err)
	}
	if len(keys) > 0 {
		sigBytes, err := fetchBody(ctx, sig.URL, maxUpdateSignature)
		if err != nil {
			return rep, fmt.Errorf("%s: %w", signatureAsset, err)
		}
		if err := verifyChecksumsSignature(sumsText, sigBytes, keys); err != nil {
			return rep, fmt.Errorf("release %s: %w; nothing installed", rel.TagName, err)
		}
		rep.Signed = true
	} else if !opts.JSON {
		fmt.Fprintf(out, "WARNING: installing %s without a signature check (--insecure-unsigned): the checksums prove only that the download matches the release, not who published it\n", rel.TagName)
	}
	want, ok := checksumFor(string(sumsText), asset)
	if !ok {
		return rep, fmt.Errorf("%s of %s has no entry for %s; refusing to install unverified", checksumsAsset, rel.TagName, asset)
	}
	if dl.Size > maxUpdateBinary {
		return rep, fmt.Errorf("%s is %d bytes, over the %d-byte limit; nothing installed", asset, dl.Size, maxUpdateBinary)
	}

	target := opts.Target
	if target == "" {
		target, err = executableTarget(out, opts.FollowSymlink)
		if err != nil {
			return rep, err
		}
	}
	rep.Path = target

	// The download lands next to the target (so the final rename stays
	// within one directory) under a hidden name and mode 0600: it is not
	// executable until it has been verified.
	tmp, err := os.CreateTemp(filepath.Dir(target), ".vsp-update-*")
	if err != nil {
		return rep, fmt.Errorf("cannot write next to %s: %w", target, err)
	}
	tmpPath := tmp.Name()
	size, got, err := downloadTo(ctx, dl.URL, tmp, maxUpdateBinary)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil && dl.Size > 0 && size != dl.Size {
		err = fmt.Errorf("got %d bytes, the release says %d", size, dl.Size)
	}
	if err != nil {
		os.Remove(tmpPath)
		return rep, fmt.Errorf("download %s: %w", asset, err)
	}
	if got != want {
		os.Remove(tmpPath)
		return rep, fmt.Errorf("%s: sha256 %s does not match %s (%s); nothing installed", asset, got, checksumsAsset, want)
	}
	if runtime.GOOS != "windows" {
		mode := os.FileMode(0o755)
		if fi, err := os.Stat(target); err == nil && fi.Mode().Perm()&0o100 != 0 {
			mode = fi.Mode().Perm()
		}
		if err := os.Chmod(tmpPath, mode); err != nil {
			os.Remove(tmpPath)
			return rep, err
		}
	}
	if err := replaceExecutable(target, tmpPath); err != nil {
		os.Remove(tmpPath)
		return rep, err
	}
	rep.Installed = true
	rep.Size = size

	old := target + ".old"
	leftover := false
	if _, err := os.Lstat(old); err == nil {
		leftover = os.Remove(old) != nil
	}
	if opts.JSON {
		return rep, printJSONTo(out, rep)
	}
	fmt.Fprintf(out, "%s %s → %s (%s, %s) installed to %s from %s\n", prog, rep.Current, rep.Latest, asset, formatSize(size), target, repo)
	if leftover {
		fmt.Fprintf(out, "%s can be deleted later\n", old)
	}
	return rep, nil
}

func findAsset(rel *release, name string) *releaseAsset {
	for i := range rel.Assets {
		if rel.Assets[i].Name == name {
			return &rel.Assets[i]
		}
	}
	return nil
}

// executableTarget resolves the running binary. A symlink is replaced only
// on --follow-symlink: replacing the file it points at changes whatever else
// links to it, and replacing the link would detach it from the install it
// was managing, so neither happens without the operator saying which.
func executableTarget(out io.Writer, followSymlink bool) (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return resolveTarget(exe, out, followSymlink)
}

func resolveTarget(exe string, out io.Writer, followSymlink bool) (string, error) {
	real, err := filepath.EvalSymlinks(exe)
	if err != nil {
		return "", err
	}
	if real != exe {
		if !followSymlink {
			return "", fmt.Errorf("%s is a symlink to %s; refusing to replace either (--follow-symlink replaces %s)", exe, real, real)
		}
		fmt.Fprintf(out, "%s is a symlink; replacing its target %s\n", exe, real)
	}
	return real, nil
}

// replaceExecutable puts tmp in place of target. On Unix that is one
// rename over the target, which is atomic: the path names the old binary or
// the new one, never neither. Windows cannot rename over a running
// executable, so there target is first moved aside as target.old, and a
// failed second rename puts the original back.
func replaceExecutable(target, tmp string) error {
	if runtime.GOOS != "windows" {
		if err := os.Rename(tmp, target); err != nil {
			return fmt.Errorf("installing %s failed: %w (previous binary untouched)", target, err)
		}
		return nil
	}
	old := target + ".old"
	// A leftover from an earlier update would block the first rename.
	_ = os.Remove(old)
	if err := os.Rename(target, old); err != nil {
		return fmt.Errorf("cannot move %s aside: %w", target, err)
	}
	if err := os.Rename(tmp, target); err != nil {
		if back := os.Rename(old, target); back != nil {
			return fmt.Errorf("installing %s failed: %v; and the previous binary is stuck at %s: %v", target, err, old, back)
		}
		return fmt.Errorf("installing %s failed: %w (previous binary restored)", target, err)
	}
	return nil
}

// version is a release tag or ldflags version: any number of numeric
// components (vsp has three, an embedder may have four) and an optional
// -prerelease suffix. +build metadata is ignored, as semver says.
type version struct {
	nums []int
	pre  string
}

func (v version) String() string {
	parts := make([]string, len(v.nums))
	for i, n := range v.nums {
		parts[i] = strconv.Itoa(n)
	}
	s := strings.Join(parts, ".")
	if v.pre != "" {
		s += "-" + v.pre
	}
	return s
}

// parseVersion reads a release tag or ldflags version. A leading v is
// tolerated; the -suffix is kept (it ranks below the plain version); "dev"
// and other non-numeric strings are unknown, not zero.
func parseVersion(s string) (version, bool) {
	s = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(s), "v"))
	if i := strings.IndexByte(s, '+'); i >= 0 {
		s = s[:i]
	}
	var v version
	if i := strings.IndexByte(s, '-'); i >= 0 {
		v.pre = s[i+1:]
		s = s[:i]
		if v.pre == "" || !preReleaseRe.MatchString(v.pre) {
			return version{}, false
		}
	}
	if s == "" {
		return version{}, false
	}
	parts := strings.Split(s, ".")
	if len(parts) > 6 {
		return version{}, false
	}
	for _, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return version{}, false
		}
		v.nums = append(v.nums, n)
	}
	return v, true
}

var preReleaseRe = regexp.MustCompile(`^[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*$`)

// compareVersions orders a and b: numeric components first (missing ones
// count as zero), then a version without a suffix above one with, then the
// suffixes by semver's rules (dot-separated, numeric identifiers
// numerically and below alphanumeric ones).
func compareVersions(a, b version) int {
	n := len(a.nums)
	if len(b.nums) > n {
		n = len(b.nums)
	}
	for i := 0; i < n; i++ {
		var x, y int
		if i < len(a.nums) {
			x = a.nums[i]
		}
		if i < len(b.nums) {
			y = b.nums[i]
		}
		if x != y {
			if x > y {
				return 1
			}
			return -1
		}
	}
	switch {
	case a.pre == b.pre:
		return 0
	case a.pre == "":
		return 1
	case b.pre == "":
		return -1
	}
	ap, bp := strings.Split(a.pre, "."), strings.Split(b.pre, ".")
	for i := 0; i < len(ap) && i < len(bp); i++ {
		x, xerr := strconv.Atoi(ap[i])
		y, yerr := strconv.Atoi(bp[i])
		switch {
		case xerr == nil && yerr == nil:
			if x != y {
				if x > y {
					return 1
				}
				return -1
			}
		case xerr == nil:
			return -1
		case yerr == nil:
			return 1
		default:
			if c := strings.Compare(ap[i], bp[i]); c != 0 {
				return c
			}
		}
	}
	switch {
	case len(ap) > len(bp):
		return 1
	case len(ap) < len(bp):
		return -1
	}
	return 0
}

func newerThan(a, b version) bool { return compareVersions(a, b) > 0 }

// assetName is the release asset name .github/ci/release.sh builds (asset_of).
func assetName(goos, goarch string) string {
	name := "vsp-" + goos + "-" + goarch
	if goos == "windows" {
		name += ".exe"
	}
	return name
}

// installFromSource is how a platform without a release binary gets vsp.
const installFromSource = "go install github.com/oisee/vibing-steampunk/cmd/vsp@latest"

// droppedPlatforms were released up to v2.59.x and are not built since
// v2.60.0 (.github/ci/release.sh PLATFORMS). They still compile.
var droppedPlatforms = map[string]bool{
	"linux/386":   true,
	"linux/arm":   true,
	"windows/386": true,
}

// missingAssetError explains a release without a binary for goos/goarch: a
// dropped platform is named as such, and either way the way out is a build
// from source.
func missingAssetError(tag, asset, goos, goarch string) error {
	platform := goos + "/" + goarch
	if droppedPlatforms[platform] {
		return fmt.Errorf("release %s has no asset %s for this platform: %s is no longer built since v2.60.0; build from source with: %s",
			tag, asset, platform, installFromSource)
	}
	return fmt.Errorf("release %s has no asset %s for this platform: %s is not built; build from source with: %s",
		tag, asset, platform, installFromSource)
}

// checksumFor finds the sha256 for asset in a checksums.txt of
// "<hex>  <name>" lines; the sha256sum binary-mode "*name" form is accepted.
func checksumFor(text, asset string) (string, bool) {
	for _, line := range strings.Split(text, "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		if strings.TrimPrefix(fields[1], "*") == asset {
			return strings.ToLower(fields[0]), true
		}
	}
	return "", false
}

// parsePublicKeys reads UpdatePublicKeys: base64 raw Ed25519 keys separated
// by commas or white space. Empty means no key.
func parsePublicKeys(s string) ([]ed25519.PublicKey, error) {
	var keys []ed25519.PublicKey
	for _, f := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' || r == '\n' || r == '\r' }) {
		b, err := base64.StdEncoding.DecodeString(f)
		if err != nil {
			return nil, fmt.Errorf("key %q is not base64: %w", f, err)
		}
		if len(b) != ed25519.PublicKeySize {
			return nil, fmt.Errorf("key %q is %d bytes, an Ed25519 public key is %d", f, len(b), ed25519.PublicKeySize)
		}
		keys = append(keys, ed25519.PublicKey(b))
	}
	return keys, nil
}

// verifyChecksumsSignature checks a detached Ed25519 signature over the
// checksums file exactly as downloaded. The signature file holds either the
// raw 64 bytes (openssl pkeyutl -sign -rawin) or their base64.
func verifyChecksumsSignature(sums, sig []byte, keys []ed25519.PublicKey) error {
	raw := sig
	if len(raw) != ed25519.SignatureSize {
		dec, err := base64.StdEncoding.DecodeString(string(bytes.TrimSpace(sig)))
		if err != nil || len(dec) != ed25519.SignatureSize {
			return fmt.Errorf("%s is not an Ed25519 signature", signatureAsset)
		}
		raw = dec
	}
	for _, k := range keys {
		if ed25519.Verify(k, sums, raw) {
			return nil
		}
	}
	return fmt.Errorf("the signature of %s does not verify against the release key built into this binary", checksumsAsset)
}

// checkUpdateURL is the rule for every request and redirect hop: https,
// no credentials in the URL, and a host from the allowed set exactly (an
// explicit port makes the host differ, so it is refused too).
func checkUpdateURL(u *url.URL, allowed map[string]bool) error {
	if u.Scheme != "https" {
		return fmt.Errorf("%s is not https", safeURL(u))
	}
	if u.User != nil {
		return fmt.Errorf("%s carries credentials", safeURL(u))
	}
	if !allowed[strings.ToLower(u.Host)] {
		return fmt.Errorf("%s is not a release host", u.Host)
	}
	return nil
}

// checkAssetURL pins an asset to this repository's own release downloads
// on the release host.
func checkAssetURL(raw, repo string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("download URL does not parse: %w", err)
	}
	if err := checkUpdateURL(u, updatePolicy.assetHosts); err != nil {
		return err
	}
	prefix := "/" + repo + "/releases/download/"
	if len(u.Path) <= len(prefix) || !strings.EqualFold(u.Path[:len(prefix)], prefix) || strings.Contains(u.Path, "/../") {
		return fmt.Errorf("%s is not a release download of %s", safeURL(u), repo)
	}
	return nil
}

// safeURL drops the query, which on a release-asset host holds a signed
// download token.
func safeURL(u *url.URL) string {
	return u.Scheme + "://" + u.Host + u.Path
}

// updateClient is the HTTP client for one class of request. Every redirect
// hop is checked against the same allowed hosts and loses the
// Authorization header, whatever host it names: net/http itself keeps the
// header for a subdomain or another port of the same host.
func updateClient(allowed map[string]bool, timeout time.Duration) *http.Client {
	tr := updatePolicy.transport
	if tr == nil {
		tr = &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			DialContext:           (&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			TLSHandshakeTimeout:   15 * time.Second,
			ResponseHeaderTimeout: 30 * time.Second,
			ForceAttemptHTTP2:     true,
		}
	}
	return &http.Client{
		Transport: tr,
		Timeout:   timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			if err := checkUpdateURL(req.URL, allowed); err != nil {
				return fmt.Errorf("redirect refused: %w", err)
			}
			req.Header.Del("Authorization")
			return nil
		},
	}
}

func fetchRelease(ctx context.Context, repo, tag string) (*release, error) {
	base := updatePolicy.apiRoot + "/repos/" + repo + "/releases"
	rawURL := base + "/latest"
	if tag != "" {
		if _, ok := parseVersion(tag); ok && !strings.HasPrefix(tag, "v") {
			tag = "v" + tag
		}
		rawURL = base + "/tags/" + url.PathEscape(tag)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	if err := checkUpdateURL(req.URL, updatePolicy.apiHosts); err != nil {
		return nil, fmt.Errorf("release lookup: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", progName()+"/"+Version)
	if tok := githubToken(); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := updateClient(updatePolicy.apiHosts, updateMetadataTimeout).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		// GitHub answers 404 both for a repository that does not exist (or is
		// private without a token) and for one with no published release.
		if tag != "" {
			return nil, fmt.Errorf("release %s not found in %s", tag, repo)
		}
		return nil, fmt.Errorf("no published release found in %s", repo)
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("GET %s: %s: %s", rawURL, resp.Status, strings.TrimSpace(string(body)))
	}
	body, err := readLimited(resp.Body, maxUpdateMetadata)
	if err != nil {
		return nil, fmt.Errorf("release JSON: %w", err)
	}
	var rel release
	if err := json.Unmarshal(body, &rel); err != nil {
		return nil, fmt.Errorf("release JSON: %w", err)
	}
	if rel.TagName == "" {
		return nil, errors.New("release JSON has no tag_name")
	}
	return &rel, nil
}

// githubToken is only sent to the API host. Asset downloads stay anonymous,
// and no redirect carries it (updateClient).
func githubToken() string {
	if t := os.Getenv("GITHUB_TOKEN"); t != "" {
		return t
	}
	return os.Getenv("GH_TOKEN")
}

func openDownload(ctx context.Context, rawURL string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	if err := checkUpdateURL(req.URL, updatePolicy.downloadHosts); err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", progName()+"/"+Version)
	resp, err := updateClient(updatePolicy.downloadHosts, updateDownloadTimeout).Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("GET %s: %s", safeURL(req.URL), resp.Status)
	}
	return resp, nil
}

// readLimited reads r whole, and fails rather than truncates past limit.
func readLimited(r io.Reader, limit int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("larger than the %d-byte limit", limit)
	}
	return b, nil
}

func fetchBody(ctx context.Context, rawURL string, limit int64) ([]byte, error) {
	resp, err := openDownload(ctx, rawURL)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return readLimited(resp.Body, limit)
}

// downloadTo streams url into w, at most limit bytes, and returns the byte
// count and the sha256 of what was written, so the verification never
// re-reads the file.
func downloadTo(ctx context.Context, rawURL string, w io.Writer, limit int64) (int64, string, error) {
	resp, err := openDownload(ctx, rawURL)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(w, h), io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return n, "", err
	}
	if n > limit {
		return n, "", fmt.Errorf("larger than the %d-byte limit", limit)
	}
	return n, hex.EncodeToString(h.Sum(nil)), nil
}

func printJSONTo(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func formatSize(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}
