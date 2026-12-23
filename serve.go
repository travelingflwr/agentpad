package main

// `agentpad serve` is the bridge for Gadwall, the iPhone remote: a small JSON
// API over the same files the board and the sheets use. It lists the
// agents, plan usage and open requests, streams changes, and takes answers
// by writing the very <id>.result.json a sheet writes, so the sheets, the
// terminal prompt and Activity all keep working, and whichever answers
// first wins.
//
// It listens on localhost and on this Mac's Tailscale address only, never
// on every interface. Every call but pairing needs a paired device's token.

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const servePort = 7391

// serveInfo is serve.json in the state dir, so the hook can tell the bridge
// is up.
type serveInfo struct {
	PID      int       `json:"pid"`
	Port     int       `json:"port"`
	Started  time.Time `json:"started"`
	TLSHost  string    `json:"tls_host,omitempty"` // the Tailscale name served over HTTPS
	Settling bool      `json:"settling,omitempty"` // still asking Tailscale for its certificate
	Apps     int       `json:"apps,omitempty"`     // apps on this machine that can answer requests (serve_apps.go)
	Looking  bool      `json:"looking,omitempty"`  // one of them has the focus
}

func serveInfoPath() string { return filepath.Join(stateDir(), "serve.json") }

// serveActive reports whether a bridge is running with someone to answer: a
// paired device, or an app on this machine.
func serveActive() bool {
	si, ok := runningServeInfo()
	if !ok || syscall.Kill(si.PID, 0) != nil {
		return false
	}
	return si.Apps > 0 || len(loadDevices()) > 0
}

const serveUsage = `agentpad serve: the bridge for the Gadwall iPhone app

  agentpad serve [--port N] [--demo]   run the bridge (localhost and Tailscale only)
  agentpad serve pair [--local] [--png FILE]
                                       show a QR code to pair a phone (--local: for the
                                       Simulator; --png: also save it as a picture)
  agentpad serve install               run the bridge as a service (launchd or systemd)
  agentpad serve uninstall             stop running it as a service
  agentpad serve devices               list paired devices
  agentpad serve revoke ID             unpair a device
  agentpad serve trust ID              let a device type messages to agents
  agentpad serve untrust ID            back to sending suggestions only
  agentpad serve push-test [ID]        send a test notification
  agentpad serve log                   show remote decisions

--demo serves made-up agents and requests from a scratch folder, for
screenshots and trying the app; it never touches your real sessions.
`

func runServe(args []string) error {
	port, demo, local, png := servePort, false, false, ""
	var rest []string
	for i := 0; i < len(args); i++ {
		switch a := args[i]; a {
		case "--port":
			if i+1 < len(args) {
				port, _ = strconv.Atoi(args[i+1])
				i++
			}
		case "--demo":
			demo = true
		case "--local":
			local = true
		case "--png":
			if i+1 < len(args) {
				png = args[i+1]
				i++
			}
		case "-h", "--help", "help":
			fmt.Print(serveUsage)
			return nil
		default:
			rest = append(rest, a)
		}
	}
	if demo {
		useDemoDirs()
	}
	if len(rest) > 0 {
		switch rest[0] {
		case "pair":
			return runPair(port, local, png)
		case "devices":
			return runDevices()
		case "revoke":
			if len(rest) < 2 {
				return fmt.Errorf("usage: agentpad serve revoke ID")
			}
			if !revokeDevice(rest[1]) {
				return fmt.Errorf("no device %q", rest[1])
			}
			fmt.Println("Unpaired. Its token stops working now.")
			return nil
		case "trust", "untrust":
			if len(rest) < 2 {
				return fmt.Errorf("usage: agentpad serve %s ID", rest[0])
			}
			name, ok := trustDevice(rest[1], rest[0] == "trust")
			if !ok {
				return fmt.Errorf("no device %q", rest[1])
			}
			logRemote(map[string]any{"event": rest[0], "device_id": rest[1], "device": name, "addr": "this Mac"})
			if rest[0] == "trust" {
				fmt.Printf("%s can now type messages to your agents. Undo with: agentpad serve untrust %s\n", name, rest[1])
			} else {
				fmt.Printf("%s can send a card's suggestions, but no messages of its own.\n", name)
			}
			return nil
		case "install":
			return runServiceInstall(port, false)
		case "uninstall":
			return runServiceInstall(port, true)
		case "push-test":
			return runPushTest(rest[1:])
		case "log":
			data, err := os.ReadFile(remoteLogPath())
			if err != nil {
				fmt.Println("No remote decisions yet.")
				return nil
			}
			os.Stdout.Write(data)
			return nil
		}
		return fmt.Errorf("unknown serve command %q\n\n%s", rest[0], serveUsage)
	}
	return serve(port, demo)
}

// --- the server ---------------------------------------------------------

type server struct {
	port   int
	host   string
	pusher pusher

	mu      sync.Mutex
	snap    apiSnapshot
	body    []byte // snap as JSON, without the version
	version int
	subs    map[chan []byte]bool
	known   map[string]bool // open requests seen so far
	pushed  map[string]bool

	failMu sync.Mutex
	fails  map[string][]time.Time // auth failures by address

	localHash string // the local token's hash (serve_local.go)

	live *liveTracker // serve_live.go

	owned ownedSet // serve_owned.go

	infoMu sync.Mutex
	info   serveInfo // as serve.json has it, once PID is set
}

func serve(port int, demo bool) error {
	if si, ok := runningServeInfo(); ok && si.PID != os.Getpid() && serveRunning() {
		return fmt.Errorf("a bridge is already running (pid %d, port %d)", si.PID, si.Port)
	}
	host, _ := os.Hostname()
	s := &server{
		port: port, host: strings.Split(host, ".")[0],
		subs: map[chan []byte]bool{}, known: map[string]bool{}, pushed: map[string]bool{},
		fails: map[string][]time.Time{},
		live:  newLiveTracker(),
	}
	if demo {
		s.host = "studio"
		go runDemo()
	}
	if p, err := loadAPNs(); err == nil {
		s.pusher = p
		fmt.Println("Push: on, through APNs with key", p.cfg.KeyID)
	} else {
		fmt.Println("Push: off (" + err.Error() + ")")
	}
	s.refresh()

	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/pair", s.handlePair)
	mux.HandleFunc("GET /v1/me", s.auth(s.handleMe))
	mux.HandleFunc("GET /v1/state", s.auth(s.handleState))
	mux.HandleFunc("GET /v1/events", s.auth(s.handleEvents))
	mux.HandleFunc("GET /v1/agents/{session}", s.auth(s.handleAgent))
	mux.HandleFunc("POST /v1/requests/{id}/answer", s.auth(s.handleAnswer))
	mux.HandleFunc("POST /v1/agents/{session}/send", s.auth(s.handleSend))
	mux.HandleFunc("GET /v1/folders", s.auth(s.handleFolders))
	// For an app on this Mac only (serve_admin.go).
	mux.HandleFunc("GET /v1/settings", s.local(s.handleSettings))
	mux.HandleFunc("PUT /v1/settings", s.local(s.handleSaveSettings))
	mux.HandleFunc("GET /v1/devices", s.local(s.handleDevices))
	mux.HandleFunc("POST /v1/devices/{id}/trust", s.local(s.handleTrust))
	mux.HandleFunc("DELETE /v1/devices/{id}", s.local(s.handleRevoke))
	mux.HandleFunc("POST /v1/pairing", s.local(s.handlePairing))
	mux.HandleFunc("GET /v1/status", s.local(s.handleStatus))
	mux.HandleFunc("PUT /v1/looking", s.local(s.handleLooking))
	mux.HandleFunc("POST /v1/agents/{session}/interrupt", s.auth(s.handleInterrupt))
	mux.HandleFunc("POST /v1/agents", s.auth(s.handleNewAgent))
	mux.HandleFunc("POST /v1/notices/{id}/dismiss", s.auth(s.handleDismiss))
	mux.HandleFunc("POST /v1/surfaces/{id}/action", s.auth(s.handleSurfaceAction))
	mux.HandleFunc("POST /v1/push", s.auth(s.handlePushRegister))
	mux.HandleFunc("POST /v1/live", s.auth(s.handleLive))
	mux.HandleFunc("DELETE /v1/devices/self", s.auth(s.handleUnpair))

	if err := os.MkdirAll(stateDir(), 0o700); err != nil {
		return err
	}
	if h, err := newLocalToken(); err == nil {
		s.localHash = h
		defer os.Remove(localTokenPath())
	} else {
		fmt.Println("Local token: off (" + err.Error() + ")")
	}
	defer os.Remove(serveInfoPath())

	// Listen on localhost, and on each Tailscale address as it comes and goes.
	listening := map[string]net.Listener{}
	var lmu sync.Mutex
	listen := func(ip string, handler http.Handler, tlsConf *tls.Config) {
		addr := net.JoinHostPort(ip, strconv.Itoa(port))
		lmu.Lock()
		defer lmu.Unlock()
		if listening[addr] != nil {
			return
		}
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			logf("serve: listen %s: %v", addr, err)
			fmt.Println("Can't listen on", addr+":", err)
			return
		}
		if tlsConf != nil {
			ln = tls.NewListener(ln, tlsConf)
		}
		listening[addr] = ln
		if tlsConf != nil {
			fmt.Println("Listening on", addr, "(HTTPS)")
		} else {
			fmt.Println("Listening on", addr)
		}
		go func() {
			srv := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 16 << 10}
			srv.Serve(ln)
			lmu.Lock()
			delete(listening, addr)
			lmu.Unlock()
		}()
	}
	listen("127.0.0.1", guard(mux, ""), nil)
	s.saveInfo(func(si *serveInfo) {
		si.PID, si.Port, si.Started, si.Settling = os.Getpid(), port, time.Now(), true
	})

	// Tailscale comes after, on its own: a machine's first certificate can
	// take a minute, and apps here shouldn't wait for it.
	go func() {
		// HTTPS on the Tailscale side, when the tailnet hands out certificates.
		var tlsConf *tls.Config
		tlsHost := ""
		if c, err := loadTailscaleCert(); err == nil {
			tlsConf, tlsHost = c.config(), c.domain
			fmt.Println("HTTPS: on, as", c.domain)
		} else {
			fmt.Println("HTTPS: off (" + err.Error() + "); the phone talks plain HTTP inside Tailscale")
		}
		s.saveInfo(func(si *serveInfo) { si.TLSHost, si.Settling = tlsHost, false })
		if len(tailscaleIPs()) == 0 {
			fmt.Println("No Tailscale address yet: only this machine can connect until Tailscale is up.")
		}
		handler := guard(mux, tlsHost)
		for {
			for _, ip := range tailscaleIPs() {
				listen(ip, handler, tlsConf)
			}
			time.Sleep(30 * time.Second)
		}
	}()

	go func() {
		tick := time.NewTicker(400 * time.Millisecond)
		live := time.NewTicker(3 * time.Second)
		for {
			select {
			case <-tick.C:
				s.refresh()
			case <-live.C:
				go s.liveTick()
			}
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	<-stop
	s.owned.stopAll()
	return nil
}

// tailscaleIPs is this machine's Tailscale addresses. Tailscale's range
// (100.64.0.0/10) is also what phone carriers, hotspots and some other VPNs
// hand out, so being in the range isn't enough: the bridge would end up
// listening, in plain HTTP, on a network that isn't yours. When the
// tailscale command is there, it says which addresses are Tailscale's.
// Without it, only a tunnel interface's own single address counts.
func tailscaleIPs() []string {
	_, cgnat, _ := net.ParseCIDR("100.64.0.0/10")
	var tunnel []string
	ifaces, _ := net.Interfaces()
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || !strings.HasPrefix(ifc.Name, "utun") && !strings.HasPrefix(ifc.Name, "tailscale") {
			continue
		}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ones, _ := ipn.Mask.Size()
			if ip4 := ipn.IP.To4(); ip4 != nil && cgnat.Contains(ip4) && ones == 32 {
				tunnel = append(tunnel, ip4.String())
			}
		}
	}
	if len(tunnel) == 0 {
		return nil
	}
	known, ok := tailscaleSays()
	if !ok {
		return tunnel
	}
	var out []string
	for _, ip := range tunnel {
		if known[ip] {
			out = append(out, ip)
		}
	}
	return out
}

var (
	tsSaysMu   sync.Mutex
	tsSaysAt   time.Time
	tsSaysIPs  map[string]bool
	tsSaysOkay bool
)

// tailscaleSays asks the tailscale command for this machine's addresses,
// at most every few seconds. ok is false when there's no command to ask.
func tailscaleSays() (map[string]bool, bool) {
	tsSaysMu.Lock()
	defer tsSaysMu.Unlock()
	if time.Since(tsSaysAt) < 10*time.Second {
		return tsSaysIPs, tsSaysOkay
	}
	tsSaysAt, tsSaysIPs, tsSaysOkay = time.Now(), nil, false
	if tailscaleCLI() == "" {
		return nil, false
	}
	cmd := tsCommand("ip", "-4")
	done := time.AfterFunc(3*time.Second, func() {
		if cmd.Process != nil {
			cmd.Process.Kill()
		}
	})
	out, err := cmd.Output()
	done.Stop()
	if err != nil {
		return nil, false
	}
	tsSaysIPs = map[string]bool{}
	for _, f := range strings.Fields(string(out)) {
		if ip := net.ParseIP(f); ip != nil {
			tsSaysIPs[ip.String()] = true
		}
	}
	tsSaysOkay = true
	return tsSaysIPs, true
}

// guard turns away browsers (a page on this Mac could otherwise reach
// localhost) and caps request bodies. A request has to name the bridge the
// way the app does: by address, or by its Tailscale name. Any other name
// is a web page that pointed its own domain at this machine.
func guard(h http.Handler, tlsHost string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Origin") != "" || r.Header.Get("Sec-Fetch-Site") != "" {
			http.Error(w, "no browsers", http.StatusForbidden)
			return
		}
		if !hostOK(r.Host, tlsHost) {
			http.Error(w, "wrong host", http.StatusForbidden)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		h.ServeHTTP(w, r)
	})
}

func hostOK(hostport, tlsHost string) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	return net.ParseIP(host) != nil || host == "localhost" || tlsHost != "" && host == strings.ToLower(tlsHost)
}

// noControl drops control characters from text a phone sent, which ends up
// in terminals, logs and what Claude is told.
func noControl(s string) string {
	return strings.Map(func(c rune) rune {
		if c < 0x20 && c != '\n' || c == 0x7f || c >= 0x80 && c < 0xa0 || c >= 0x202a && c <= 0x202e || c >= 0x2066 && c <= 0x2069 {
			return -1
		}
		return c
	}, s)
}

func clientAddr(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// throttled reports whether addr has failed too often lately, and slows
// it down if so.
func (s *server) throttled(addr string) bool {
	s.failMu.Lock()
	defer s.failMu.Unlock()
	var recent []time.Time
	for _, t := range s.fails[addr] {
		if time.Since(t) < 10*time.Minute {
			recent = append(recent, t)
		}
	}
	s.fails[addr] = recent
	return len(recent) >= 10
}

func (s *server) failed(addr string) {
	s.failMu.Lock()
	s.fails[addr] = append(s.fails[addr], time.Now())
	s.failMu.Unlock()
	time.Sleep(500 * time.Millisecond)
}

type authed func(w http.ResponseWriter, r *http.Request, d device)

func (s *server) auth(h authed) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		addr := clientAddr(r)
		if s.throttled(addr) {
			writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "too many failed attempts: wait a few minutes"})
			return
		}
		tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if ok && localCaller(r, tok, s.localHash) {
			h(w, r, device{ID: localDeviceID, Name: localDeviceName()})
			return
		}
		d, found := deviceFor(strings.TrimSpace(tok))
		if !ok || !found {
			s.failed(addr)
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "not paired: pair again from Settings"})
			return
		}
		touchDevice(d, addr)
		h(w, r, d)
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

// --- what the app sees ----------------------------------------------------

type apiSnapshot struct {
	Host     string       `json:"host"`
	Version  int          `json:"version"`
	Agents   []apiAgent   `json:"agents"`
	Requests []apiRequest `json:"requests"`
	Plan     *planUsage   `json:"plan,omitempty"`
	Notices  []apiNotice  `json:"notices,omitempty"`
	// BoardSurface is the agent board as a live surface, for a client that
	// draws surfaces instead of its own board.
	BoardSurface *surfaceDoc `json:"board_surface,omitempty"`
	// Surfaces are the live surfaces showing now (agentpad surface show),
	// whole, data as it is now.
	Surfaces []json.RawMessage `json:"surfaces,omitempty"`
}

type apiAgent struct {
	SessionID string      `json:"session_id"`
	Project   string      `json:"project"`
	State     agentState  `json:"state"`
	Activity  string      `json:"activity,omitempty"`
	Prompt    string      `json:"prompt,omitempty"`
	Said      string      `json:"said,omitempty"`
	Tools     int         `json:"tools"`
	Subagents int         `json:"subagents,omitempty"`
	Started   time.Time   `json:"started"`
	Updated   time.Time   `json:"updated"`
	Context   *contextUse `json:"context,omitempty"`
	Tasks     []agentTask `json:"tasks,omitempty"`
	NeedsYou  bool        `json:"needs_you"`

	// The story so far (story.go). All optional: an older app ignores them.
	Cwd    string     `json:"cwd,omitempty"`
	Recap  string     `json:"recap,omitempty"` // Claude Code's own "while you were away" summary
	PR     *apiPR     `json:"pr,omitempty"`
	Files  []string   `json:"files,omitempty"` // recently edited, newest first
	Branch string     `json:"branch,omitempty"`
	Title  string     `json:"title,omitempty"` // the conversation's name
	Mode   string     `json:"mode,omitempty"`  // permission mode
	Model  string     `json:"model,omitempty"`
	Effort string     `json:"effort,omitempty"`
	Cost   *apiCost   `json:"cost,omitempty"`
	Trail  []apiTrail `json:"trail,omitempty"` // recent activity, newest first
	Ports  []int      `json:"ports,omitempty"`
	Card   *Card      `json:"card,omitempty"` // the finished turn's card (card.go)

	// Where it runs in Rex, so an app on the Mac can go to its pane.
	RexSession string `json:"rex_session,omitempty"`
	RexBlock   string `json:"rex_block,omitempty"`
	RexServer  string `json:"rex_server,omitempty"`
	// Owned is set for an agent agentpad runs itself (serve_owned.go): it
	// has no pane, and messages go to its engine.
	Owned bool `json:"owned,omitempty"`
}

type apiLine struct {
	Op   string `json:"op"` // " " plain, "+" added, "-" removed, "…" a note
	Text string `json:"text"`
}

type apiOption struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

type apiQuestion struct {
	Question string      `json:"question"`
	Header   string      `json:"header,omitempty"`
	Multi    bool        `json:"multi"`
	Options  []apiOption `json:"options"`
}

type apiRequest struct {
	ID        string        `json:"id"`
	SessionID string        `json:"session_id"`
	Project   string        `json:"project"`
	Kind      string        `json:"kind"` // command, edit, write, fetch, question, other
	Tool      string        `json:"tool"`
	Title     string        `json:"title"`            // "Run a command", "Edit render.go"
	Detail    string        `json:"detail,omitempty"` // what it's for, or the file
	Label     string        `json:"label"`            // "Wants to run"
	Text      string        `json:"text"`             // the command, file or question, in short
	Lines     []apiLine     `json:"lines,omitempty"`
	Added     int           `json:"added,omitempty"`
	Removed   int           `json:"removed,omitempty"`
	Prose     string        `json:"prose,omitempty"`
	Always    string        `json:"always,omitempty"` // what Always allow remembers; "" means no such option
	Questions []apiQuestion `json:"questions,omitempty"`
	Opened    time.Time     `json:"opened"`
	ArmedAt   time.Time     `json:"armed_at"`
	Deadline  time.Time     `json:"deadline"`
	Subagent  bool          `json:"subagent,omitempty"`
	// Danger marks a request that can destroy things. Allow takes a second,
	// deliberate step: Confirm asks it, Act names the button ("Destroy 2"),
	// and the bridge won't take Allow without confirm set.
	Danger  bool   `json:"danger,omitempty"`
	Act     string `json:"act,omitempty"`
	Warning string `json:"warning,omitempty"`
	Confirm string `json:"confirm,omitempty"`
	// Truncated is set when Lines, Text or Prose leave something out. A
	// request is sent whole whenever it reasonably can be; when it can't,
	// the bridge won't take Allow for it, since you'd be allowing what you
	// weren't shown. Deny still works.
	Truncated bool `json:"truncated,omitempty"`
	// Surface is the same request as a live surface (catalog live-surfaces/1),
	// for a client that draws surfaces instead of its own request card.
	Surface *surfaceDoc `json:"surface,omitempty"`
}

const (
	maxLines    = 400  // of a command or a diff
	maxLineLen  = 2000 // of one line of a diff
	maxTextLen  = 2000
	agentMaxAge = 24 * time.Hour

	// An app on this machine can ask for a conversation as it was written
	// (?whole=1); a phone gets the end of it, shortened.
	wholeTurns   = 1000
	wholeTextLen = 200_000

	// A command goes to the phone whole up to this size.
	cmdMaxLen   = 16000
	cmdMaxLines = maxLines
)

var (
	mdImage   = regexp.MustCompile(`!\[([^\]]*)\]\([^)]*\)`)
	mdLink    = regexp.MustCompile(`\[([^\]]+)\]\([^)]*\)`)
	mdHeading = regexp.MustCompile(`(?m)^#{1,6}\s+`)
	mdBullet  = regexp.MustCompile(`(?m)^\s*[-*]\s+`)
	spaces    = regexp.MustCompile(`\s+`)
)

// plainText turns the start of a Markdown reply into one plain line for a
// card: pictures and links keep only their words, and the markup goes.
func plainText(s string) string {
	s = mdImage.ReplaceAllStringFunc(s, func(m string) string {
		if alt := mdImage.FindStringSubmatch(m)[1]; alt != "" {
			return "[" + alt + "]"
		}
		return "[picture]"
	})
	s = mdLink.ReplaceAllString(s, "$1")
	s = mdHeading.ReplaceAllString(s, "")
	s = mdBullet.ReplaceAllString(s, "• ")
	s = strings.NewReplacer("**", "", "__", "", "`", "").Replace(s)
	return strings.TrimSpace(spaces.ReplaceAllString(s, " "))
}

var (
	attachNote  = regexp.MustCompile(`(?m)^\[User attached [^\]]*\]\s*$`)
	attachImage = regexp.MustCompile(`(?m)^\[(?:Attached )?(?:image|file|Image)[^\]]*?(?:"([^"]+)")?[^\]]*\]\s*$`)
	t3Context   = regexp.MustCompile(`(?s)<t3_context[^>]*>.*?</t3_context>`)
)

// userText tidies a prompt for the phone: the notes a host adds about
// attachments (which carry local file paths) become a short marker, and
// hidden context blocks go.
func userText(s string) string {
	s = t3Context.ReplaceAllString(s, "")
	s = attachNote.ReplaceAllString(s, "")
	n := 0
	s = attachImage.ReplaceAllStringFunc(s, func(string) string { n++; return "" })
	s = strings.TrimSpace(s)
	if n > 0 {
		mark := "📎 image"
		if n > 1 {
			mark = fmt.Sprintf("📎 %d images", n)
		}
		if s == "" {
			return mark
		}
		return mark + "\n" + s
	}
	return s
}

func clip(s string, n int) string {
	if len([]rune(s)) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}

type openRequest struct {
	req     approvalRequest
	path    string
	resPath string
	opened  time.Time
}

// openRequests is every request still waiting for an answer, oldest first.
func openRequests() []openRequest {
	files, _ := filepath.Glob(filepath.Join(requestsDir(), "*.json"))
	var out []openRequest
	now := time.Now()
	for _, f := range files {
		if strings.HasSuffix(f, ".result.json") {
			continue
		}
		res := strings.TrimSuffix(f, ".json") + ".result.json"
		if fileExists(res) {
			continue
		}
		fi, err := os.Stat(f)
		if err != nil {
			continue
		}
		data, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		var req approvalRequest
		if json.Unmarshal(data, &req) != nil || req.ID == "" || now.After(req.Deadline) {
			continue
		}
		if req.HookPID > 0 && syscall.Kill(req.HookPID, 0) != nil {
			continue // Claude moved on and the hook didn't tidy up
		}
		out = append(out, openRequest{req: req, path: f, resPath: res, opened: fi.ModTime()})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].opened.Before(out[j].opened) })
	return out
}

func requestKind(tool string) string {
	switch tool {
	case "Bash":
		return "command"
	case "Edit", "MultiEdit", "NotebookEdit":
		return "edit"
	case "Write":
		return "write"
	case "WebFetch", "WebSearch":
		return "fetch"
	case "AskUserQuestion":
		return "question"
	}
	return "other"
}

func toAPIRequest(o openRequest) apiRequest {
	req := o.req
	label, text, _ := requestText(req)
	out := apiRequest{
		ID: req.ID, SessionID: req.SessionID, Project: req.Project(), Kind: requestKind(req.Tool),
		Tool: req.Tool, Label: label, Text: clip(text, maxTextLen),
		Opened: o.opened, ArmedAt: o.opened.Add(armDelay), Deadline: req.Deadline, Subagent: req.Subagent,
	}
	lines, lineLen := maxLines, maxLineLen
	if out.Kind == "command" {
		if n := len([]rune(text)); n <= cmdMaxLen && strings.Count(text, "\n") < cmdMaxLines {
			out.Text, lines, lineLen = text, cmdMaxLines, cmdMaxLen
		}
	}
	out.Truncated = out.Text != text
	if req.Tool == "AskUserQuestion" {
		var in struct {
			Questions []question `json:"questions"`
		}
		json.Unmarshal(req.Input, &in)
		out.Title = "Claude asks"
		for _, q := range in.Questions {
			aq := apiQuestion{Question: q.Question, Header: q.Header, Multi: q.MultiSelect}
			for _, op := range q.Options {
				aq.Options = append(aq.Options, apiOption{Label: op.Label, Description: op.Description})
			}
			out.Questions = append(out.Questions, aq)
		}
		return out
	}
	sh := newSheet(req)
	out.Title, out.Detail, out.Prose, out.Always = sh.title, sh.detail, clip(sh.prose, maxTextLen), sh.always
	if sh.danger {
		out.Danger, out.Act, out.Warning = true, sh.act, sh.warning
		out.ArmedAt = o.opened.Add(dangerArmDelay)
		c := *sh
		c.buttons = append([]button{}, sh.buttons...)
		c.confirm()
		out.Confirm = c.warning
	}
	for _, l := range sh.code {
		op := " "
		switch l.kind {
		case lnAdd:
			op = "+"
			out.Added++
		case lnDel:
			op = "-"
			out.Removed++
		case lnNote:
			op = "…"
		}
		if len(out.Lines) < lines {
			t := clip(l.text, lineLen)
			out.Truncated = out.Truncated || t != l.text
			out.Lines = append(out.Lines, apiLine{op, t})
		}
	}
	if n := len(sh.code) - lines; n > 0 {
		out.Lines = append(out.Lines, apiLine{"…", fmt.Sprintf("%d more lines", n)})
		out.Truncated = true
	}
	if out.Prose != sh.prose {
		out.Truncated = true
	}
	doc := requestSurface(out)
	out.Surface = &doc
	return out
}

func buildSnapshot(host string) apiSnapshot {
	snap := apiSnapshot{Host: host, Agents: []apiAgent{}, Requests: []apiRequest{}, Notices: loadNotices()}
	needs := map[string]bool{}
	for _, o := range openRequests() {
		snap.Requests = append(snap.Requests, toAPIRequest(o))
		needs[o.req.SessionID] = true
	}
	now := time.Now()
	for _, a := range loadAgents() {
		if now.Sub(a.Updated) > agentMaxAge || a.State == stEnded && now.Sub(a.Updated) > time.Hour {
			continue
		}
		aa := apiAgent{
			SessionID: a.SessionID, Project: a.Project(), State: a.State, Activity: a.Activity,
			Prompt: clip(plainText(userText(a.Prompt)), 400), Said: clip(plainText(a.Said), 400), Tools: a.Tools, Subagents: a.Subagents,
			Started: a.Started, Updated: a.Updated, Tasks: a.Tasks,
			NeedsYou: needs[a.SessionID] || a.State == stWaiting,
		}
		if c, ok := contextOf(a); ok {
			aa.Context = &c
		}
		aa.Card = a.Card
		addStory(&aa, a)
		snap.Agents = append(snap.Agents, aa)
	}
	if p, ok := loadPlan(); ok {
		snap.Plan = &p
	}
	board := boardSurface(snap, time.Now())
	snap.BoardSurface = &board
	snap.Surfaces = openSurfaces()
	return snap
}

// addStory fills in the richer card: recap, PR, files, cost, trail, ports.
func addStory(aa *apiAgent, a Agent) {
	st := storyOf(a.Transcript)
	aa.Cwd = a.Cwd
	aa.RexSession, aa.RexBlock, aa.RexServer = a.RexSession, a.RexBlock, a.RexServer
	aa.Owned = a.Owned
	aa.Recap = clip(st.Recap, 1000)
	aa.PR = st.PR
	aa.Files = st.Files
	aa.Branch = st.Branch
	aa.Title = clip(plainText(st.Title), 200)
	aa.Mode = st.Mode
	if f, ok := factsOf(a.SessionID); ok {
		c := f.Cost
		aa.Cost = &c
		aa.Model, aa.Effort = f.Model, f.Effort
	}
	at := a.Updated
	if a.State != stWorking && a.State != stWaiting {
		at = time.Time{} // only note activity while it's live
	}
	if !at.IsZero() {
		aa.Trail = trailOf(a.SessionID, a.Activity, at)
	} else {
		aa.Trail = trailOf(a.SessionID, "", at)
	}
	if a.State != stEnded {
		aa.Ports = portsOf(a)
	}
}

// refresh rebuilds the snapshot and tells the streams when it changed.
func (s *server) refresh() {
	snap := buildSnapshot(s.host)
	body, _ := json.Marshal(snap)
	s.mu.Lock()
	if bytes.Equal(body, s.body) {
		s.mu.Unlock()
		return
	}
	s.version++
	snap.Version = s.version
	s.snap, s.body = snap, body
	open := map[string]bool{}
	var fresh []apiRequest
	for _, r := range snap.Requests {
		open[r.ID] = true
		if !s.known[r.ID] {
			fresh = append(fresh, r)
		}
	}
	s.known = open
	for id := range s.pushed {
		if !open[id] {
			delete(s.pushed, id)
		}
	}
	msg, _ := json.Marshal(snap)
	for ch := range s.subs {
		offerLatest(ch, msg)
	}
	s.mu.Unlock()
	for _, r := range fresh {
		go s.pushLater(r)
	}
}

// offerLatest queues msg for a stream without blocking. A reader that has
// fallen behind loses an older snapshot, never the newest: each snapshot is
// the whole state, so the last one is the one that matters.
func offerLatest(ch chan []byte, msg []byte) {
	for {
		select {
		case ch <- msg:
			return
		default:
		}
		select {
		case <-ch:
		default:
		}
	}
}

// pushDelay gives you a moment to answer at the Mac before the phone buzzes.
const pushDelay = 3 * time.Second

func (s *server) pushLater(r apiRequest) {
	if s.pusher == nil {
		return
	}
	time.Sleep(pushDelay)
	s.mu.Lock()
	still := s.known[r.ID] && !s.pushed[r.ID]
	if still {
		s.pushed[r.ID] = true
	}
	s.mu.Unlock()
	if !still {
		return
	}
	a := alert{Title: "Needs you", Body: "An agent needs you in " + clip(r.Project, 40), RequestID: r.ID,
		Thread: "needs-you", Category: "NEEDS_YOU"}
	if r.Kind == "question" {
		a.Body = "An agent has a question in " + clip(r.Project, 40)
		a.Category = "QUESTION"
	}
	if r.Danger {
		// Deny only: destroying things is never approved from a notification.
		a.Title = "Wants to destroy things"
		a.Body = clip(r.Title, 60) + " in " + clip(r.Project, 40)
		a.Category = "DANGER"
	}
	s.pushAll(a)
}

func (s *server) pushAll(a alert) {
	for _, d := range loadDevices() {
		if d.APNsToken == "" {
			continue
		}
		err := s.pusher.push(d, a)
		var gone pushGone
		switch {
		case errors.As(err, &gone):
			logf("serve: push to %s: %v; forgetting its token", d.Name, err)
			changeDevices(func(list []device) []device {
				for i := range list {
					if list[i].ID == d.ID {
						list[i].APNsToken = ""
					}
				}
				return list
			})
		case err != nil:
			logf("serve: push to %s: %v", d.Name, err)
		}
	}
}

// --- handlers -------------------------------------------------------------

func (s *server) handlePair(w http.ResponseWriter, r *http.Request) {
	addr := clientAddr(r)
	if s.throttled(addr) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "too many failed attempts: wait a few minutes"})
		return
	}
	var in struct {
		Code string `json:"code"`
		Name string `json:"device_name"`
	}
	if json.NewDecoder(r.Body).Decode(&in) != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
		return
	}
	d, tok, err := redeemPairing(in.Code, strings.TrimSpace(in.Name), addr)
	if err != nil {
		s.failed(addr)
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": err.Error()})
		return
	}
	logRemote(map[string]any{"event": "paired", "device_id": d.ID, "device": d.Name, "addr": addr})
	writeJSON(w, http.StatusOK, map[string]string{"device_id": d.ID, "token": tok, "host": s.host})
}

func (s *server) handleMe(w http.ResponseWriter, r *http.Request, d device) {
	writeJSON(w, http.StatusOK, map[string]any{
		"host": s.host, "device_id": d.ID, "device_name": d.Name, "paired": d.Created,
		"push_ready": s.pusher != nil, "push_registered": d.APNsToken != "", "can_type": mayType(d),
	})
}

func (s *server) handleState(w http.ResponseWriter, r *http.Request, d device) {
	s.mu.Lock()
	snap := s.snap
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, snap)
}

func (s *server) handleEvents(w http.ResponseWriter, r *http.Request, d device) {
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "no streaming", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	ch := make(chan []byte, 4)
	s.mu.Lock()
	s.subs[ch] = true
	first, _ := json.Marshal(s.snap)
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.subs, ch)
		s.mu.Unlock()
	}()
	if d.ID == localDeviceID && r.URL.Query().Get("answers") == "1" {
		s.appCame()
		defer s.appLeft()
	}
	fmt.Fprintf(w, "event: state\ndata: %s\n\n", first)
	fl.Flush()
	ping := time.NewTicker(15 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case msg := <-ch:
			fmt.Fprintf(w, "event: state\ndata: %s\n\n", msg)
			fl.Flush()
		case <-ping.C:
			fmt.Fprint(w, "event: ping\ndata: {}\n\n")
			fl.Flush()
		}
	}
}

type apiTurn struct {
	Kind string `json:"kind"` // you, claude, tool, note
	Text string `json:"text"`
	Tool string `json:"tool,omitempty"`
	Err  bool   `json:"error,omitempty"`
}

func (s *server) handleAgent(w http.ResponseWriter, r *http.Request, d device) {
	id := r.PathValue("session")
	var found *Agent
	for _, a := range loadAgents() {
		if a.SessionID == id {
			found = &a
			break
		}
	}
	if found == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such agent"})
		return
	}
	s.mu.Lock()
	var card *apiAgent
	for _, a := range s.snap.Agents {
		if a.SessionID == id {
			card = &a
		}
	}
	s.mu.Unlock()
	turns := []apiTurn{}
	first := 0 // where turns starts in the conversation
	if found.Transcript != "" {
		log := &chatLog{path: found.Transcript, cwd: found.Cwd, byID: map[string]int{}}
		log.read()
		items := log.items
		tools := 0
		for _, it := range items {
			if it.kind == itTool {
				tools++
			}
		}
		if card != nil {
			c := *card
			c.Tools = tools // the whole session, not just the latest turn
			card = &c
		}
		keep, textLen := 40, maxTextLen
		if d.ID == localDeviceID && r.URL.Query().Get("whole") == "1" {
			keep, textLen = wholeTurns, wholeTextLen
		}
		if len(items) > keep {
			first = len(items) - keep
			items = items[first:]
		}
		for _, it := range items {
			switch it.kind {
			case itUser:
				turns = append(turns, apiTurn{Kind: "you", Text: clip(userText(it.text), textLen)})
			case itText:
				turns = append(turns, apiTurn{Kind: "claude", Text: clip(it.text, textLen)})
			case itTool:
				turns = append(turns, apiTurn{Kind: "tool", Tool: it.tool,
					Text: clip(describeTool(it.tool, it.input, log.cwd), 200), Err: it.isErr || it.denied})
			case itNote:
				turns = append(turns, apiTurn{Kind: "note", Text: clip(it.text, 400)})
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"agent": card, "turns": turns, "first": first})
}

func (s *server) handleAnswer(w http.ResponseWriter, r *http.Request, d device) {
	id := r.PathValue("id")
	addr := clientAddr(r)
	var in struct {
		Decision string            `json:"decision"`
		Note     string            `json:"note"`
		Confirm  bool              `json:"confirm"`
		Answers  map[string]string `json:"answers"`
	}
	if safeName(id) != id || json.NewDecoder(r.Body).Decode(&in) != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
		return
	}
	entry := map[string]any{"event": "answer", "device_id": d.ID, "device": d.Name, "addr": addr,
		"request": id, "decision": in.Decision}
	reply := func(code int, outcome string, body map[string]any) {
		entry["outcome"] = outcome
		logRemote(entry)
		writeJSON(w, code, body)
	}
	var open *openRequest
	for _, o := range openRequests() {
		if o.req.ID == id {
			open = &o
			break
		}
	}
	if open == nil {
		gone := "Claude moved on"
		if fileExists(filepath.Join(requestsDir(), id+".result.json")) {
			gone = "Already answered"
		}
		reply(http.StatusConflict, "gone", map[string]any{"error": gone, "gone": gone})
		return
	}
	req := open.req
	entry["session"], entry["project"], entry["tool"] = req.SessionID, req.Project(), req.Tool
	if time.Now().Before(open.opened.Add(armDelay)) {
		reply(http.StatusTooEarly, "too_early", map[string]any{"error": "too early: look before you approve"})
		return
	}
	api := toAPIRequest(*open)
	if api.Danger && time.Now().Before(api.ArmedAt) {
		reply(http.StatusTooEarly, "too_early", map[string]any{"error": "too early: this one destroys things, so read it first"})
		return
	}
	if in.Decision == "allow" && api.Danger && !in.Confirm {
		reply(http.StatusPreconditionRequired, "unconfirmed", map[string]any{"error": "this destroys things: confirm it, or answer it at the Mac", "confirm": api.Confirm})
		return
	}
	if (in.Decision == "allow" || in.Decision == "always") && api.Truncated {
		reply(http.StatusUnprocessableEntity, "too_long", map[string]any{"error": "this is too long to show here in full: answer it at the Mac, or deny it"})
		return
	}
	res := approvalResult{Decision: in.Decision, Via: d.Name}
	isQuestion := req.Tool == "AskUserQuestion"
	switch in.Decision {
	case "allow", "deny":
		if isQuestion {
			reply(http.StatusBadRequest, "bad", map[string]any{"error": "a question needs answers"})
			return
		}
		res.Note = clip(strings.TrimSpace(noControl(in.Note)), 500)
	case "always":
		if isQuestion || alwaysSummary(req.Suggestions, req.Cwd) == "" {
			reply(http.StatusBadRequest, "bad", map[string]any{"error": "nothing to always allow here"})
			return
		}
		if !in.Confirm {
			reply(http.StatusPreconditionRequired, "unconfirmed", map[string]any{"error": "always allow needs confirming"})
			return
		}
	case "answer":
		answers, err := checkAnswers(req, in.Answers)
		if err != nil {
			reply(http.StatusBadRequest, "bad", map[string]any{"error": err.Error()})
			return
		}
		res.Answers = answers
	default:
		reply(http.StatusBadRequest, "bad", map[string]any{"error": "decision is allow, always, deny or answer"})
		return
	}
	data, _ := json.Marshal(res)
	if err := writeExclusive(open.resPath, data); err != nil {
		if errors.Is(err, os.ErrExist) {
			reply(http.StatusConflict, "gone", map[string]any{"error": "Already answered", "gone": "Already answered"})
			return
		}
		reply(http.StatusInternalServerError, "error", map[string]any{"error": err.Error()})
		return
	}
	reply(http.StatusOK, "ok", map[string]any{"ok": true})
	go s.refresh()
}

// checkAnswers makes sure each answer is one of the question's options.
func checkAnswers(req approvalRequest, got map[string]string) (map[string]string, error) {
	var in struct {
		Questions []question `json:"questions"`
	}
	json.Unmarshal(req.Input, &in)
	if len(in.Questions) == 0 {
		return nil, errors.New("this isn't a question")
	}
	out := map[string]string{}
	for _, q := range in.Questions {
		ans, ok := got[q.Question]
		if !ok || ans == "" {
			return nil, fmt.Errorf("no answer for %q", q.Question)
		}
		valid := map[string]bool{}
		for _, op := range q.Options {
			valid[op.Label] = true
		}
		picks := []string{ans}
		if q.MultiSelect {
			picks = strings.Split(ans, ", ")
		}
		for _, p := range picks {
			if !valid[p] {
				return nil, fmt.Errorf("%q isn't one of the options", p)
			}
		}
		out[q.Question] = ans
	}
	return out, nil
}

// writeExclusive writes path in one go, failing if it already exists, so
// two answers can't both land.
func writeExclusive(path string, data []byte) error {
	tmp := fmt.Sprintf("%s.%d.%s.tmp", path, os.Getpid(), newID())
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	defer os.Remove(tmp)
	return os.Link(tmp, path)
}

func (s *server) handlePushRegister(w http.ResponseWriter, r *http.Request, d device) {
	var in struct {
		Token string `json:"apns_token"`
		Env   string `json:"env"`
	}
	if json.NewDecoder(r.Body).Decode(&in) != nil || in.Env != "sandbox" && in.Env != "production" ||
		len(in.Token) < 32 || len(in.Token) > 200 || strings.Trim(in.Token, "0123456789abcdefABCDEF") != "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad push registration"})
		return
	}
	changeDevices(func(list []device) []device {
		for i := range list {
			if list[i].ID == d.ID {
				list[i].APNsToken, list[i].APNsEnv = strings.ToLower(in.Token), in.Env
			}
		}
		return list
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "push_ready": s.pusher != nil})
}

func (s *server) handleUnpair(w http.ResponseWriter, r *http.Request, d device) {
	revokeDevice(d.ID)
	logRemote(map[string]any{"event": "unpaired", "device_id": d.ID, "device": d.Name, "addr": clientAddr(r)})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// --- the decision log -----------------------------------------------------

func remoteLogPath() string { return filepath.Join(stateDir(), "remote.log") }

var remoteLogMu sync.Mutex

// logRemote adds one JSON line to remote.log. It never holds the command
// or the diff, only who decided what, when, and for which request.
func logRemote(entry map[string]any) {
	entry["time"] = time.Now().Format(time.RFC3339)
	line, _ := json.Marshal(entry)
	remoteLogMu.Lock()
	defer remoteLogMu.Unlock()
	os.MkdirAll(stateDir(), 0o700)
	f, err := os.OpenFile(remoteLogPath(), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	f.Write(append(line, '\n'))
}

// --- the other subcommands ------------------------------------------------

func runDevices() error {
	list := loadDevices()
	if len(list) == 0 {
		fmt.Println("No paired devices. Pair one with: agentpad serve pair")
		return nil
	}
	for _, d := range list {
		push := "no push"
		if d.APNsToken != "" {
			push = "push (" + d.APNsEnv + ")"
		}
		seen := "never"
		if !d.LastSeen.IsZero() {
			seen = d.LastSeen.Format("Jan 2 15:04")
		}
		types := ""
		if d.CanType {
			types = " · types messages"
		}
		fmt.Printf("%s  %-24s paired %s · last seen %s · %s%s\n", d.ID, d.Name, d.Created.Format("Jan 2 15:04"), seen, push, types)
	}
	return nil
}

func runPushTest(args []string) error {
	p, err := loadAPNs()
	if err != nil {
		return err
	}
	sent := 0
	for _, d := range loadDevices() {
		if len(args) > 0 && !strings.HasPrefix(d.ID, args[0]) || d.APNsToken == "" {
			continue
		}
		if err := p.push(d, alert{Title: "Gadwall", Body: "Test notification from your Mac", Thread: "test"}); err != nil {
			fmt.Printf("%s: %v\n", d.Name, err)
			continue
		}
		fmt.Printf("Sent to %s (%s)\n", d.Name, d.APNsEnv)
		sent++
	}
	if sent == 0 {
		return errors.New("no device with push registered: open Gadwall on the phone and allow notifications")
	}
	return nil
}

// resultVia is the device that answered a request, if a phone did.
func resultVia(resPath string) string {
	data, err := os.ReadFile(resPath)
	if err != nil {
		return ""
	}
	var res approvalResult
	json.Unmarshal(data, &res)
	return res.Via
}
