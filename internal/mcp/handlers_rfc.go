// handlers_rfc.go adds classic RFC to the universal SAP tool: action="rfc" with
// an op in params. RFC is a second protocol to the same system (gateway instead
// of HTTP/ADT), served by the SDK-free open-rfc-go client. It is one action, not
// a family of tools, so the MCP tool space stays a single SAP tool.
package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	openrfc "github.com/oisee/open-rfc-go/rfc"

	"github.com/oisee/vibing-steampunk/pkg/adt"
	"github.com/oisee/vibing-steampunk/pkg/config"
	"github.com/oisee/vibing-steampunk/pkg/saprfc"
)

// routeRFCAction handles SAP(action="rfc", …).
//
//	SAP(action="rfc", params={"op":"info"})                       — RFC_SYSTEM_INFO
//	SAP(action="rfc", params={"op":"ping"})                       — RFC_PING
//	SAP(action="rfc", params={"op":"probe"})                      — system fingerprint:
//	    release, components, helper presence, and what this user may call
//	SAP(action="rfc", target="BAPI_USER_*", params={"op":"search"})
//	SAP(action="rfc", target="STFC_CONNECTION")                   — describe (default)
//	SAP(action="rfc", target="Z_DOUBLE", params={"op":"call","args":{"N":21}})
//	SAP(action="rfc", target="T000", params={"op":"read_table","fields":["MANDT"],"top":5})
//	SAP(action="rfc", target="ZREPORT", params={"op":"run","variant":"V1","params":{"P_WERKS":"1000"}})
//	                                                                — background job, spool, job log
//	SAP(action="rfc", target="VSP_ZREPORT", params={"op":"job","job_count":"12345678"})
//
// The destination is this server's own gateway. params host / sysnr / port may
// only name it again: one that differs is refused, because the configured RFC
// credentials only go to the server's own system. The logon account is the
// configured one: params user, password and client are refused.
func (s *Server) routeRFCAction(ctx context.Context, action, objectType, objectName string, params map[string]any) (result *mcp.CallToolResult, handled bool, rfcErr error) {
	if action != "rfc" {
		return nil, false, nil
	}
	// The target is a plain name (FM or table), so parseTarget puts it in objectType.
	name := strings.TrimSpace(objectName)
	if name == "" {
		name = strings.TrimSpace(objectType)
	}
	op := strings.ToLower(getStringParam(params, "op"))
	if op == "" {
		switch {
		case name == "":
			op = "info"
		case params["args"] != nil:
			op = "call"
		default:
			op = "describe"
		}
	}
	// With an explicit op the name may also come as a named parameter, which is
	// how the help has always spelled read_table and search.
	if name == "" {
		if key := rfcNameKey(op); key != "" {
			name = strings.TrimSpace(getStringParam(params, key))
		}
	}

	// run starts a background job that does whatever the report does, so it
	// passes the safety configuration first, as ExecuteABAP does (OpWorkflow):
	// --read-only and --disallowed-ops W refuse it before any connection.
	if op == "run" {
		if err := s.adtClient.Safety().CheckOperation(adt.OpWorkflow, "RunReport"); err != nil {
			return nil, true, err
		}
	}

	// Executing a function module does whatever the module does — post a
	// document, change a user, start a job — so "call" is gated like
	// ExecuteABAP, as a workflow operation, which --read-only refuses. It is
	// checked before logon, so a refused call sends nothing to the gateway.
	// Apart from run, gated above, the other ops only read: system info, ping,
	// the interface metadata, TFDIR/TADIR/CVERS and RFC_READ_TABLE rows, and
	// RFC_SIMULATE_AUTH_CHECK.
	if op == "call" {
		if err := s.adtClient.Safety().CheckOperation(adt.OpWorkflow, "RFCCall"); err != nil {
			return nil, true, err
		}
	}
	// A caller's WHERE clause goes to RFC_READ_TABLE as written: a free
	// query on any table, so --block-free-sql refuses it as it refuses
	// RunQuery. A read without one, and search's own TFDIR filter, stay.
	switch op {
	case "read_table", "read-table", "table":
		if strings.TrimSpace(getStringParam(params, "where")) != "" {
			if err := s.adtClient.Safety().CheckOperation(adt.OpFreeSQL, "RFCReadTable"); err != nil {
				return nil, true, err
			}
		}
	}

	c, release, err := s.rfcClientFor(ctx, params)
	if err != nil {
		return nil, true, err
	}
	defer release()

	// A dead shared connection must not poison every later call.
	defer func() {
		if rfcErr != nil && (errors.Is(rfcErr, openrfc.ErrTransport) || errors.Is(rfcErr, openrfc.ErrClosed)) {
			s.dropSharedRFC(ctx)
		}
	}()

	switch op {
	case "info":
		r, err := c.Call(ctx, "RFC_SYSTEM_INFO", nil)
		if err != nil {
			return nil, true, err
		}
		return rfcResult(r.Get("RFCSI_EXPORT"))
	case "probe":
		dest, derr := s.rfcDestination(params)
		if derr != nil {
			return nil, true, derr
		}
		probe, perr := saprfc.RunProbe(ctx, c, dest)
		if perr != nil {
			return nil, true, perr
		}
		return rfcResult(probe)
	case "ping":
		if _, err := c.Call(ctx, "RFC_PING", nil); err != nil {
			return nil, true, err
		}
		return mcp.NewToolResultText("ok"), true, nil
	case "describe":
		if name == "" {
			return nil, true, fmt.Errorf("describe needs a function module in target")
		}
		tool, err := c.DescribeTool(ctx, strings.ToUpper(name))
		if err != nil {
			return nil, true, err
		}
		return rfcResult(tool)
	case "call":
		if name == "" {
			return nil, true, fmt.Errorf("call needs a function module in target")
		}
		args, _ := params["args"].(map[string]any)
		r, err := c.Call(ctx, strings.ToUpper(name), openrfc.Params(args))
		if err != nil {
			return nil, true, err
		}
		return rfcResult(r)
	case "search":
		like := strings.ReplaceAll(strings.ToUpper(name), "*", "%")
		if like == "" {
			return nil, true, fmt.Errorf("search needs a name mask in target")
		}
		if !strings.Contains(like, "%") {
			like = "%" + like + "%"
		}
		where := "FUNCNAME LIKE '" + like + "'"
		if all, ok := getBoolParam(params, "all"); !ok || !all {
			// 'R' and 'X' are both remote-enabled; 'X' additionally marks the
			// interface basXML-capable, which SAP sets on every FM with
			// deep/nested parameters. See pkg/saprfc/adt.go.
			where += " AND FMODE IN ( 'R', 'X' )"
		}
		rows, err := saprfc.ReadTable(ctx, c, "TFDIR", where, []string{"FUNCNAME", "PNAME"}, intParam(params, "top", 100))
		if err != nil {
			return nil, true, err
		}
		return rfcResult(rows)
	case "read_table", "read-table", "table":
		if name == "" {
			return nil, true, fmt.Errorf("read_table needs a table name in target")
		}
		var fields []string
		if raw, ok := params["fields"].([]any); ok {
			for _, f := range raw {
				fields = append(fields, strings.ToUpper(fmt.Sprint(f)))
			}
		}
		rows, err := saprfc.ReadTable(ctx, c, strings.ToUpper(name), getStringParam(params, "where"), fields, intParam(params, "top", 0))
		if err != nil {
			return nil, true, err
		}
		return rfcResult(rows)
	case "run":
		if name == "" {
			return nil, true, fmt.Errorf("run needs a report in target")
		}
		sel, err := reportParams(params["params"])
		if err != nil {
			return nil, true, err
		}
		wait := time.Duration(intParam(params, "wait", 60)) * time.Second
		if wait > maxReportWait {
			wait = maxReportWait
		}
		run, err := saprfc.RunReportWith(ctx, c, saprfc.ReportRequest{
			Report: name, JobName: getStringParam(params, "job_name"),
			Variant: getStringParam(params, "variant"), Params: sel, Wait: wait,
		})
		if err != nil {
			return nil, true, err
		}
		readJobOutput(ctx, c, run, params)
		return rfcResult(run)
	case "job":
		count := strings.TrimSpace(getStringParam(params, "job_count"))
		if name == "" || count == "" {
			return nil, true, fmt.Errorf("job needs the job name in target and job_count")
		}
		status, text, err := saprfc.JobStatus(ctx, c, strings.ToUpper(name), count)
		if err != nil {
			return nil, true, err
		}
		if status == "" {
			return nil, true, fmt.Errorf("no job %s / %s", strings.ToUpper(name), count)
		}
		run := &saprfc.JobRun{JobName: strings.ToUpper(name), JobCount: count, Status: status, StatusFor: text}
		readJobOutput(ctx, c, run, params)
		return rfcResult(run)
	}
	return nil, true, fmt.Errorf("unknown rfc op %q (info, ping, probe, describe, call, search, read_table, run, job)", op)
}

// rfcLogonParams are the call parameters that would name an RFC logon account,
// or half of one. The account and its secret are one credential, configured
// with the server; a call that names another account would have the configured
// secret presented under a name of the caller's choosing.
var rfcLogonParams = []string{"user", "password", "client"}

// refuseRFCLogonParams refuses a call that names the logon account.
func refuseRFCLogonParams(params map[string]any) error {
	for _, k := range rfcLogonParams {
		if v, ok := params[k]; ok && strings.TrimSpace(fmt.Sprint(v)) != "" {
			return fmt.Errorf("rfc: params.%s is not accepted: the RFC logon is this server's own configured account (rfc_user/rfc_password of its .vsp.json system, else its own logon); nothing was sent", k)
		}
	}
	return nil
}

// rfcLogonCooldown is how long a failed logon to a destination is remembered.
// Calls in that window get the same error without a new logon attempt, so a
// burst of tool calls cannot turn into a burst of failed logons against the
// account (and lock it).
var rfcLogonCooldown = 30 * time.Second

type rfcLogonFailure struct {
	at  time.Time
	err error
}

// rfcClientFor returns a client for this call and a release function. Every
// call shares one connection for the life of the server — an RFC logon per
// tool call is slow, needless, and a logon attempt the account pays for when
// it fails. A per-call host/sysnr/port may only name the server's own gateway
// again (checkRFCOverride), so it is checked and then served by the same
// shared connection.
func (s *Server) rfcClientFor(ctx context.Context, params map[string]any) (*openrfc.Client, func(), error) {
	if err := refuseRFCLogonParams(params); err != nil {
		return nil, nil, err
	}
	dest, err := s.rfcDestination(params)
	if err != nil {
		return nil, nil, err
	}
	key := fmt.Sprintf("%s:%d/%s/%s", strings.ToLower(dest.Host), dest.Port, dest.Client, strings.ToUpper(dest.User))

	s.rfcMu.Lock()
	defer s.rfcMu.Unlock()
	if s.rfcShared == nil {
		if f, ok := s.rfcLogonFailed[key]; ok {
			if since := time.Since(f.at); since < rfcLogonCooldown {
				return nil, nil, fmt.Errorf("%w (an RFC logon to this destination failed %s ago; not retried before %s have passed)",
					f.err, since.Round(time.Second), rfcLogonCooldown)
			}
		}
		c, err := s.dialRFCDest(ctx, dest)
		if err != nil {
			if s.rfcLogonFailed == nil {
				s.rfcLogonFailed = map[string]rfcLogonFailure{}
			}
			s.rfcLogonFailed[key] = rfcLogonFailure{at: time.Now(), err: err}
			return nil, nil, err
		}
		delete(s.rfcLogonFailed, key)
		s.rfcShared = c
		s.startRFCKeepAlive()
	}
	s.rfcLastUsed = time.Now()
	return s.rfcShared, func() {}, nil
}

// rfcKeepAliveInterval is how often an idle shared connection is pinged. SAP
// gateways and work processes drop conversations that go quiet, and an MCP
// session can sit idle for a long time between a user's questions. One minute is
// deliberately conservative: an RFC_PING is a few hundred bytes, far cheaper than
// the logon a dropped connection would cost.
const rfcKeepAliveInterval = time.Minute

// startRFCKeepAlive pings the shared connection while it is idle, so the next
// tool call does not pay for a fresh logon (or fail outright). It exits once the
// shared client is gone. Must be called with rfcMu held.
func (s *Server) startRFCKeepAlive() {
	go func() {
		ticker := time.NewTicker(rfcKeepAliveInterval)
		defer ticker.Stop()
		for range ticker.C {
			s.rfcMu.Lock()
			c := s.rfcShared
			idle := time.Since(s.rfcLastUsed)
			s.rfcMu.Unlock()
			if c == nil {
				return // the client was dropped; nothing to keep alive
			}
			if idle < rfcKeepAliveInterval {
				continue // a real call kept it warm
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			_, err := c.Call(ctx, "RFC_PING", nil)
			cancel()
			if err != nil {
				// The connection is gone: forget it so the next call redials.
				s.dropSharedRFC(context.Background())
				return
			}
		}
	}()
}

// dropDeadSharedRFC drops the shared client when err says its connection is
// gone, so the next call logs on again instead of failing on it.
func (s *Server) dropDeadSharedRFC(ctx context.Context, err error) {
	if err != nil && (errors.Is(err, openrfc.ErrTransport) || errors.Is(err, openrfc.ErrClosed)) {
		s.dropSharedRFC(ctx)
	}
}

// dropSharedRFC forgets a shared client whose connection died, so the next call
// logs on again instead of failing forever.
func (s *Server) dropSharedRFC(ctx context.Context) {
	s.rfcMu.Lock()
	defer s.rfcMu.Unlock()
	if s.rfcShared != nil {
		_ = s.rfcShared.Close(ctx)
		s.rfcShared = nil
	}
}

// dialRFC logs on to this server's own destination on a connection of its
// own, for a caller that needs a conversation nobody else uses (the debugger).
// Tool calls share one connection through rfcClientFor instead.
func (s *Server) dialRFC(ctx context.Context, params map[string]any) (*openrfc.Client, error) {
	if err := refuseRFCLogonParams(params); err != nil {
		return nil, err
	}
	dest, err := s.rfcDestination(params)
	if err != nil {
		return nil, err
	}
	return s.dialRFCDest(ctx, dest)
}

// dialRFCDest logs on to a resolved destination.
func (s *Server) dialRFCDest(ctx context.Context, dest saprfc.Params) (*openrfc.Client, error) {
	c, err := saprfc.Open(ctx, dest)
	if err != nil {
		return nil, fmt.Errorf("RFC logon to %s:%d failed: %w", dest.Host, dest.Port, err)
	}
	return c, nil
}

// rfcDestination resolves where an RFC call goes: this server's system, the RFC
// settings of its .vsp.json entry, and any per-call override.
func (s *Server) rfcDestination(params map[string]any) (saprfc.Params, error) {
	// The RFC logon defaults to this server's own logon. SAP_USER/SAP_PASSWORD
	// are consulted only for a server without one (cookie or SSO logon), and
	// only when SAP_URL and SAP_CLIENT name this very system: a .env in the
	// working directory usually holds one system's, and every server loads
	// it, so a server connected to another system would otherwise log on over
	// RFC as that system's user.
	in := saprfc.Input{
		URL:      s.config.BaseURL,
		User:     s.config.Username,
		Password: s.config.Password,
		Client:   s.config.Client,
		Language: s.config.Language,

		TransportCmd: len(s.config.TransportCmd) > 0,

		AllowPlaintext: s.config.RFCAllowPlaintext,
	}
	if in.User == "" && sameSystem(os.Getenv("SAP_URL"), os.Getenv("SAP_CLIENT"), s.config.BaseURL, s.config.Client) {
		in.User, in.Password = os.Getenv("SAP_USER"), os.Getenv("SAP_PASSWORD")
	}
	// Per-system RFC settings of this server's own .vsp.json system. Taking the
	// default system's instead sent every other server to the default system's
	// gateway, with the default system's RFC credentials.
	// A systems file that cannot be read is not "no systems file": the
	// destination would be derived without the file's settings for this
	// system. Refuse.
	cfg, path, lerr := config.LoadSystems()
	if lerr != nil {
		return saprfc.Params{}, fmt.Errorf("%s cannot be read, so this server's RFC settings cannot be confirmed: %w", path, lerr)
	}
	if cfg != nil {
		name, sys, ok, oerr := s.ownSystem(cfg)
		if oerr != nil {
			return saprfc.Params{}, oerr
		}
		if ok {
			// A systems file outside the home directory (a .vsp.json in the
			// working directory, say) belongs to the project, not to the
			// user: its gateway gets no credential the file does not carry
			// itself, neither the server's own logon nor a password from the
			// environment.
			trusted := config.IsHomeConfigPath(cfg.Source())
			gateway := sys.RFCHost != "" || sys.RFCSysnr != "" || sys.RFCPort != 0
			if !trusted && gateway && (sys.RFCUser == "" || sys.RFCPassword == "") {
				return saprfc.Params{}, fmt.Errorf("system %q in %s names an RFC gateway but not the rfc_user/rfc_password for it, and is not the user's own systems file (%v): a systems file outside the home directory gets no credential it does not carry itself; move the entry to ~/.vsp.json (writable by its owner only), or give it its own rfc_user/rfc_password", name, cfg.Source(), config.HomeConfigProblem(cfg.Source()))
			}
			in.RFCHost, in.RFCSysnr, in.RFCPort = sys.RFCHost, sys.RFCSysnr, sys.RFCPort
			// The system's own acknowledgement of an unencrypted channel,
			// and nothing else: the environment does not speak for an entry.
			in.AllowPlaintext = sys.RFCAllowPlaintext
			// The entry as written, not GetSystem's view of it, which fills an
			// empty rfc_user/rfc_password from SAP_USER/SAP_PASSWORD.
			in.RFCUser, in.RFCPassword = sys.RFCUser, sys.RFCPassword
			if in.RFCPassword == "" && trusted {
				in.RFCPassword = os.Getenv(fmt.Sprintf("VSP_%s_RFC_PASSWORD", strings.ToUpper(name)))
			}
		}
	}
	in.HostFlag = getStringParam(params, "host")
	in.SysnrFlag = getStringParam(params, "sysnr")
	in.PortFlag = intParam(params, "port", 0)
	// The server's identity pin goes with the RFC logon: a configured RFC
	// user that contradicts it is refused before dialling, and the system behind the
	// gateway is checked after logon (saprfc.OpenWithTimeout).
	if s.adtClient != nil {
		if pin, _, _ := s.adtClient.IdentityStatus(); pin != nil {
			in.Expect = pin
		}
	}

	// The credentials above belong to this server's own gateway. A per-call
	// host or sysnr that points anywhere else would carry them there, to a
	// destination the caller chose, so such a call is refused before any
	// connection rather than sent the configured password.
	if err := checkRFCOverride(in); err != nil {
		return saprfc.Params{}, err
	}

	return saprfc.Resolve(in)
}

// checkRFCOverride refuses a per-call host, sysnr or port that makes the
// destination differ from the one resolved from this server's own settings.
// Each of them can point the configured credentials somewhere else: another
// host, another instance on the same host, or another service on a port of
// the caller's choosing. Naming the server's own destination explicitly is
// allowed.
func checkRFCOverride(in saprfc.Input) error {
	if in.HostFlag == "" && in.SysnrFlag == "" && in.PortFlag == 0 {
		return nil
	}
	host, sysnr := in.RFCHost, in.RFCSysnr
	if host == "" || sysnr == "" {
		uHost, uSysnr := saprfc.SysnrFromURL(in.URL)
		if host == "" {
			host = uHost
		}
		if sysnr == "" {
			sysnr = uSysnr
		}
	}
	// The destination as saprfc.Resolve builds it: port from the flag, else
	// rfc_port, else the instance's gateway 3300 + sysnr.
	dest := func(h, nr string, flagPort int) (string, string, int) {
		nr = strings.TrimSpace(nr)
		if nr == "" {
			nr = "00"
		}
		if n, err := strconv.Atoi(nr); err == nil {
			nr = fmt.Sprintf("%02d", n)
		}
		port := flagPort
		if port == 0 {
			port = in.RFCPort
		}
		if port == 0 {
			if n, err := strconv.Atoi(nr); err == nil {
				port = 3300 + n
			}
		}
		return strings.ToLower(strings.TrimSpace(h)), nr, port
	}
	ownHost, ownSysnr, ownPort := dest(host, sysnr, 0)
	wantHost, wantSysnr, wantPort := dest(firstNonEmptyStr(in.HostFlag, host), firstNonEmptyStr(in.SysnrFlag, sysnr), in.PortFlag)
	if wantHost == ownHost && wantSysnr == ownSysnr && wantPort == ownPort {
		return nil
	}
	return fmt.Errorf("rfc destination override %s/%s port %d is blocked: it differs from this server's own gateway %s/%s port %d, "+
		"and the configured RFC credentials are not sent to another destination "+
		"(configure that system in .vsp.json and use a server connected to it)",
		wantHost, wantSysnr, wantPort, ownHost, ownSysnr, ownPort)
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// ownSystem is this server's entry in .vsp.json, as written: the one named by
// -s / SAP_SYSTEM, otherwise the one entry whose URL and client are this
// server's. None when there is more than one -- borrowing another system's
// settings is worse than having none. With no match, a default entry without
// a URL still applies, as every default did before: an entry that only names
// a gateway has nothing to match on.
//
// A named entry is used only when it has no URL, or its URL and client are
// this server's. A name that points at another system than SAP_URL/SAP_CLIENT
// is an error, not a choice between the two: its gateway and RFC credentials
// would otherwise be used for, or carry this server's logon to, the wrong one.
func (s *Server) ownSystem(cfg *config.SystemsConfig) (string, config.SystemConfig, bool, error) {
	if s.config.SystemName != "" {
		sys, ok := cfg.Systems[s.config.SystemName]
		if !ok {
			return "", config.SystemConfig{}, false, nil
		}
		if err := NamedSystemMismatch(s.config.SystemName, sys, s.config.BaseURL, s.config.Client); err != nil {
			return "", config.SystemConfig{}, false, err
		}
		return s.config.SystemName, sys, true, nil
	}
	found, matches := "", 0
	for name, sys := range cfg.Systems {
		if sys.URL == "" || !sameSystem(sys.URL, sys.Client, s.config.BaseURL, s.config.Client) {
			continue
		}
		found, matches = name, matches+1
	}
	switch {
	case matches == 1:
		return found, cfg.Systems[found], true, nil
	case matches == 0 && cfg.Default != "":
		if sys, ok := cfg.Systems[cfg.Default]; ok && sys.URL == "" {
			return cfg.Default, sys, true, nil
		}
	}
	return "", config.SystemConfig{}, false, nil
}

// NamedSystemMismatch reports a .vsp.json entry, named by -s / SAP_SYSTEM,
// whose URL or client is not the system the server is connected to. An entry
// without a URL (one that only names a gateway) matches any server.
func NamedSystemMismatch(name string, sys config.SystemConfig, baseURL, client string) error {
	if sys.URL == "" || sameSystem(sys.URL, sys.Client, baseURL, client) {
		return nil
	}
	orDefault := func(c string) string {
		if c = strings.TrimSpace(c); c == "" {
			return defaultSAPClient
		}
		return c
	}
	return fmt.Errorf("system %q in .vsp.json is %s client %s, but this server is connected to %s client %s: "+
		"its RFC settings are not used for another system (make -s/SAP_SYSTEM and SAP_URL/SAP_CLIENT name the same system)",
		name, sys.URL, orDefault(sys.Client), baseURL, orDefault(client))
}

// defaultSAPClient is the client a logon without one goes to.
const defaultSAPClient = "001"

// sameSystem says whether two URL/client pairs name one system. An omitted
// client is the default client, not any client: an entry without one must
// not lend its gateway or credentials to a server on another client.
func sameSystem(urlA, clientA, urlB, clientB string) bool {
	norm := func(u string) string { return strings.ToLower(strings.TrimRight(strings.TrimSpace(u), "/")) }
	client := func(c string) string {
		if c = strings.TrimSpace(c); c == "" {
			return defaultSAPClient
		}
		return c
	}
	return urlA != "" && norm(urlA) == norm(urlB) && client(clientA) == client(clientB)
}

func rfcResult(v any) (*mcp.CallToolResult, bool, error) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, true, err
	}
	return mcp.NewToolResultText(string(b)), true, nil
}

func intParam(params map[string]any, key string, def int) int {
	if v, ok := getFloatParam(params, key); ok {
		return int(v)
	}
	return def
}

// maxReportWait caps how long a run waits for its job. A report that runs
// longer is left running; op "job" picks up its outcome later.
const maxReportWait = 5 * time.Minute

// readJobOutput adds what a job left behind to run: its log, and once it has
// finished, its spool list. Neither is worth failing the call over -- the job
// ran either way -- so a read that fails is reported in the result instead.
func readJobOutput(ctx context.Context, c *openrfc.Client, run *saprfc.JobRun, params map[string]any) {
	ended := run.Status == "F" || run.Status == "A"
	if want, ok := getBoolParam(params, "spool"); (!ok || want) && run.Status == "F" {
		if spool, err := saprfc.ReadSpool(ctx, c, run.JobName, run.JobCount); err != nil {
			run.Spool = "spool unavailable: " + err.Error()
		} else {
			run.Spool, run.SpoolTruncated = truncateAtLine(spool, intParam(params, "spool_max_bytes", defaultSpoolMaxBytes))
		}
	}
	if want, ok := getBoolParam(params, "joblog"); (!ok || want) && ended {
		if log, err := saprfc.ReadJobLog(ctx, c, run.JobName, run.JobCount); err == nil {
			run.JobLog = log
		} else {
			run.JobLog = []saprfc.JobLogEntry{{Type: "E", Text: "job log unavailable: " + err.Error()}}
		}
	}
}

// reportParams reads a report's selection values. Either an object -- a scalar
// value is a parameter, a list of scalars a select-option of single values --
// or a list of rows as RSPARAMS spells them (name, kind, sign, option, low,
// high).
func reportParams(v any) ([]saprfc.ReportParam, error) {
	var out []saprfc.ReportParam
	switch sel := v.(type) {
	case nil:
		return nil, nil
	case map[string]any:
		names := make([]string, 0, len(sel))
		for k := range sel {
			names = append(names, k)
		}
		sort.Strings(names)
		for _, name := range names {
			switch val := sel[name].(type) {
			case []any:
				for _, one := range val {
					out = append(out, saprfc.ReportParam{Name: name, Kind: "S", Low: scalar(one)})
				}
			case map[string]any:
				return nil, fmt.Errorf("selection %s: use the list form for ranges, e.g. [{\"name\": %q, \"kind\": \"S\", \"option\": \"BT\", \"low\": …, \"high\": …}]", name, name)
			default:
				out = append(out, saprfc.ReportParam{Name: name, Kind: "P", Low: scalar(val)})
			}
		}
	case []any:
		for i, raw := range sel {
			row, ok := raw.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("selection row %d is not an object", i+1)
			}
			get := func(k string) string {
				for key, val := range row {
					if strings.EqualFold(key, k) {
						return scalar(val)
					}
				}
				return ""
			}
			p := saprfc.ReportParam{Name: get("name"), Kind: get("kind"), Sign: get("sign"),
				Option: get("option"), Low: get("low"), High: get("high")}
			if p.Name == "" {
				p.Name = get("selname")
			}
			if p.Name == "" {
				return nil, fmt.Errorf("selection row %d has no name", i+1)
			}
			if p.Kind == "" && (p.High != "" || p.Option != "" || p.Sign != "") {
				p.Kind = "S"
			}
			out = append(out, p)
		}
	default:
		return nil, fmt.Errorf("params: an object of selection values or a list of RSPARAMS rows")
	}
	return out, nil
}

// scalar renders a JSON value as the text a selection screen takes. JSON
// numbers arrive as float64; an integer is written without a fraction.
func scalar(v any) string {
	switch n := v.(type) {
	case nil:
		return ""
	case float64:
		if n == float64(int64(n)) {
			return strconv.FormatInt(int64(n), 10)
		}
		return strconv.FormatFloat(n, 'f', -1, 64)
	case bool:
		if n {
			return "X"
		}
		return ""
	}
	return fmt.Sprint(v)
}

// rfcNameKey is the named parameter that may carry an op's object name when
// the target leaves it out. Only the one the op takes: a job_name given to
// "run" is not the report to run.
func rfcNameKey(op string) string {
	switch op {
	case "run":
		return "report"
	case "job":
		return "job_name"
	case "read_table", "read-table", "table":
		return "table"
	case "search":
		return "pattern"
	case "describe", "call":
		return "function"
	}
	return ""
}

// defaultSpoolMaxBytes caps the spool list a run returns: a report without
// limits can print far more than one MCP message should carry.
const defaultSpoolMaxBytes = 256 * 1024

// truncateAtLine cuts s to at most max bytes at a line end, and says whether
// it cut. A max of zero or less keeps everything.
func truncateAtLine(s string, max int) (string, bool) {
	if max <= 0 || len(s) <= max {
		return s, false
	}
	cut := s[:max]
	if i := strings.LastIndexByte(cut, '\n'); i > 0 {
		cut = cut[:i+1]
	}
	return cut, true
}

// WarnRFCChannel states at start-up how this server's classic RFC channel is
// protected, on w (stderr: stdout is the MCP stdio channel). An acknowledged
// unencrypted channel is always named; a refused one only when verbose. No
// connection is opened: the channel is dialled on the first call that needs it.
func (s *Server) WarnRFCChannel(w io.Writer) {
	dest, err := s.rfcDestination(map[string]any{})
	switch {
	case err != nil:
		if s.config.Verbose {
			fmt.Fprintf(w, "[VERBOSE] RFC: no classic RFC destination (%v)\n", err)
		}
	case dest.AllowPlaintext:
		fmt.Fprintf(w, "[WARNING] RFC: classic RFC to %s:%d is UNENCRYPTED (plain TCP, no SNC; the password is only reversibly encoded) and allowed by rfc_allow_plaintext; ADT goes over %s\n",
			dest.Host, dest.Port, adtScheme(s.config.BaseURL))
	case s.config.Verbose:
		fmt.Fprintf(w, "[VERBOSE] RFC: classic RFC to %s:%d is refused (unencrypted; set rfc_allow_plaintext on the system to allow it)\n", dest.Host, dest.Port)
	}
}

func adtScheme(base string) string {
	if strings.HasPrefix(strings.ToLower(base), "https://") {
		return "HTTPS"
	}
	return "unencrypted HTTP"
}
