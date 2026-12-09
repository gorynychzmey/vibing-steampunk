package vsp

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/oisee/vibing-steampunk/pkg/adt"
)

// restrictedCLIEnv puts the CLI in an empty directory and HOME with a clean
// SAP_* environment, starts a fake ADT server that records every request, and
// writes a .vsp.json whose default system "devsys" points at it with the given
// extra keys (`"disallowed_ops":"CDUAWL"`, say). The gateway of the system is
// a fake that only counts dials.
func restrictedCLIEnv(t *testing.T, extra string) (seen func() []string, dials func() int64) {
	t.Helper()
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("HOME", dir)
	for _, name := range envOnlyCLIVars {
		t.Setenv(name, "")
	}
	saved := systemName
	systemName = ""
	t.Cleanup(func() { systemName = saved })

	var mu sync.Mutex
	var requests []string
	sap := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests = append(requests, r.Method+" "+r.URL.Path)
		mu.Unlock()
		w.Header().Set("x-csrf-token", "AbCdEfGhIjKlMnOpQrStUv==")
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(sap.Close)

	port, dials := cliFakeGateway(t)
	if extra != "" {
		extra = "," + extra
	}
	cfg := fmt.Sprintf(`{"default":"devsys","systems":{"devsys":{"url":%q,"client":"001",
	  "user":"TESTUSER","password":"secret",
	  "rfc_host":"127.0.0.1","rfc_sysnr":"00","rfc_port":%d,"rfc_user":"TESTUSER","rfc_password":"secret"%s}}}`, sap.URL, port, extra)
	if err := os.WriteFile(".vsp.json", []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), requests...)
	}, dials
}

// writes reports the requests that are not GET or HEAD.
func writes(requests []string) []string {
	var out []string
	for _, r := range requests {
		if !strings.HasPrefix(r, "GET ") && !strings.HasPrefix(r, "HEAD ") {
			out = append(out, r)
		}
	}
	return out
}

// A system's operation lists reach every client the CLI builds from it.
func TestCLIClientCarriesTheSystemsOperationLists(t *testing.T) {
	restrictedCLIEnv(t, `"disallowed_ops":"CDUAWL","allowed_ops":"RSQCDUAWLI"`)
	params, err := resolveSystemParams(adtRequestCmd)
	if err != nil {
		t.Fatal(err)
	}
	client, err := getClient(params)
	if err != nil {
		t.Fatal(err)
	}
	s := client.Safety()
	if s.DisallowedOps != "CDUAWL" || s.AllowedOps != "RSQCDUAWLI" {
		t.Fatalf("operation lists did not reach the client: %+v", s)
	}
	if err := s.CheckOperation(adt.OpUpdate, "UpdateSource"); err == nil {
		t.Error("an update passed the client's safety on a system that disallows it")
	}
}

// The raw ADT request names no object, so the object restrictions cannot be
// applied to it: on a restricted system, anything but a read is refused
// before it is sent.
func TestADTRequestRefusesWritesOnARestrictedSystem(t *testing.T) {
	cases := map[string][]string{
		"PUT source":  {"PUT", "/sap/bc/adt/programs/programs/zdemo/source/main"},
		"DELETE":      {"DELETE", "/sap/bc/adt/programs/programs/zdemo"},
		"POST lock":   {"POST", "/sap/bc/adt/programs/programs/zdemo?_action=LOCK&accessMode=MODIFY"},
		"POST create": {"post", "/sap/bc/adt/cts/transportrequests"},
	}
	for _, restriction := range []string{
		`"disallowed_ops":"CDUAWL"`,
		`"disallowed_ops":"D"`,
		`"allowed_ops":"RSQ"`,
		`"allowed_packages":["$TMP"]`,
		`"read_only":true`,
	} {
		for name, args := range cases {
			t.Run(restriction+" "+name, func(t *testing.T) {
				seen, _ := restrictedCLIEnv(t, restriction)
				err := adtRequestCmd.RunE(adtRequestCmd, args)
				if err == nil || !strings.Contains(err.Error(), "refused") && !strings.Contains(err.Error(), "blocked") {
					t.Fatalf("want a refusal, got %v", err)
				}
				if w := writes(seen()); len(w) != 0 {
					t.Errorf("a refused raw write was sent: %v", w)
				}
			})
		}
	}
}

// A read stays allowed on a restricted system, and a system with no
// restrictions keeps its raw writes.
func TestADTRequestReadsAndUnrestrictedWrites(t *testing.T) {
	seen, _ := restrictedCLIEnv(t, `"disallowed_ops":"CDUAWL","allowed_packages":["$TMP"]`)
	if err := adtRequestCmd.RunE(adtRequestCmd, []string{"GET", "/sap/bc/adt/discovery"}); err != nil {
		t.Fatalf("a read was refused: %v", err)
	}
	if got := seen(); len(got) == 0 {
		t.Error("the read never reached the system")
	}

	seen, _ = restrictedCLIEnv(t, "")
	if err := adtRequestCmd.RunE(adtRequestCmd, []string{"PUT", "/sap/bc/adt/programs/programs/zdemo/source/main"}); err != nil {
		t.Fatalf("a raw write on an unrestricted system was refused: %v", err)
	}
	if w := writes(seen()); len(w) == 0 {
		t.Error("the raw write never reached the unrestricted system")
	}
}

// The RFC tunnel applies the system's whole restriction set, not only
// read_only: the operation lists refuse calls, reports and tunnelled writes,
// and the package and transport restrictions refuse tunnelled writes, which
// name no object to check.
func TestRFCCLIAppliesTheWholeRestrictionSet(t *testing.T) {
	for _, restriction := range []string{`"disallowed_ops":"CDUAWL"`, `"disallowed_ops":"W"`, `"allowed_ops":"RSQ"`} {
		for name, c := range rfcWriteCommands() {
			t.Run(restriction+" "+name, func(t *testing.T) {
				_, dials := restrictedCLIEnv(t, restriction)
				assertRefusedBeforeGateway(t, c, dials)
			})
		}
	}
	for _, restriction := range []string{`"allowed_packages":["$TMP"]`, `"enable_transports":true,"allowed_transports":["TR*"]`, `"transport_read_only":true`} {
		for _, args := range [][]string{{"POST", "/sap/bc/adt/cts/transportrequests"}, {"PUT", "/sap/bc/adt/programs/programs/zdemo/source/main"}} {
			t.Run(restriction+" adt "+args[0], func(t *testing.T) {
				_, dials := restrictedCLIEnv(t, restriction)
				err := rfcADTCmd.RunE(rfcADTCmd, args)
				if err == nil || !strings.Contains(err.Error(), "refused") && !strings.Contains(err.Error(), "blocked") {
					t.Fatalf("want a refusal, got %v", err)
				}
				if n := dials(); n != 0 {
					t.Errorf("a refused tunnelled write dialled the gateway %d time(s)", n)
				}
			})
		}
	}
}

// The environment's restrictions add to a named system's: SAP_DISALLOWED_OPS
// holds even when the system's entry does not mention it.
func TestCLIEnvironmentRestrictionsAddToTheSystems(t *testing.T) {
	seen, dials := restrictedCLIEnv(t, "")
	t.Setenv("SAP_DISALLOWED_OPS", "UDW")
	if err := adtRequestCmd.RunE(adtRequestCmd, []string{"PUT", "/sap/bc/adt/programs/programs/zdemo/source/main"}); err == nil {
		t.Error("SAP_DISALLOWED_OPS did not refuse a raw write")
	}
	if w := writes(seen()); len(w) != 0 {
		t.Errorf("a refused raw write was sent: %v", w)
	}
	assertRefusedBeforeGateway(t, rfcWriteCommands()["call"], dials)
}

// A modelled write from the command line (description) is refused by the
// system's operation list before anything is written.
func TestDescriptionRefusedByTheSystemsOperationList(t *testing.T) {
	seen, _ := restrictedCLIEnv(t, `"disallowed_ops":"CDUAWL"`)
	err := descriptionCmd.RunE(descriptionCmd, []string{"PROG", "ZDEMO", "new text"})
	if err == nil || !strings.Contains(err.Error(), "blocked by safety configuration") {
		t.Fatalf("want a safety refusal, got %v", err)
	}
	if w := writes(seen()); len(w) != 0 {
		t.Errorf("a refused description change was sent: %v", w)
	}
}

// A systems file that cannot be loaded (here: a key vsp does not know) is not
// "no systems file": the CLI must not fall back to the SAP_* logon and run
// without the default system's restrictions and pin.
func TestCLIRefusesAnUnreadableSystemsFileInsteadOfFallingBack(t *testing.T) {
	seen, _ := restrictedCLIEnv(t, `"read_only":true,"disalowed_ops":"CDUA"`)
	t.Setenv("SAP_URL", "http://127.0.0.1:1")
	t.Setenv("SAP_USER", "TESTUSER")
	t.Setenv("SAP_PASSWORD", "secret")
	err := adtRequestCmd.RunE(adtRequestCmd, []string{"PUT", "/sap/bc/adt/programs/programs/zdemo/source/main"})
	if err == nil || !strings.Contains(err.Error(), "disalowed_ops") {
		t.Fatalf("want the systems file's error, got %v", err)
	}
	if got := seen(); len(got) != 0 {
		t.Errorf("requests were sent: %v", got)
	}
}

// The ZADT_VSP write commands are gated by the client's whole safety, not by
// read-only alone: the system's operation lists and package allowlist refuse
// them before a file is read or a connection opened.
func TestZADTVSPWriteCommandsApplyTheWholeRestrictionSet(t *testing.T) {
	for _, tc := range []struct {
		name        string
		restriction string
		run         func() error
	}{
		{"git import-zip, creates disallowed", `"disallowed_ops":"C"`, func() error {
			restoreCommandFlags(t)
			_ = gitImportZipCmd.Flags().Set("package", "$TMP")
			return gitImportZipCmd.RunE(gitImportZipCmd, []string{"missing.zip"})
		}},
		{"git import-zip, package not allowed", `"allowed_packages":["ZDEMO*"]`, func() error {
			restoreCommandFlags(t)
			_ = gitImportZipCmd.Flags().Set("package", "$TMP")
			return gitImportZipCmd.RunE(gitImportZipCmd, []string{"missing.zip"})
		}},
		{"git delete-objects, deletes disallowed", `"disallowed_ops":"D"`, func() error {
			restoreCommandFlags(t)
			_ = gitDeleteObjectsCmd.Flags().Set("package", "$TMP")
			return gitDeleteObjectsCmd.RunE(gitDeleteObjectsCmd, []string{"PROG ZDEMO"})
		}},
		{"transport upload, transports disallowed", `"enable_transports":true,"disallowed_ops":"X"`, func() error {
			restoreCommandFlags(t)
			_ = transportUploadCmd.Flags().Set("cofile", "K900001.DEV")
			_ = transportUploadCmd.Flags().Set("datafile", "R900001.DEV")
			return transportUploadCmd.RunE(transportUploadCmd, nil)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seen, _ := restrictedCLIEnv(t, tc.restriction)
			err := tc.run()
			if err == nil || !strings.Contains(err.Error(), "blocked") && !strings.Contains(err.Error(), "not allowed") {
				t.Fatalf("want a safety refusal, got %v", err)
			}
			if w := writes(seen()); len(w) != 0 {
				t.Errorf("a refused command wrote: %v", w)
			}
		})
	}
}

// A .vsp.json in the working directory that names an RFC gateway without its
// own rfc_user/rfc_password is refused: the gateway would get the system's
// password or one from the environment. Nothing is dialled.
func TestRFCCLIProjectGatewayGetsNoOutsideCredential(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("HOME", t.TempDir()) // the home directory is elsewhere
	for _, name := range envOnlyCLIVars {
		t.Setenv(name, "")
	}
	saved := systemName
	systemName = ""
	t.Cleanup(func() { systemName = saved })
	t.Setenv("VSP_DEVSYS_PASSWORD", "from-environment")
	port, dials := cliFakeGateway(t)
	cfg := fmt.Sprintf(`{"default":"devsys","systems":{"devsys":{"url":"http://127.0.0.1:1","client":"001","user":"TESTUSER",
	  "rfc_host":"127.0.0.1","rfc_sysnr":"00","rfc_port":%d}}}`, port)
	if err := os.WriteFile(".vsp.json", []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	err := rfcPingCmd.RunE(rfcPingCmd, nil)
	if err == nil || !strings.Contains(err.Error(), "outside the home directory") {
		t.Fatalf("want a refusal, got %v", err)
	}
	if n := dials(); n != 0 {
		t.Errorf("the project's gateway was dialled %d time(s)", n)
	}
}
