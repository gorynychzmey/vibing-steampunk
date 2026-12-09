package vsp

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
)

func TestUpdateParseVersion(t *testing.T) {
	cases := []struct {
		in   string
		want string
		ok   bool
	}{
		{"v2.56.0", "2.56.0", true},
		{"2.56.0", "2.56.0", true},
		{"v2.57.1-rc1", "2.57.1-rc1", true},
		{"2.57.1+build.5", "2.57.1", true},
		{"v3", "3", true},
		{"1.2.3.4", "1.2.3.4", true},
		{"v2.60.0.1", "2.60.0.1", true},
		{"dev", "", false},
		{"", "", false},
		{"v", "", false},
		{"1.x.3", "", false},
		{"1.2.3-", "", false},
		{"1.2.3-a b", "", false},
		{"v2.56.0 (commit: abc)", "", false},
	}
	for _, c := range cases {
		got, ok := parseVersion(c.in)
		if ok != c.ok || (ok && got.String() != c.want) {
			t.Errorf("parseVersion(%q) = %q, %v; want %q, %v", c.in, got.String(), ok, c.want, c.ok)
		}
	}
}

func TestUpdateCompareVersions(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"2.57.0", "2.56.0", 1},
		{"2.56.0", "2.57.0", -1},
		{"2.56.0", "2.56.0", 0},
		{"3.0.0", "2.99.99", 1},
		{"2.56.10", "2.56.9", 1},
		{"2.10.0", "2.9.0", 1},
		// The suffix is part of the version: it ranks below the release.
		{"2.57.0", "2.57.0-rc1", 1},
		{"2.57.0-rc1", "2.57.0", -1},
		{"2.57.0-rc.2", "2.57.0-rc.10", -1},
		{"2.57.0-beta", "2.57.0-alpha", 1},
		{"2.57.0-1", "2.57.0-alpha", -1},
		{"2.57.0-rc.1", "2.57.0-rc", 1},
		// A fourth component, as an embedding binary's tags carry.
		{"2.60.0.1", "2.60.0", 1},
		{"2.60.0", "2.60.0.0", 0},
		{"2.60.0.2", "2.60.0.10", -1},
	}
	for _, c := range cases {
		a, _ := parseVersion(c.a)
		b, _ := parseVersion(c.b)
		if got := compareVersions(a, b); got != c.want {
			t.Errorf("compareVersions(%s, %s) = %d; want %d", c.a, c.b, got, c.want)
		}
	}
}

// A build without a release key installs nothing: the checksums alone prove
// only that the download is the file the release names.
func TestUpdateRefusesWithoutBuiltInKey(t *testing.T) {
	srv := fakeRelease(t, defaultReleaseRepo, "v2.57.0", []byte("payload"), goodChecksums)
	setUpdateBase(t, srv)
	UpdatePublicKeys = "" // fakeRelease set one; restored by its cleanup
	target := writeTarget(t)

	var out bytes.Buffer
	rep, err := runUpdate(context.Background(), updateOptions{Current: "v2.56.0", Target: target}, &out)
	if err == nil || !strings.Contains(err.Error(), "no release signing key") || !strings.Contains(err.Error(), "--insecure-unsigned") {
		t.Fatalf("err = %v", err)
	}
	if rep != nil && rep.Installed {
		t.Error("reported installed")
	}
	if got, _ := os.ReadFile(target); string(got) != "the old binary" {
		t.Error("an unsigned release must leave the binary alone")
	}

	// --check still answers, and says what installing would need.
	out.Reset()
	if _, err := runUpdate(context.Background(), updateOptions{Current: "v2.56.0", Target: target, Check: true}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "no release signing key") {
		t.Errorf("--check output = %q", out.String())
	}
}

// --insecure-unsigned is the explicit way to install without a key, and it
// says loudly what it skipped.
func TestUpdateInsecureUnsignedInstallsWithWarning(t *testing.T) {
	binary := []byte("unsigned but matching")
	srv := fakeReleaseWith(t, releaseFixture{repo: defaultReleaseRepo, tag: "v2.57.0", binary: binary, checksums: goodChecksums, noSig: true})
	setUpdateBase(t, srv)
	UpdatePublicKeys = ""
	target := writeTarget(t)

	var out bytes.Buffer
	rep, err := runUpdate(context.Background(), updateOptions{Current: "v2.56.0", Target: target, InsecureUnsigned: true}, &out)
	if err != nil {
		t.Fatalf("runUpdate: %v\n%s", err, out.String())
	}
	if !rep.Installed || rep.Signed {
		t.Errorf("report = %+v", rep)
	}
	if !strings.Contains(out.String(), "WARNING") || !strings.Contains(out.String(), "without a signature check") {
		t.Errorf("output = %q", out.String())
	}
	if got, _ := os.ReadFile(target); !bytes.Equal(got, binary) {
		t.Error("target does not hold the binary")
	}
}

func TestUpdateSignedInstallReportsVerified(t *testing.T) {
	binary := []byte("signed release")
	srv := fakeRelease(t, defaultReleaseRepo, "v2.57.0", binary, goodChecksums)
	setUpdateBase(t, srv)
	target := writeTarget(t)
	var out bytes.Buffer
	rep, err := runUpdate(context.Background(), updateOptions{Current: "v2.56.0", Target: target}, &out)
	if err != nil {
		t.Fatalf("runUpdate: %v\n%s", err, out.String())
	}
	if !rep.Installed || !rep.Signed {
		t.Errorf("report = %+v", rep)
	}
}

// A substituted binary with a checksums.txt that matches it is refused: the
// signature over the checksums is what the attacker cannot make.
func TestUpdateRefusesBadSignature(t *testing.T) {
	_, otherKey, _ := ed25519.GenerateKey(nil)
	cases := map[string]releaseFixture{
		"signed by another key": {sign: func(sums []byte) []byte { return ed25519.Sign(otherKey, sums) }},
		"signature of other content": {sign: func(sums []byte) []byte {
			return ed25519.Sign(otherKey, append([]byte("x"), sums...))
		}},
		"not a signature": {sign: func([]byte) []byte { return []byte("garbage") }},
		"missing":         {noSig: true},
	}
	for name, f := range cases {
		t.Run(name, func(t *testing.T) {
			f.repo, f.tag, f.binary, f.checksums = defaultReleaseRepo, "v2.57.0", []byte("substituted"), goodChecksums
			srv := fakeReleaseWith(t, f)
			setUpdateBase(t, srv)
			target := writeTarget(t)
			var out bytes.Buffer
			rep, err := runUpdate(context.Background(), updateOptions{Current: "v2.56.0", Target: target, InsecureUnsigned: true}, &out)
			if err == nil {
				t.Fatal("installed a release whose signature does not verify")
			}
			if !strings.Contains(err.Error(), "signature") && !strings.Contains(err.Error(), signatureAsset) {
				t.Errorf("err = %v", err)
			}
			if rep != nil && rep.Installed {
				t.Error("reported installed")
			}
			if got, _ := os.ReadFile(target); string(got) != "the old binary" {
				t.Error("a bad signature must leave the binary alone")
			}
			leftovers, _ := filepath.Glob(filepath.Join(filepath.Dir(target), ".vsp-update-*"))
			if len(leftovers) != 0 {
				t.Errorf("binary was downloaded before the signature check: %v", leftovers)
			}
		})
	}
}

// The signature file may hold the raw 64 bytes or their base64.
func TestUpdateAcceptsBase64Signature(t *testing.T) {
	binary := []byte("base64 signed")
	srv := fakeReleaseWith(t, releaseFixture{repo: defaultReleaseRepo, tag: "v2.57.0", binary: binary, checksums: goodChecksums, sigBase64: true})
	setUpdateBase(t, srv)
	target := writeTarget(t)
	var out bytes.Buffer
	if _, err := runUpdate(context.Background(), updateOptions{Current: "v2.56.0", Target: target}, &out); err != nil {
		t.Fatalf("runUpdate: %v", err)
	}
	if got, _ := os.ReadFile(target); !bytes.Equal(got, binary) {
		t.Error("target does not hold the binary")
	}
}

// Two keys built in (a rotation): a signature by either verifies.
func TestUpdateKeyRotation(t *testing.T) {
	binary := []byte("rotated")
	srv := fakeRelease(t, defaultReleaseRepo, "v2.57.0", binary, goodChecksums)
	setUpdateBase(t, srv)
	newPub, _, _ := ed25519.GenerateKey(nil)
	UpdatePublicKeys = base64.StdEncoding.EncodeToString(newPub) + ", " + UpdatePublicKeys
	target := writeTarget(t)
	var out bytes.Buffer
	if _, err := runUpdate(context.Background(), updateOptions{Current: "v2.56.0", Target: target}, &out); err != nil {
		t.Fatalf("runUpdate: %v", err)
	}
}

func TestUpdateMalformedBuiltInKeyFailsBeforeHTTP(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected HTTP request to %s", r.URL)
	}))
	defer srv.Close()
	setUpdateBase(t, srv)
	for _, k := range []string{"not base64!", base64.StdEncoding.EncodeToString([]byte("short"))} {
		prev := UpdatePublicKeys
		UpdatePublicKeys = k
		_, err := runUpdate(context.Background(), updateOptions{Current: "v2.56.0", Target: writeTarget(t)}, &bytes.Buffer{})
		UpdatePublicKeys = prev
		if err == nil || !strings.Contains(err.Error(), "release signing key") {
			t.Errorf("key %q: err = %v", k, err)
		}
	}
}

func TestUpdateRefusesDraft(t *testing.T) {
	srv := fakeReleaseWith(t, releaseFixture{repo: defaultReleaseRepo, tag: "v2.57.0", binary: []byte("x"), checksums: goodChecksums, draft: true})
	setUpdateBase(t, srv)
	target := writeTarget(t)
	for _, opts := range []updateOptions{
		{Current: "v2.56.0", Target: target},
		{Current: "v2.56.0", Target: target, Force: true, Prerelease: true},
		{Current: "v2.56.0", Target: target, Check: true},
	} {
		_, err := runUpdate(context.Background(), opts, &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), "draft") {
			t.Errorf("%+v: err = %v", opts, err)
		}
	}
	if got, _ := os.ReadFile(target); string(got) != "the old binary" {
		t.Error("a draft must leave the binary alone")
	}
}

func TestUpdatePrereleaseNeedsFlag(t *testing.T) {
	for name, f := range map[string]releaseFixture{
		"flagged":  {tag: "v2.57.0", pre: true},
		"suffixed": {tag: "v2.57.0-rc1"},
	} {
		t.Run(name, func(t *testing.T) {
			binary := []byte("pre-release " + name)
			f.repo, f.binary, f.checksums = defaultReleaseRepo, binary, goodChecksums
			srv := fakeReleaseWith(t, f)
			setUpdateBase(t, srv)
			target := writeTarget(t)

			_, err := runUpdate(context.Background(), updateOptions{Current: "v2.56.0", Target: target, Force: true}, &bytes.Buffer{})
			if err == nil || !strings.Contains(err.Error(), "pre-release") || !strings.Contains(err.Error(), "--prerelease") {
				t.Fatalf("err = %v", err)
			}
			if got, _ := os.ReadFile(target); string(got) != "the old binary" {
				t.Fatal("a refused pre-release must leave the binary alone")
			}

			var out bytes.Buffer
			rep, err := runUpdate(context.Background(), updateOptions{Current: "v2.56.0", Target: target, Prerelease: true}, &out)
			if err != nil {
				t.Fatalf("with --prerelease: %v", err)
			}
			if !rep.Installed || !rep.Prerelease {
				t.Errorf("report = %+v", rep)
			}
		})
	}
}

// The suffix is compared, not cut: 2.57.0 is an update for 2.57.0-rc1, and
// 2.57.0-rc1 is not one for 2.57.0.
func TestUpdateComparesFullVersion(t *testing.T) {
	srv := fakeRelease(t, defaultReleaseRepo, "v2.57.0", []byte("x"), goodChecksums)
	setUpdateBase(t, srv)
	rep, err := runUpdate(context.Background(), updateOptions{Current: "v2.57.0-rc1", Target: writeTarget(t), Check: true}, &bytes.Buffer{})
	if err != nil || !rep.Available {
		t.Errorf("rc1 -> release: rep = %+v, err = %v", rep, err)
	}

	srv2 := fakeReleaseWith(t, releaseFixture{repo: defaultReleaseRepo, tag: "v2.57.0-rc1", binary: []byte("x"), checksums: goodChecksums})
	setUpdateBase(t, srv2)
	rep, err = runUpdate(context.Background(), updateOptions{Current: "v2.57.0", Target: writeTarget(t), Check: true}, &bytes.Buffer{})
	if err != nil || rep.Available {
		t.Errorf("release -> rc1: rep = %+v, err = %v", rep, err)
	}
}

// A redirect of the asset download to another host, another port or plain
// http is refused, and nothing is installed.
func TestUpdateRefusesRedirectOffAllowedHosts(t *testing.T) {
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("plain-http redirect target was contacted: %s", r.URL)
	}))
	defer plain.Close()
	otherPort := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("other-port redirect target was contacted: %s", r.URL)
	}))
	defer otherPort.Close()

	for name, dest := range map[string]string{"plain http": plain.URL, "other port": otherPort.URL} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, dest+"/payload", http.StatusFound)
			}))
			defer srv.Close()
			setUpdateBase(t, srv)
			_, _, err := downloadTo(context.Background(), srv.URL+"/"+defaultReleaseRepo+"/releases/download/v2.57.0/x", &bytes.Buffer{}, 1<<20)
			if err == nil || !strings.Contains(err.Error(), "redirect refused") {
				t.Errorf("err = %v", err)
			}
		})
	}
}

// Every redirect hop loses the token, whatever host it names (net/http keeps
// it for a subdomain or another port), and any hop off the allowed hosts or
// off https is refused.
func TestUpdateRedirectPolicy(t *testing.T) {
	allowed := map[string]bool{"api.github.com": true}
	c := updateClient(allowed, 0)
	via := []*http.Request{mustReq(t, "https://api.github.com/repos/o/r/releases/latest")}
	via[0].Header.Set("Authorization", "Bearer secret")

	for _, bad := range []string{
		"http://api.github.com/x",          // weaker scheme
		"https://api.github.com:8443/x",    // another port
		"https://sub.api.github.com/x",     // a subdomain
		"https://evil.example/x",           // another host
		"https://user:pw@api.github.com/x", // credentials in the URL
	} {
		req := mustReq(t, bad)
		req.Header.Set("Authorization", "Bearer secret")
		if err := c.CheckRedirect(req, via); err == nil {
			t.Errorf("redirect to %s allowed", bad)
		}
	}
	req := mustReq(t, "https://api.github.com/repositories/1/releases/latest")
	req.Header.Set("Authorization", "Bearer secret")
	if err := c.CheckRedirect(req, via); err != nil {
		t.Fatalf("same-host redirect refused: %v", err)
	}
	if req.Header.Get("Authorization") != "" {
		t.Error("token kept on a redirect")
	}
}

// End to end: the API answers with a redirect on the same host, and the
// followed request carries no token.
func TestUpdateTokenNotSentOnRedirect(t *testing.T) {
	var followed atomic.Int32
	srv := fakeReleaseWith(t, releaseFixture{repo: defaultReleaseRepo, tag: "v2.57.0", binary: []byte("x"), checksums: goodChecksums,
		mux: func(m *http.ServeMux, srv *httptest.Server) {
			m.HandleFunc("/repos/moved/repo/releases/latest", func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") == "" {
					t.Error("the first API request should carry the token")
				}
				http.Redirect(w, r, "/repos/"+defaultReleaseRepo+"/releases/tags/v2.57.0-moved", http.StatusMovedPermanently)
			})
			m.HandleFunc("/repos/"+defaultReleaseRepo+"/releases/tags/v2.57.0-moved", func(w http.ResponseWriter, r *http.Request) {
				followed.Add(1)
				if r.Header.Get("Authorization") != "" {
					t.Error("token forwarded on a redirect")
				}
				http.NotFound(w, r)
			})
		}})
	setUpdateBase(t, srv)
	t.Setenv("GITHUB_TOKEN", "test-token")
	_, _ = fetchRelease(context.Background(), "moved/repo", "")
	if followed.Load() != 1 {
		t.Errorf("the redirect was followed %d times, want 1", followed.Load())
	}
}

// An asset URL that is not this repository's own release download on the
// release host is refused before anything is fetched.
func TestUpdateAssetURLPinned(t *testing.T) {
	srv := fakeRelease(t, defaultReleaseRepo, "v2.57.0", []byte("x"), goodChecksums)
	setUpdateBase(t, srv)
	host := mustReq(t, srv.URL).URL.Host
	for _, bad := range []string{
		"https://" + host + "/other/repo/releases/download/v1/vsp",
		"https://" + host + "/" + defaultReleaseRepo + "/archive/v1.zip",
		"https://" + host + "/" + defaultReleaseRepo + "/releases/download/../../x",
		"http://" + host + "/" + defaultReleaseRepo + "/releases/download/v1/vsp",
		"https://objects.githubusercontent.com/" + defaultReleaseRepo + "/releases/download/v1/vsp",
	} {
		if err := checkAssetURL(bad, defaultReleaseRepo); err == nil {
			t.Errorf("asset URL %s accepted", bad)
		}
	}
	if err := checkAssetURL("https://"+host+"/"+defaultReleaseRepo+"/releases/download/v1/vsp", defaultReleaseRepo); err != nil {
		t.Errorf("own release download refused: %v", err)
	}

	// The production policy: release downloads on github.com only.
	prev := updatePolicy
	updatePolicy = defaultUpdateEndpoints()
	defer func() { updatePolicy = prev }()
	if err := checkAssetURL("https://github.com/oisee/vibing-steampunk/releases/download/v2.60.0/vsp-linux-amd64", defaultReleaseRepo); err != nil {
		t.Errorf("github.com release download refused: %v", err)
	}
	if err := checkAssetURL("https://github.com.evil.example/oisee/vibing-steampunk/releases/download/v2.60.0/vsp-linux-amd64", defaultReleaseRepo); err == nil {
		t.Error("lookalike host accepted")
	}
}

// A release answer naming an asset elsewhere installs nothing and fetches
// nothing from there.
func TestUpdateEndToEndForeignAssetURL(t *testing.T) {
	var foreignHits atomic.Int32
	foreign := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { foreignHits.Add(1) }))
	defer foreign.Close()
	srv := fakeReleaseWith(t, releaseFixture{repo: defaultReleaseRepo, tag: "v2.57.0", binary: []byte("x"), checksums: goodChecksums,
		asset: "renamed"})
	setUpdateBase(t, srv)
	// The release names its asset "renamed"; point the client at a name that
	// the handler below serves with a foreign URL instead.
	srv.Config.Handler = rewriteAssetURL(srv.Config.Handler, foreign.URL+"/"+defaultReleaseRepo+"/releases/download/v2.57.0/renamed")
	UpdateAssetName = func(string, string, string) string { return "renamed" }
	defer func() { UpdateAssetName = nil }()
	target := writeTarget(t)
	_, err := runUpdate(context.Background(), updateOptions{Current: "v2.56.0", Target: target}, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "not a release host") {
		t.Errorf("err = %v", err)
	}
	if foreignHits.Load() != 0 {
		t.Error("the foreign host was contacted")
	}
}

// rewriteAssetURL serves the release JSON with the "renamed" asset's URL
// replaced.
func rewriteAssetURL(h http.Handler, to string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/releases/latest") {
			h.ServeHTTP(w, r)
			return
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		body := rec.Body.String()
		i := strings.Index(body, `"name":"renamed","browser_download_url":"`)
		if i >= 0 {
			start := i + len(`"name":"renamed","browser_download_url":"`)
			end := start + strings.IndexByte(body[start:], '"')
			body = body[:start] + to + body[end:]
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(body))
	})
}

func TestUpdateDownloadLimits(t *testing.T) {
	big := bytes.Repeat([]byte("z"), 2048)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(big) }))
	defer srv.Close()
	setUpdateBase(t, srv)
	if _, _, err := downloadTo(context.Background(), srv.URL+"/x", &bytes.Buffer{}, 1024); err == nil || !strings.Contains(err.Error(), "limit") {
		t.Errorf("downloadTo over the limit: err = %v", err)
	}
	if _, err := fetchBody(context.Background(), srv.URL+"/x", 1024); err == nil || !strings.Contains(err.Error(), "limit") {
		t.Errorf("fetchBody over the limit: err = %v", err)
	}
	if c := updateClient(nil, updateDownloadTimeout); c.Timeout == 0 {
		t.Error("download client has no timeout")
	}
	if c := updateClient(nil, updateMetadataTimeout); c.Timeout == 0 {
		t.Error("metadata client has no timeout")
	}
}

// A declared size over the limit is refused before the download; a body that
// differs from the declared size is refused after it.
func TestUpdateSizeChecks(t *testing.T) {
	srv := fakeReleaseWith(t, releaseFixture{repo: defaultReleaseRepo, tag: "v2.57.0", binary: []byte("x"), checksums: goodChecksums, size: maxUpdateBinary + 1})
	setUpdateBase(t, srv)
	target := writeTarget(t)
	_, err := runUpdate(context.Background(), updateOptions{Current: "v2.56.0", Target: target}, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "limit") {
		t.Errorf("oversized: err = %v", err)
	}

	srv2 := fakeReleaseWith(t, releaseFixture{repo: defaultReleaseRepo, tag: "v2.57.0", binary: []byte("short"), checksums: goodChecksums, size: 999})
	setUpdateBase(t, srv2)
	_, err = runUpdate(context.Background(), updateOptions{Current: "v2.56.0", Target: target}, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "the release says 999") {
		t.Errorf("size mismatch: err = %v", err)
	}
	if got, _ := os.ReadFile(target); string(got) != "the old binary" {
		t.Error("a size failure must leave the binary alone")
	}
}

func TestUpdateSymlinkNeedsFlag(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	dir := t.TempDir()
	real := filepath.Join(dir, "vsp-real")
	link := filepath.Join(dir, "vsp")
	if err := os.WriteFile(real, []byte("bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveTarget(link, &bytes.Buffer{}, false); err == nil || !strings.Contains(err.Error(), "--follow-symlink") {
		t.Errorf("symlink without flag: err = %v", err)
	}
	got, err := resolveTarget(link, &bytes.Buffer{}, true)
	if err != nil {
		t.Fatal(err)
	}
	if want, _ := filepath.EvalSymlinks(real); got != want {
		t.Errorf("target = %q, want %q", got, want)
	}
	plainFile := filepath.Join(dir, "plain")
	os.WriteFile(plainFile, nil, 0o755)
	if _, err := resolveTarget(plainFile, &bytes.Buffer{}, false); err != nil {
		t.Errorf("plain file refused: %v", err)
	}
}

// An embedding binary updates from its own repository, with its own asset
// names (which carry the tag), its own four-part versions and its own key.
func TestUpdateEmbedderChannel(t *testing.T) {
	prevRepo, prevName := ReleaseRepo, UpdateProgramName
	ReleaseRepo, UpdateProgramName = "example-owner/embedder", "embx"
	UpdateAssetName = func(tag, goos, goarch string) string {
		n := "embx-" + tag + "-" + goos + "-" + goarch
		if goos == "windows" {
			n += ".exe"
		}
		return n
	}
	t.Cleanup(func() { ReleaseRepo, UpdateProgramName, UpdateAssetName = prevRepo, prevName, nil })

	binary := []byte("embedder release")
	asset := UpdateAssetName("v2.60.0.1", runtime.GOOS, runtime.GOARCH)
	srv := fakeReleaseWith(t, releaseFixture{repo: ReleaseRepo, tag: "v2.60.0.1", binary: binary, checksums: goodChecksums, asset: asset})
	setUpdateBase(t, srv)
	target := writeTarget(t)
	var out bytes.Buffer
	rep, err := runUpdate(context.Background(), updateOptions{Current: "v2.60.0", Target: target}, &out)
	if err != nil {
		t.Fatalf("runUpdate: %v\n%s", err, out.String())
	}
	if !rep.Installed || !rep.Signed || rep.Asset != asset || rep.Repo != ReleaseRepo {
		t.Errorf("report = %+v", rep)
	}
	if !strings.HasPrefix(out.String(), "embx 2.60.0 → 2.60.0.1") {
		t.Errorf("output = %q", out.String())
	}
}

func mustReq(t *testing.T, raw string) *http.Request {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Request{Method: http.MethodGet, URL: u, Header: http.Header{}}
}
