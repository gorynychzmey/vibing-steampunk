package adt

import (
	"os"
	"runtime"
	"strings"
)

// helperEnvNames are the variables a helper program vsp starts (a credential
// command, the SSO capture helper, the logon browser) receives: what a program
// needs to find itself, its user's files, a display, a keyring or an agent,
// and a proxy. vsp's own logon variables and anything else stay behind: a
// helper must not receive the passwords vsp holds for other systems.
var helperEnvNames = []string{
	"PATH", "HOME", "USER", "LOGNAME", "SHELL", "LANG", "LANGUAGE", "LC_ALL", "LC_CTYPE", "LC_MESSAGES", "TZ",
	"TMPDIR", "TEMP", "TMP",
	"DISPLAY", "WAYLAND_DISPLAY", "XAUTHORITY", "XDG_RUNTIME_DIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME",
	"XDG_CACHE_HOME", "XDG_SESSION_TYPE", "XDG_DATA_DIRS", "XDG_CONFIG_DIRS", "XDG_CURRENT_DESKTOP",
	"XDG_SESSION_DESKTOP", "DESKTOP_SESSION", "GDK_BACKEND",
	"DBUS_SESSION_BUS_ADDRESS", "SSH_AUTH_SOCK", "GNUPGHOME", "GPG_AGENT_INFO",
	// Kerberos: the browser's SPNEGO logon and kinit-based helpers need the
	// credential cache and configuration (a location, not a secret).
	"KRB5CCNAME", "KRB5_CONFIG", "KRB5_KTNAME",
	"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "ALL_PROXY",
	"WSL_DISTRO_NAME", "WSL_INTEROP", "WSLENV",
	// Windows.
	"SYSTEMROOT", "SYSTEMDRIVE", "WINDIR", "COMSPEC", "PATHEXT", "USERPROFILE", "USERNAME", "USERDOMAIN",
	"APPDATA", "LOCALAPPDATA", "PROGRAMDATA", "PROGRAMFILES", "PROGRAMFILES(X86)", "PROGRAMW6432",
	"COMMONPROGRAMFILES", "COMMONPROGRAMFILES(X86)", "COMMONPROGRAMW6432", "HOMEDRIVE", "HOMEPATH",
	"ALLUSERSPROFILE", "PUBLIC", "COMPUTERNAME", "LOGONSERVER", "USERDNSDOMAIN", "SESSIONNAME",
	"NUMBER_OF_PROCESSORS", "PROCESSOR_ARCHITECTURE", "PROCESSOR_IDENTIFIER", "PROCESSOR_LEVEL", "PROCESSOR_REVISION", "OS",
}

// helperEnvAllowed says whether a variable goes to a helper: one of
// helperEnvNames, or one the operator lists in VSP_HELPER_ENV (comma
// separated). Names compare without case: on Windows they are the same
// variable, and elsewhere http_proxy is a proxy as much as HTTP_PROXY.
func helperEnvAllowed(name string, extra []string) bool {
	up := strings.ToUpper(name)
	for _, n := range helperEnvNames {
		if up == n {
			return true
		}
	}
	for _, n := range extra {
		if runtime.GOOS == "windows" {
			if strings.EqualFold(n, name) {
				return true
			}
		} else if n == name {
			return true
		}
	}
	return false
}

func helperEnvExtra() []string {
	var out []string
	for _, n := range strings.Split(os.Getenv("VSP_HELPER_ENV"), ",") {
		if n = strings.TrimSpace(n); n != "" {
			out = append(out, n)
		}
	}
	return out
}

// HelperEnv is the environment of a helper program: the variables of the
// process that helperEnvAllowed lets through.
func HelperEnv() []string {
	extra := helperEnvExtra()
	var env []string
	for _, kv := range os.Environ() {
		if k, _, ok := strings.Cut(kv, "="); ok && helperEnvAllowed(k, extra) {
			env = append(env, kv)
		}
	}
	return env
}

// BlankedEnv is NAME= for every variable of the process that a helper must
// not see, for a launcher that can only add to the process environment (the
// browser's): a later empty value replaces the inherited one.
func BlankedEnv() []string {
	extra := helperEnvExtra()
	var env []string
	for _, kv := range os.Environ() {
		if k, _, ok := strings.Cut(kv, "="); ok && k != "" && !helperEnvAllowed(k, extra) {
			env = append(env, k+"=")
		}
	}
	return env
}
