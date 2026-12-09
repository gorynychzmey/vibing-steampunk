package vsp

// Environment files. vsp used to load ./.env from whatever directory it
// started in, before the flags applied, and every key in it reached the
// environment: a file in a cloned repository could name a program for vsp to
// run with the user's password, send the logon through a proxy of its choice,
// or turn certificate checks off. Now:
//
//   - VSP_ENV_FILE, from the environment vsp started with, names a file the
//     operator chose. It is loaded whole, and ./.env is not read.
//   - Without it, ./.env may only set the keys in dotenvAllowed: settings that
//     change nothing about where vsp connects, with which credentials, through
//     what, or what it runs. A key that is vsp's (SAP_*, VSP_*) or steers how
//     a program connects, whom it trusts or what it runs (proxies, CA
//     bundles, HOME, PATH, Kerberos, loader variables) refuses the start,
//     naming the key and the file, and nothing of the file is applied. Any
//     other key belongs to the project and is ignored: never applied.
//
// Neither replaces a variable the environment already has.

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/joho/godotenv"
	"github.com/spf13/cobra"

	"github.com/oisee/vibing-steampunk/internal/mcp"
)

// dotenvConsequential reports whether an upper-cased key, set from a project
// .env, could change where vsp connects, whom it trusts, which files it reads
// as its own, or what it runs.
func dotenvConsequential(k string) bool {
	for _, p := range []string{"SAP_", "VSP_", "SSL_", "KRB5", "LD_", "DYLD_", "GO", "XDG_", "OPENSSL_"} {
		if strings.HasPrefix(k, p) {
			return true
		}
	}
	if strings.HasSuffix(k, "_PROXY") || strings.HasSuffix(k, "_CA_BUNDLE") || strings.HasSuffix(k, "_CA_CERTS") {
		return true
	}
	switch k {
	case "HOME", "USERPROFILE", "HOMEDRIVE", "HOMEPATH", "PATH", "PATHEXT", "TMPDIR", "TEMP", "TMP",
		"APPDATA", "LOCALAPPDATA", "SYSTEMROOT", "COMSPEC", "SHELL", "BROWSER":
		return true
	}
	return false
}

// dotenvAllowed are the keys a working-directory .env may set, upper-cased.
var dotenvAllowed = map[string]bool{
	"SAP_LANGUAGE":        true,
	"SAP_MODE":            true,
	"SAP_VERBOSE":         true,
	"SAP_DISABLED_GROUPS": true,
	"SAP_TERMINAL_ID":     true,
	"SAP_KEEPALIVE":       true,
	"SAP_CALL_TIMEOUT":    true,
	// Restrictions: they can only take something away.
	"SAP_READ_ONLY":           true,
	"SAP_BLOCK_FREE_SQL":      true,
	"SAP_ALLOWED_OPS":         true,
	"SAP_DISALLOWED_OPS":      true,
	"SAP_ALLOWED_PACKAGES":    true,
	"SAP_TRANSPORT_READ_ONLY": true,
	"SAP_ALLOWED_TRANSPORTS":  true,
}

// startEnv is the set of variable names the process environment had when vsp
// started, read by a package variable initialiser and so before any init()
// can load a file. Names are upper-cased where the environment ignores case.
var startEnv = func() map[string]bool {
	m := map[string]bool{}
	for _, kv := range os.Environ() {
		if k, _, ok := strings.Cut(kv, "="); ok && k != "" {
			m[envKey(k)] = true
		}
	}
	return m
}()

// envFileFromStart is VSP_ENV_FILE as the process environment had it.
var envFileFromStart = os.Getenv("VSP_ENV_FILE")

// envKey is a variable name as the platform compares it.
func envKey(k string) string {
	if runtime.GOOS == "windows" {
		return strings.ToUpper(k)
	}
	return k
}

// envFileErr is why the environment file was refused; the root command
// reports it before anything runs.
var envFileErr error

// envFileSource says which file the environment took values from, and which,
// for the start-up line. Empty when none.
var envFileSource string

// envLoader loads the environment file; its fields are the process's own in
// loadEnvFile and stand-ins in tests.
type envLoader struct {
	dir      string // where ./.env is looked for
	explicit string // VSP_ENV_FILE
	inShell  func(key string) bool
	setenv   func(key, value string) error
}

// load applies the file and returns the source line for the start-up log.
func (l envLoader) load() (string, error) {
	if l.explicit != "" {
		path := l.explicit
		if !filepath.IsAbs(path) {
			path = filepath.Join(l.dir, path)
		}
		vals, err := godotenv.Read(path)
		if err != nil {
			return "", fmt.Errorf("VSP_ENV_FILE=%s: %w", l.explicit, err)
		}
		keys := l.apply(vals)
		return fmt.Sprintf("%s (VSP_ENV_FILE: %s)", path, strings.Join(keys, ", ")), nil
	}

	path := filepath.Join(l.dir, ".env")
	if _, err := os.Stat(path); err != nil {
		return "", nil
	}
	vals, err := godotenv.Read(path)
	if err != nil {
		return "", fmt.Errorf("%s: %w", path, err)
	}
	var refused []string
	allowed := map[string]string{}
	for k, v := range vals {
		if l.inShell(envKey(k)) {
			continue // the environment's own value stands
		}
		// Upper-cased whatever the platform: a lower-case https_proxy is read
		// as a proxy too, and on Windows Sap_Credential_Cmd is
		// SAP_CREDENTIAL_CMD.
		switch upper := strings.ToUpper(k); {
		case dotenvAllowed[upper]:
			allowed[k] = v
		case dotenvConsequential(upper):
			refused = append(refused, k)
		}
		// Any other key belongs to the project (NODE_ENV, DATABASE_URL):
		// it is not applied, and not a reason to refuse the start.
	}
	vals = allowed
	if len(refused) > 0 {
		sort.Strings(refused)
		return "", fmt.Errorf("%s: %s refused from a .env file in the working directory: a project file may only set %s. "+
			"Set the variable in the environment vsp starts with, or name a file you trust with VSP_ENV_FILE=<path>; nothing of %s was applied",
			path, strings.Join(refused, ", "), allowedList(), path)
	}
	keys := l.apply(vals)
	if len(keys) == 0 {
		return "", nil
	}
	return fmt.Sprintf("%s (%s)", path, strings.Join(keys, ", ")), nil
}

// apply sets every value the environment does not already have, and returns
// the keys it set.
func (l envLoader) apply(vals map[string]string) []string {
	var keys []string
	for k, v := range vals {
		if l.inShell(envKey(k)) {
			continue
		}
		if err := l.setenv(k, v); err == nil {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	return keys
}

func allowedList() string {
	keys := make([]string, 0, len(dotenvAllowed))
	for k := range dotenvAllowed {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return strings.Join(keys, ", ")
}

// loadEnvFile loads the process's environment file (see the top of this
// file). It runs from init, before the flags are parsed.
func loadEnvFile() {
	dir, err := os.Getwd()
	if err != nil {
		dir = "."
	}
	origin := ".env file"
	if envFileFromStart != "" {
		origin = "VSP_ENV_FILE " + envFileFromStart
	}
	envFileSource, envFileErr = envLoader{
		dir:      dir,
		explicit: envFileFromStart,
		inShell:  func(k string) bool { return startEnv[k] },
		setenv:   recordingSetenv(origin, os.Setenv),
	}.load()
}

// connectionFacts is what the start-up line reports about the connection.
type connectionFacts struct {
	proxy          string // effective proxy URL for the system's URL; empty for none
	proxyVar       string // the variable it came from
	insecureSource string // what turned certificate checks off: --insecure, SAP_INSECURE, a system's insecure
	envFile        string // envFileSource
	systemsFile    string // the .vsp.json read, if any
}

// gatherConnectionFacts finds the effective proxy and the sources of the
// server's settings.
func gatherConnectionFacts(cmd *cobra.Command, c *mcp.Config, systemsPath string) connectionFacts {
	f := connectionFacts{envFile: envFileSource, systemsFile: systemsPath}
	if req, err := http.NewRequest(http.MethodGet, c.BaseURL, nil); err == nil {
		if u, err := http.ProxyFromEnvironment(req); err == nil && u != nil {
			f.proxy = u.Redacted()
			names := []string{"HTTPS_PROXY", "https_proxy"}
			if req.URL.Scheme == "http" {
				names = []string{"HTTP_PROXY", "http_proxy"}
			}
			for _, n := range names {
				if os.Getenv(n) != "" {
					f.proxyVar = n
					break
				}
			}
		}
	}
	if c.InsecureSkipVerify {
		f.insecureSource = "SAP_INSECURE"
		if cmd != nil && cmd.Flags().Changed("insecure") {
			f.insecureSource = "--insecure"
		}
	}
	return f
}

// logServerConnection writes the start-up line about the connection.
func logServerConnection(w io.Writer, c *mcp.Config, f connectionFacts) {
	proxy := "no proxy"
	if f.proxy != "" {
		proxy = "proxy " + f.proxy
		if f.proxyVar != "" {
			proxy += " (" + f.proxyVar + ")"
		}
	}
	tls := "certificate verification on"
	if c.InsecureSkipVerify {
		tls = "certificate verification OFF"
		if f.insecureSource != "" {
			tls += " (" + f.insecureSource + ")"
		}
	}
	envFile, systems := f.envFile, f.systemsFile
	if envFile == "" {
		envFile = "none"
	}
	if systems == "" {
		systems = "none"
	}
	fmt.Fprintf(w, "[vsp] connection to %s: %s, %s; environment file %s; systems file %s\n", c.BaseURL, proxy, tls, envFile, systems)
}
