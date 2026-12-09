package vsp

import (
	"testing"
)

// A switch given on the command line wins over the environment in both
// directions, so a caller that starts vsp (a profile, a launcher) can set each
// one explicitly to false and be authoritative: SAP_SAML_AUTH=true from
// wherever cannot turn on a logon flow the command line turned off.
func TestExplicitFalseFlagsBeatTheEnvironment(t *testing.T) {
	isolateServer(t)
	for _, k := range []string{"SAP_SAML_AUTH", "SAP_BROWSER_AUTH", "SAP_SSO", "SAP_INSECURE", "SAP_READ_ONLY", "SAP_ENABLE_TRANSPORTS", "SAP_ALLOW_TRANSPORTABLE_EDITS"} {
		t.Setenv(k, "true")
	}
	for _, f := range []string{"saml-auth", "browser-auth", "sso", "insecure", "enable-transports"} {
		if err := rootCmd.Flags().Set(f, "false"); err != nil {
			t.Fatal(err)
		}
	}
	_ = rootCmd.LocalFlags() // as Execute would: the persistent flags join the command's
	if err := rootCmd.Flags().Set("allow-transportable-edits", "false"); err != nil {
		t.Fatal(err)
	}
	cfg.BaseURL = ""
	resolveConfig(rootCmd)
	if cfg.InsecureSkipVerify || cfg.EnableTransports || cfg.AllowTransportableEdits {
		t.Errorf("an explicit false lost to the environment: insecure %v transports %v edits %v",
			cfg.InsecureSkipVerify, cfg.EnableTransports, cfg.AllowTransportableEdits)
	}
	if interactiveLogon(rootCmd) || ssoRequested(rootCmd) {
		t.Error("a logon flow turned off on the command line is on")
	}
	// Each would fail for want of a URL if it ran.
	for name, run := range map[string]func() error{
		"saml":    func() error { return processSAMLAuth(rootCmd) },
		"browser": func() error { return processBrowserAuth(rootCmd) },
		"sso":     func() error { return processSSOAuth(rootCmd) },
	} {
		if err := run(); err != nil {
			t.Errorf("%s ran although --%s=false: %v", name, name, err)
		}
	}
}
