package vsp

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"github.com/oisee/open-rfc-go/rfc"

	"github.com/oisee/vibing-steampunk/pkg/adt"
	"github.com/oisee/vibing-steampunk/pkg/saprfc"
)

//go:embed debug_ui.html
var debugUIAssets embed.FS

// A local face for the debugger.
//
// It rides on the same pinned RFC conversation `vsp rfc debug` uses, and that
// is not an implementation detail: a breakpoint registered by one process does
// not survive it, and a listener registered through the Z facade never receives
// a debuggee whose breakpoint was registered through ADT. Both were learned the
// hard way. One session sets the breakpoint, listens, attaches and steps, which
// is the only arrangement that actually stops.
//
// Phase 1 of #2 built the session layer; this is the "show me" for #184, where
// the open question is whether vsp should ship a UI at all or stop at a DAP
// shim and let editors be the front end.
var debugUICmd = &cobra.Command{
	Use:   "ui [OBJECT]",
	Short: "Serve a local debugger UI on localhost",
	Args:  cobra.MaximumNArgs(1),
	Long: `Serve a local web UI for the ABAP debugger.

Name an object and the page opens ready to debug it — a report, or a function
module, which is resolved to its function group's include for you.

  vsp -s a4h debug ui                     # http://127.0.0.1:7799
  vsp -s a4h debug ui RFC_SYSTEM_INFO     # opens on that function module
  vsp -s a4h debug ui ZVSP_DEBUG_PLAY --http-port 8080

Set the line, press Set breakpoint, then Run — for a function module the page
calls it over a second RFC connection, so the breakpoint fires in a session it
started itself. Standard SAP code needs "system code" switched on; SAP accepts
a breakpoint there and silently never stops without it.

The UI prints a URL with a fresh token (http://127.0.0.1:PORT/#token=...);
open that exact URL. Its API answers only the page's own origin with that
token, so other pages in the same browser cannot drive the session. The
system's safety settings apply to every button: on a read-only system
breakpoints, system code, stepping and Run are refused, and with
allowed_packages a breakpoint or Run outside them is refused.`,
	RunE: runDebugUI,
}

var (
	debugUIPort    int
	debugUIUser    string
	debugUITimeout int
)

func init() {
	// Not "port": rfcDestinationFor reads a --port flag as the RFC gateway port
	// (rfc.go:468, declared on rfcCmd as a persistent flag). Naming the HTTP
	// port that way made this command dial the SAP gateway on 7799 and hang
	// before it ever printed a line.
	debugUICmd.Flags().IntVar(&debugUIPort, "http-port", 7799, "Port to bind the UI on localhost")
	debugUICmd.Flags().StringVar(&debugUIUser, "user", "", "Whose debuggees to listen for (default: the logon user)")
	debugUICmd.Flags().IntVar(&debugUITimeout, "timeout", 600, "Seconds a single RFC call may take; must exceed the listen timeout")
	debugCmd.AddCommand(debugUICmd)
}

// debugUIServer owns the one pinned debug session. A pinned RFC conversation is
// single-threaded, so every handler takes the same lock — the page can fire
// concurrent fetches and the session must not see two calls at once.
type debugUIServer struct {
	mu     sync.Mutex
	dbg    *saprfc.Debugger
	dest   saprfc.Params
	user   string
	target string
	line   int
	sysDbg bool
	// safety is the system's declared safety (read_only / SAP_READ_ONLY,
	// allowed_packages, ...). Every endpoint is checked against it: reading
	// state, source and listening are reads; breakpoints, system debugging,
	// stepping and Run change or execute something and are workflow
	// operations, refused on a read-only system.
	safety adt.SafetyConfig
	// packageOf resolves the package of a breakpoint or Run target, for the
	// package allowlist. With an allowlist and no answer, the action is
	// refused.
	packageOf func(ctx context.Context, object string) (string, error)

	attached bool
	debuggee *saprfc.ADTDebuggee
}

type uiState struct {
	Target    string              `json:"target"`
	Line      int                 `json:"line"`
	SystemDbg bool                `json:"systemDebugging"`
	Attached  bool                `json:"attached"`
	Where     string              `json:"where,omitempty"`
	Stack     *adt.DebugStackInfo `json:"stack,omitempty"`
	Variables []adt.DebugVariable `json:"variables,omitempty"`
	Note      string              `json:"note,omitempty"`
}

func runDebugUI(cmd *cobra.Command, args []string) error {
	target := ""
	if len(args) == 1 {
		target = strings.ToUpper(strings.TrimSpace(args[0]))
	}

	params, err := resolveSystemParams(cmd)
	if err != nil {
		return err
	}
	if err := cliDebugGate(params, "DebugUI"); err != nil {
		return err
	}
	safety, _ := cliSafetyConfig(params)
	if cliReadOnly(params) {
		safety.ReadOnly = true
	}

	return withRFCDestTimeout(cmd, time.Duration(debugUITimeout)*time.Second, func(ctx context.Context, c *rfc.Client, dest saprfc.Params) error {
		user := debugUIUser
		if user == "" {
			user = dest.User
		}
		dbg, err := saprfc.NewDebugger(ctx, c, user)
		if err != nil {
			return err
		}
		defer func() { _ = dbg.Close(ctx) }()

		srv := &debugUIServer{dbg: dbg, dest: dest, user: user, target: target, line: 1, safety: safety}
		srv.packageOf = func(ctx context.Context, object string) (string, error) {
			return rfcObjectPackage(ctx, dest, object)
		}

		addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(debugUIPort))
		lc := &net.ListenConfig{}
		ln, err := lc.Listen(ctx, "tcp", addr)
		if err != nil {
			return fmt.Errorf("binding %s: %w", addr, err)
		}
		port := debugUIPort
		if tcp, ok := ln.Addr().(*net.TCPAddr); ok {
			port = tcp.Port // the real one when --http-port 0 asked for any
		}
		guard, err := newDebugUIGuard(port)
		if err != nil {
			ln.Close()
			return err
		}
		// The token reaches the operator through this terminal only. The
		// page takes it from the URL fragment, which the browser never sends
		// to a server, and sends it back in a header on every API call.
		fmt.Fprintf(os.Stderr, "debugger UI running on http://127.0.0.1:%d/#token=%s (user %s)\n", port, guard.token, user)
		fmt.Fprintf(os.Stderr, "open that exact URL; the token changes on every start. Ctrl-C stops the UI.\n")
		if target != "" {
			fmt.Fprintf(os.Stderr, "target: %s\n", target)
		}
		httpSrv := &http.Server{Handler: newDebugUIHandler(srv, guard), ReadHeaderTimeout: 10 * time.Second}
		go func() {
			<-ctx.Done()
			_ = httpSrv.Close()
		}()
		return httpSrv.Serve(ln)
	})
}

// debugUIGuard is what stands between the loopback port and the debug
// session: a loopback port is reachable from every page the operator's
// browser loads, so binding to 127.0.0.1 is not access control.
//
//   - Host must name the bound loopback address or localhost with the bound
//     port, so a name an attacker rebinds to 127.0.0.1 is not same-origin.
//   - Every /api/ call must be a POST carrying the per-start token in
//     X-VSP-Token and an Origin equal to the UI's own. A custom header
//     cannot be sent cross-origin without a preflight, which the UI never
//     answers; a missing Origin is refused too.
//   - Parameters are read from the request body only, never the query, so
//     a link or an image cannot carry them.
type debugUIGuard struct {
	token   string
	hosts   map[string]bool
	origins map[string]bool
}

const debugUITokenHeader = "X-VSP-Token"

func newDebugUIGuard(port int) (*debugUIGuard, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return nil, fmt.Errorf("generating the UI token: %w", err)
	}
	g := &debugUIGuard{token: hex.EncodeToString(raw), hosts: map[string]bool{}, origins: map[string]bool{}}
	for _, h := range []string{"127.0.0.1", "localhost"} {
		hp := net.JoinHostPort(h, strconv.Itoa(port))
		g.hosts[hp] = true
		g.origins["http://"+hp] = true
	}
	return g, nil
}

func (g *debugUIGuard) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !g.hosts[strings.ToLower(r.Host)] {
			http.Error(w, "unexpected Host", http.StatusMisdirectedRequest)
			return
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		if !strings.HasPrefix(r.URL.Path, "/api/") {
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			next.ServeHTTP(w, r)
			return
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" {
			http.Error(w, "cross-site request refused", http.StatusForbidden)
			return
		}
		if !g.origins[strings.ToLower(r.Header.Get("Origin"))] {
			http.Error(w, "missing or foreign Origin", http.StatusForbidden)
			return
		}
		if subtle.ConstantTimeCompare([]byte(r.Header.Get(debugUITokenHeader)), []byte(g.token)) != 1 {
			http.Error(w, "missing or wrong token: open the URL vsp debug ui printed", http.StatusUnauthorized)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "unreadable form body", http.StatusBadRequest)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// newDebugUIHandler is the UI's whole HTTP surface, behind the guard.
func newDebugUIHandler(srv *debugUIServer, guard *debugUIGuard) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", srv.handleIndex)
	mux.HandleFunc("/api/state", srv.handleState)
	mux.HandleFunc("/api/bp", srv.handleBreakpoint)
	mux.HandleFunc("/api/sys", srv.handleSystemDebugging)
	mux.HandleFunc("/api/listen", srv.handleListen)
	mux.HandleFunc("/api/run", srv.handleRun)
	mux.HandleFunc("/api/step", srv.handleStep)
	mux.HandleFunc("/api/source", srv.handleSource)
	mux.HandleFunc("/api/detach", srv.handleDetach)
	return guard.wrap(mux)
}

// form reads a parameter from the request body only. The query string is
// ignored, so a navigation or an <img> cannot carry an action's arguments.
func form(r *http.Request, name string) string {
	if r.PostForm == nil {
		_ = r.ParseForm()
	}
	return r.PostForm.Get(name)
}

// debugUIObjectName is what a breakpoint or Run target may look like.
var debugUIObjectName = regexp.MustCompile(`^[A-Z0-9_/=]{1,120}$`)

// gate applies the system's safety to one endpoint, and the package
// allowlist to its target object when it names one.
func (s *debugUIServer) gate(ctx context.Context, op adt.OperationType, name, object string) error {
	if err := s.safety.CheckOperation(op, name); err != nil {
		return err
	}
	if object == "" || len(s.safety.AllowedPackages) == 0 {
		return nil
	}
	if s.packageOf == nil {
		return fmt.Errorf("operation '%s' refused: the package allowlist is set and the package of %s cannot be resolved", name, object)
	}
	pkg, err := s.packageOf(ctx, object)
	if err != nil {
		return fmt.Errorf("operation '%s' refused: the package allowlist is set and the package of %s is unknown: %v", name, object, err)
	}
	return s.safety.CheckPackage(pkg)
}

// rfcObjectPackage looks up the package of a program, function module or
// class include on a connection of its own (the debug session's is pinned).
// The connection goes through the identity pin like every other.
func rfcObjectPackage(ctx context.Context, dest saprfc.Params, object string) (string, error) {
	object = strings.ToUpper(strings.TrimSpace(object))
	if !debugUIObjectName.MatchString(object) {
		return "", fmt.Errorf("not an object name: %q", object)
	}
	c, err := saprfc.OpenWithTimeout(ctx, dest, 60*time.Second)
	if err != nil {
		return "", err
	}
	defer c.Close(ctx)
	tadir := func(kind, name string) (string, bool) {
		rows, err := saprfc.ReadTable(ctx, c, "TADIR", fmt.Sprintf("PGMID = 'R3TR' AND OBJECT = '%s' AND OBJ_NAME = '%s'", kind, name), []string{"DEVCLASS"}, 1)
		if err != nil || len(rows) == 0 {
			return "", false
		}
		return strings.TrimSpace(rows[0]["DEVCLASS"]), true
	}
	if rows, err := saprfc.ReadTable(ctx, c, "TFDIR", fmt.Sprintf("FUNCNAME = '%s'", object), []string{"PNAME"}, 1); err == nil && len(rows) == 1 {
		if group, ok := functionGroupOfMainProgram(strings.TrimSpace(rows[0]["PNAME"])); ok {
			if pkg, ok := tadir("FUGR", group); ok {
				return pkg, nil
			}
		}
	}
	if pkg, ok := tadir("PROG", object); ok {
		return pkg, nil
	}
	if group, ok := functionGroupOfMainProgram(object); ok {
		if pkg, ok := tadir("FUGR", group); ok {
			return pkg, nil
		}
	}
	if i := strings.Index(object, "="); i > 0 {
		if pkg, ok := tadir("CLAS", object[:i]); ok {
			return pkg, nil
		}
	}
	return "", fmt.Errorf("%s not found in TADIR", object)
}

// functionGroupOfMainProgram maps SAPLZGRP to ZGRP and /NS/SAPLGRP to /NS/GRP.
func functionGroupOfMainProgram(pname string) (string, bool) {
	ns := ""
	rest := pname
	if strings.HasPrefix(pname, "/") {
		if j := strings.Index(pname[1:], "/"); j >= 0 {
			ns, rest = pname[:j+2], pname[j+2:]
		}
	}
	if !strings.HasPrefix(rest, "SAPL") || len(rest) == 4 {
		return "", false
	}
	return ns + rest[4:], true
}

func (s *debugUIServer) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	page, err := debugUIAssets.ReadFile("debug_ui.html")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(page)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// snapshot builds the whole picture. Callers hold the lock.
func (s *debugUIServer) snapshot(ctx context.Context, note string) *uiState {
	st := &uiState{Target: s.target, Line: s.line, SystemDbg: s.sysDbg, Attached: s.attached, Note: note}
	if s.debuggee != nil {
		st.Where = fmt.Sprintf("%s/%s:%d", s.debuggee.Program, s.debuggee.Include, s.debuggee.Line)
	}
	if !s.attached {
		if st.Note == "" {
			st.Note = "not attached — set a breakpoint, press Run, then Listen"
		}
		return st
	}

	if res, err := s.dbg.ADTStack(ctx); err == nil {
		if info, perr := adt.ParseStackXML(res.Body); perr == nil {
			st.Stack = info
		}
	}
	if vars, err := s.dbg.Locals(ctx); err == nil {
		st.Variables = vars
	}
	return st
}

func (s *debugUIServer) handleState(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.gate(r.Context(), adt.OpRead, "DebugUIState", ""); err != nil {
		writeJSON(w, &uiState{Target: s.target, Line: s.line, Note: err.Error()})
		return
	}
	writeJSON(w, s.snapshot(r.Context(), ""))
}

func (s *debugUIServer) handleSystemDebugging(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// System debugging widens what a breakpoint stops in to SAP's own code:
	// a change to the session, refused where changes are.
	if err := s.gate(r.Context(), adt.OpWorkflow, "DebugUISystemDebugging", ""); err != nil {
		writeJSON(w, s.snapshot(r.Context(), err.Error()))
		return
	}
	s.sysDbg = form(r, "on") == "true"
	s.dbg.SystemDebugging(s.sysDbg)
	note := "breakpoints in SAP standard code: off"
	if s.sysDbg {
		note = "breakpoints in SAP standard code: on"
	}
	writeJSON(w, s.snapshot(r.Context(), note))
}

func (s *debugUIServer) handleBreakpoint(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()

	target, line, ok := s.targetFrom(w, r)
	if !ok {
		return
	}
	// Checked before the fields change: a refused request leaves no trace.
	if err := s.gate(r.Context(), adt.OpWorkflow, "DebugUIBreakpoint", target); err != nil {
		writeJSON(w, s.snapshot(r.Context(), err.Error()))
		return
	}
	s.target, s.line = target, line

	bps, err := s.dbg.ADTAddBreakpoint(r.Context(), s.target, s.line, "")
	if err != nil {
		writeJSON(w, s.snapshot(r.Context(), fmt.Sprintf("breakpoint refused: %v", err)))
		return
	}
	// SAP accepts the request and reports per-breakpoint refusals separately;
	// a caller that only checks err believes it set something it did not.
	for _, rej := range s.dbg.Rejected() {
		writeJSON(w, s.snapshot(r.Context(), fmt.Sprintf("not placed at %s:%d — %s", s.target, s.line, rej.ErrorMessage)))
		return
	}
	where := fmt.Sprintf("%s:%d", s.target, s.line)
	if len(bps) > 0 && bps[0].URI != "" {
		where = bps[0].URI
	}
	writeJSON(w, s.snapshot(r.Context(), "breakpoint set at "+where))
}

func (s *debugUIServer) handleListen(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.gate(r.Context(), adt.OpRead, "DebugUIListen", ""); err != nil {
		writeJSON(w, s.snapshot(r.Context(), err.Error()))
		return
	}
	seconds := listenSeconds(r)
	// Listen stays a button of its own because the trigger is not always ours:
	// a colleague in SE38, a scheduled job, an agent on another machine.
	s.catchLocked(w, r, seconds, "")
}

// catchLocked waits for a debuggee and attaches. Callers hold the lock.
func (s *debugUIServer) catchLocked(w http.ResponseWriter, r *http.Request, seconds int, prefix string) {
	who, _, err := s.dbg.ADTCatch(r.Context(), s.user, "vsp", adtTerminalID, seconds)
	if err != nil && who == nil {
		writeJSON(w, s.snapshot(r.Context(), fmt.Sprintf("%slisten failed: %v", prefix, err)))
		return
	}
	if who == nil {
		writeJSON(w, s.snapshot(r.Context(),
			fmt.Sprintf("%snobody stopped within %ds — is the line executable, and is system code switched on if it is SAP's own?", prefix, seconds)))
		return
	}
	s.attached = true
	s.debuggee = who
	note := prefix + "stopped"
	if err != nil {
		note = fmt.Sprintf("%sattached, but the stack could not be read: %v", prefix, err)
	}
	writeJSON(w, s.snapshot(r.Context(), note))
}

// handleRun is the one button: make sure a breakpoint exists, call the target
// on a SECOND RFC connection, then listen — all in one request.
//
// It has to be a second connection: this process's own conversation is pinned
// to the debug session, and calling through it would deadlock against the
// breakpoint it is about to wait on.
//
// The order matters and is not obvious. Listening first and calling second
// cannot work, because the listen blocks. Calling first and listening second
// looks like a race and is not: the debuggee parks at the breakpoint and waits
// to be collected, so a listener arriving a moment later still finds it.
func (s *debugUIServer) handleRun(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()

	target, line, ok := s.targetFrom(w, r)
	if !ok {
		return
	}
	// Run calls the target: code execution, refused on a read-only system,
	// outside the package allowlist, or where the operation list forbids
	// it, before the fields change, a breakpoint is set or the call goes out.
	if err := s.gate(r.Context(), adt.OpWorkflow, "DebugUIRun", target); err != nil {
		writeJSON(w, s.snapshot(r.Context(), err.Error()))
		return
	}
	s.target, s.line = target, line

	// Nothing stops without a breakpoint, and making someone press two buttons
	// in a fixed order to learn that is a poor way to teach it. If this session
	// has registered none, set one where the fields point.
	if existing, err := s.dbg.ADTBreakpoints(r.Context()); err == nil && len(existing) == 0 {
		if _, err := s.dbg.ADTAddBreakpoint(r.Context(), s.target, s.line, ""); err != nil {
			writeJSON(w, s.snapshot(r.Context(), fmt.Sprintf("breakpoint refused: %v", err)))
			return
		}
		for _, rej := range s.dbg.Rejected() {
			writeJSON(w, s.snapshot(r.Context(), fmt.Sprintf("not placed at %s:%d — %s", s.target, s.line, rej.ErrorMessage)))
			return
		}
	}

	target, dest := s.target, s.dest
	go func() {
		ctx := context.WithoutCancel(context.Background())
		c, err := saprfc.OpenWithTimeout(ctx, dest, 120*time.Second)
		if err != nil {
			return
		}
		defer c.Close(ctx)
		// The result is deliberately discarded: this call exists to make the
		// breakpoint fire, and while it is stopped it will not return anyway.
		_, _ = c.Call(ctx, target, rfc.Params{})
	}()

	s.catchLocked(w, r, listenSeconds(r), "called "+target+" — ")
}

func (s *debugUIServer) handleStep(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()

	kind := map[string]string{
		"into": "stepInto", "over": "stepOver",
		"out": "stepReturn", "continue": "stepContinue",
	}[strings.ToLower(form(r, "type"))]
	if kind == "" {
		http.Error(w, "step kinds: into, over, out, continue", http.StatusBadRequest)
		return
	}
	// Stepping runs the debuggee's code on.
	if err := s.gate(r.Context(), adt.OpWorkflow, "DebugUIStep", ""); err != nil {
		writeJSON(w, s.snapshot(r.Context(), err.Error()))
		return
	}
	if !s.attached {
		writeJSON(w, s.snapshot(r.Context(), "not attached"))
		return
	}

	if _, err := s.dbg.ADTStep(r.Context(), kind); err != nil {
		s.attached = false
		s.debuggee = nil
		writeJSON(w, s.snapshot(r.Context(), fmt.Sprintf("session ended after %s: %v", kind, err)))
		return
	}
	writeJSON(w, s.snapshot(r.Context(), ""))
}

// handleSource reads a frame's source through the same pinned session, so no
// second HTTP client and no second logon are needed.
func (s *debugUIServer) handleSource(w http.ResponseWriter, r *http.Request) {
	object := strings.TrimSpace(form(r, "object"))
	if object == "" {
		writeJSON(w, map[string]string{"source": "", "name": ""})
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.gate(r.Context(), adt.OpRead, "DebugUISource", ""); err != nil {
		writeJSON(w, map[string]string{"source": "", "name": object, "error": err.Error()})
		return
	}

	uri, err := s.dbg.ResolveSourceURI(r.Context(), object)
	if err != nil {
		writeJSON(w, map[string]string{"source": "", "name": object, "error": err.Error()})
		return
	}
	res, err := s.dbg.ADT(r.Context(), "GET", uri, []saprfc.ADTHeader{{Name: "Accept", Value: "text/plain"}}, nil)
	if err != nil {
		writeJSON(w, map[string]string{"source": "", "name": object, "error": err.Error()})
		return
	}
	writeJSON(w, map[string]string{"source": string(res.Body), "name": object})
}

func (s *debugUIServer) handleDetach(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.gate(r.Context(), adt.OpRead, "DebugUIDetach", ""); err != nil {
		writeJSON(w, s.snapshot(r.Context(), err.Error()))
		return
	}
	if s.attached {
		_ = s.dbg.ADTDetach(r.Context())
	}
	s.attached = false
	s.debuggee = nil
	writeJSON(w, s.snapshot(r.Context(), "detached"))
}

// targetFrom reads the object and line a breakpoint or Run names, falling
// back to the current ones, without changing them. ok is false when an
// answer has already been written.
func (s *debugUIServer) targetFrom(w http.ResponseWriter, r *http.Request) (string, int, bool) {
	target, line := s.target, s.line
	if obj := strings.ToUpper(strings.TrimSpace(form(r, "object"))); obj != "" {
		target = obj
	}
	if n, err := strconv.Atoi(form(r, "line")); err == nil && n > 0 {
		line = n
	}
	if target == "" {
		writeJSON(w, s.snapshot(r.Context(), "name an object first"))
		return "", 0, false
	}
	if !debugUIObjectName.MatchString(target) {
		writeJSON(w, s.snapshot(r.Context(), fmt.Sprintf("not an object name: %q", target)))
		return "", 0, false
	}
	return target, line, true
}

// listenSeconds is how long a listen waits, from the body; 60 by default.
func listenSeconds(r *http.Request) int {
	if n, err := strconv.Atoi(form(r, "seconds")); err == nil && n > 0 && n <= 3600 {
		return n
	}
	return 60
}
