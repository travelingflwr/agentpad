package main

// Owned agents: Claude Code sessions agentpad runs itself, through
// agentpad-engine (engine/), with no terminal. Gadwall starts one with
// POST /v1/agents and sends to it as to any other agent.
//
// Its hooks still run, so the board records it as usual; with
// AGENTPAD_ENGINE=1 they leave approvals and questions to the engine. The
// bridge turns each of those into an ordinary request file, the same kind
// the hook writes, so the phone, push and every check on answers work
// unchanged. When an answer's result file appears, the bridge hands it to
// the engine.
//
// An engine idle for ownedIdle is stopped to free its memory; the next
// send resumes the session in a new one. So does the first send after the
// bridge restarts.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	ownedIdle    = 30 * time.Minute
	ownedStartup = 90 * time.Second
	maxOwned     = 4 // engines running at once; each holds about 330 MB
)

type ownedAgent struct {
	session string
	cwd     string
	e       *sdkEngine
	busy    bool // a turn is running
	last    time.Time
	done    chan struct{} // closed when the engine has gone
}

type ownedSet struct {
	mu     sync.Mutex
	agents map[string]*ownedAgent // by session
}

// startOwned is a variable, so tests can stand in for the engine.
var startOwned = func(cwd, resume, worktree string) (*sdkEngine, error) {
	bin, err := engineBinary()
	if err != nil {
		return nil, err
	}
	e, err := startSDKEngine(bin)
	if err != nil {
		return nil, err
	}
	if _, err := e.until("ready", 10*time.Second, nil); err != nil {
		e.stop()
		return nil, err
	}
	start := map[string]any{"type": "start", "cwd": cwd}
	if c := claudeBinary(); c != "" {
		start["claude"] = c
	}
	if resume != "" {
		start["resume"] = resume
	}
	if worktree != "" {
		start["worktree"] = worktree
	}
	e.send(start)
	return e, nil
}

// isGitRepo reports whether dir is a git repository with a commit, which a
// worktree needs.
func isGitRepo(dir string) bool {
	return exec.Command("git", "-C", dir, "rev-parse", "--verify", "--quiet", "HEAD").Run() == nil
}

// excludeWorktrees keeps Claude Code's worktrees out of the repository's
// git status, in its own .git/info/exclude, which is never committed.
func excludeWorktrees(dir string) {
	out, err := exec.Command("git", "-C", dir, "rev-parse", "--git-path", "info/exclude").Output()
	if err != nil {
		return
	}
	path := strings.TrimSpace(string(out))
	if !filepath.IsAbs(path) {
		path = filepath.Join(dir, path)
	}
	const line = "/.claude/worktrees/"
	data, _ := os.ReadFile(path)
	for _, l := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(l) == line || strings.TrimSpace(l) == ".claude/worktrees/" {
			return
		}
	}
	os.MkdirAll(filepath.Dir(path), 0o755)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	if len(data) > 0 && !strings.HasSuffix(string(data), "\n") {
		f.WriteString("\n")
	}
	f.WriteString("# Claude Code worktrees, for agents started from Gadwall (agentpad)\n" + line + "\n")
}

// worktreeName is a short name for a new agent's worktree, from its first
// message: "nod-fix-the-login-redirect-3fa2".
func worktreeName(text string) string {
	var words []string
	for _, w := range strings.Fields(strings.ToLower(text)) {
		w = strings.Map(func(r rune) rune {
			if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
				return r
			}
			return -1
		}, w)
		if w != "" {
			words = append(words, w)
		}
		if len(words) == 4 {
			break
		}
	}
	name := "nod"
	if len(words) > 0 {
		name += "-" + strings.Join(words, "-")
	}
	return name + "-" + newID()[:4]
}

// engineBinary finds agentpad-engine: AGENTPAD_ENGINE_BIN, beside agentpad,
// or on PATH.
func engineBinary() (string, error) {
	if p := os.Getenv("AGENTPAD_ENGINE_BIN"); p != "" {
		return p, nil
	}
	if self, err := os.Executable(); err == nil {
		if real, err := filepath.EvalSymlinks(self); err == nil {
			self = real
		}
		if p := filepath.Join(filepath.Dir(self), "agentpad-engine"); fileExists(p) {
			return p, nil
		}
	}
	if p, err := exec.LookPath("agentpad-engine"); err == nil {
		return p, nil
	}
	return "", errors.New("agentpad-engine isn't installed")
}

// claudeBinary is the user's claude, which launchd's short PATH may miss.
func claudeBinary() string {
	if p := os.Getenv("AGENTPAD_CLAUDE"); p != "" {
		return p
	}
	if p, err := exec.LookPath("claude"); err == nil {
		return p
	}
	home, _ := os.UserHomeDir()
	for _, p := range []string{filepath.Join(home, ".local/bin/claude"), filepath.Join(home, ".claude/local/claude"), "/opt/homebrew/bin/claude", "/usr/local/bin/claude"} {
		if fileExists(p) {
			return p
		}
	}
	return ""
}

// recentFolders is where your agents have worked lately, most recent first:
// the folders Gadwall offers for a new agent.
func recentFolders() []string {
	type seen struct {
		dir string
		at  time.Time
	}
	best := map[string]time.Time{}
	for _, a := range loadAgents() {
		if a.Cwd == "" || time.Since(a.Updated) > 30*24*time.Hour {
			continue
		}
		if a.Updated.After(best[a.Cwd]) {
			best[a.Cwd] = a.Updated
		}
	}
	var list []seen
	for d, t := range best {
		if fi, err := os.Stat(d); err == nil && fi.IsDir() {
			list = append(list, seen{d, t})
		}
	}
	sort.Slice(list, func(i, j int) bool { return list[i].at.After(list[j].at) })
	out := []string{}
	for i, s := range list {
		if i == 12 {
			break
		}
		out = append(out, s.dir)
	}
	return out
}

// GET /v1/folders: where a new agent can start.
func (s *server) handleFolders(w http.ResponseWriter, r *http.Request, d device) {
	type folder struct {
		Path string `json:"path"`
		Name string `json:"name"`
		Git  bool   `json:"git"` // can start in a new worktree
	}
	out := []folder{}
	for _, p := range recentFolders() {
		out = append(out, folder{p, filepath.Base(p), isGitRepo(p)})
	}
	writeJSON(w, http.StatusOK, map[string]any{"folders": out, "can_start": d.CanType})
}

// POST /v1/agents {"cwd":DIR,"text":FIRST}: start an owned agent.
// Only a trusted device can, since the first message is free text, and only
// in a folder your agents have used lately.
func (s *server) handleNewAgent(w http.ResponseWriter, r *http.Request, d device) {
	var in struct {
		Cwd      string `json:"cwd"`
		Text     string `json:"text"`
		Worktree bool   `json:"worktree"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in) != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
		return
	}
	entry := map[string]any{"event": "new agent", "device_id": d.ID, "device": d.Name, "addr": clientAddr(r), "project": filepath.Base(in.Cwd)}
	fail := func(code int, outcome, msg string) {
		entry["outcome"] = outcome
		logRemote(entry)
		writeJSON(w, code, map[string]string{"error": msg})
	}
	text := strings.TrimSpace(in.Text)
	entry["chars"] = len([]rune(text))
	switch {
	case !d.CanType:
		fail(http.StatusForbidden, "not trusted", "This device can't start agents. To let it, run on your Mac: agentpad serve trust "+d.ID)
		return
	case text == "":
		fail(http.StatusBadRequest, "empty", "Say what it should do")
		return
	case len(text) > maxSendText:
		fail(http.StatusBadRequest, "too long", "That's too long to send from here")
		return
	case strings.HasPrefix(text, "!"):
		fail(http.StatusBadRequest, "shell", "Shell commands (!) can't be sent from a phone")
		return
	}
	known := false
	for _, f := range recentFolders() {
		if f == in.Cwd {
			known = true
		}
	}
	if !known {
		fail(http.StatusBadRequest, "folder", "Pick one of the folders your agents have used")
		return
	}
	worktree := ""
	if in.Worktree {
		if !isGitRepo(in.Cwd) {
			fail(http.StatusBadRequest, "not git", "That folder isn't a git repository with a commit")
			return
		}
		worktree = worktreeName(text)
		entry["worktree"] = worktree
		excludeWorktrees(in.Cwd)
	}
	session, err := s.owned.start(s, in.Cwd, worktree, text)
	if err != nil {
		fail(http.StatusBadGateway, "failed", "Couldn't start it: "+err.Error())
		return
	}
	entry["session"], entry["outcome"] = session, "started"
	logRemote(entry)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "session_id": session})
	go s.refresh()
}

func (o *ownedSet) running() int {
	n := 0
	for _, a := range o.agents {
		select {
		case <-a.done:
		default:
			n++
		}
	}
	return n
}

// start runs a new engine in cwd, sends it text, and returns its session
// once Claude Code has one.
func (o *ownedSet) start(s *server, cwd, worktree, text string) (string, error) {
	return o.launch(s, cwd, "", worktree, text)
}

func (o *ownedSet) launch(s *server, cwd, resume, worktree, text string) (string, error) {
	o.mu.Lock()
	if o.agents == nil {
		o.agents = map[string]*ownedAgent{}
	}
	if o.running() >= maxOwned {
		o.mu.Unlock()
		return "", errors.New("too many agents running here already")
	}
	o.mu.Unlock()
	e, err := startOwned(cwd, resume, worktree)
	if err != nil {
		return "", err
	}
	// Claude Code names the session once it's ready for a message.
	e.send(map[string]any{"type": "send", "text": text})
	ev, err := e.until("session", ownedStartup, nil)
	if err != nil {
		e.stop()
		return "", err
	}
	if err := markOwned(ev.ID); err != nil {
		e.stop()
		return "", err
	}
	if ev.Cwd != "" {
		cwd = ev.Cwd // the worktree, when there is one
	}
	a := &ownedAgent{session: ev.ID, cwd: cwd, e: e, busy: true, last: time.Now(), done: make(chan struct{})}
	o.mu.Lock()
	o.agents[a.session] = a
	o.mu.Unlock()
	go o.pump(s, a)
	return a.session, nil
}

// send gives an owned agent your message, resuming its session in a new
// engine if the old one has gone. ok is false for an agent that isn't owned.
func (o *ownedSet) send(s *server, ag Agent, text string) (ok bool, err error) {
	if !ag.Owned {
		return false, nil
	}
	o.mu.Lock()
	a := o.agents[ag.SessionID]
	live := false
	if a != nil {
		select {
		case <-a.done:
		default:
			live = true
		}
	}
	if live {
		a.busy, a.last = true, time.Now()
		o.mu.Unlock()
		return true, a.e.send(map[string]any{"type": "send", "text": text})
	}
	o.mu.Unlock()
	// Its recorded folder is the worktree, if it has one, so a resume
	// carries on there.
	_, err = o.launch(s, ag.Cwd, ag.SessionID, "", text)
	return true, err
}

// pump reads one engine's events until it exits: requests become request
// files, and the engine is stopped once it has idled long enough.
func (o *ownedSet) pump(s *server, a *ownedAgent) {
	defer close(a.done)
	open := map[string]string{} // engine's id → request id
	idle := time.NewTicker(time.Minute)
	defer idle.Stop()
	for {
		select {
		case ev, ok := <-a.e.events:
			if !ok {
				for _, rid := range open {
					dropRequest(rid)
				}
				o.mu.Lock()
				delete(o.agents, a.session)
				o.mu.Unlock()
				// Gone without its SessionEnd hook (killed, say): nothing is
				// running or asking any more.
				updateAgent(a.session, func(ag *Agent) {
					if ag.State == stWorking || ag.State == stWaiting {
						ag.State, ag.Waiting, ag.Activity = stIdle, 0, ""
					}
				})
				go s.refresh()
				return
			}
			switch ev.Type {
			case "permission", "question":
				rid, err := writeOwnedRequest(a, ev)
				if err != nil {
					a.e.send(map[string]any{"type": "decide", "id": ev.ID, "allow": false, "message": "agentpad couldn't ask: " + err.Error()})
					continue
				}
				open[ev.ID] = rid
				go o.await(s, a, ev, rid)
				go s.refresh()
			case "cancelled":
				if rid, ok := open[ev.ID]; ok {
					dropRequest(rid)
					delete(open, ev.ID)
					go s.refresh()
				}
			case "settled":
				delete(open, ev.ID)
			case "result", "interrupted":
				o.mu.Lock()
				a.busy, a.last = false, time.Now()
				o.mu.Unlock()
				if ev.Type == "interrupted" {
					// No Stop hook runs after an interruption.
					markInterrupted(a.session)
					go s.refresh()
				}
			}
		case <-idle.C:
			o.mu.Lock()
			stale := !a.busy && len(open) == 0 && time.Since(a.last) > ownedIdle
			o.mu.Unlock()
			if stale {
				go a.e.stop()
			}
		}
	}
}

// writeOwnedRequest writes the request file the hook would have written.
func writeOwnedRequest(a *ownedAgent, ev engineEvent) (string, error) {
	req := approvalRequest{
		ID: newID(), SessionID: a.session, Cwd: a.cwd, Tool: ev.Tool, Input: ev.Input,
		HookPID: os.Getpid(), Deadline: time.Now().Add(approvalWait), Remote: true,
	}
	if ag, ok := loadAgent(a.session); ok {
		req.Transcript = ag.Transcript
	}
	if ev.Type == "question" {
		req.Tool = "AskUserQuestion"
		req.Input, _ = json.Marshal(map[string]json.RawMessage{"questions": ev.Questions})
	} else if len(ev.Suggestions) > 0 && string(ev.Suggestions) != "[]" {
		req.Suggestions = ev.Suggestions
	}
	if err := os.MkdirAll(requestsDir(), 0o700); err != nil {
		return "", err
	}
	data, _ := json.Marshal(req)
	return req.ID, writeAtomic(filepath.Join(requestsDir(), req.ID+".json"), data)
}

func dropRequest(id string) {
	os.Remove(filepath.Join(requestsDir(), id+".json"))
	os.Remove(filepath.Join(requestsDir(), id+".result.json"))
}

// await waits for the answer to one request and hands it to the engine.
// Nobody answering in time is a no, since no terminal is there to ask.
func (o *ownedSet) await(s *server, a *ownedAgent, ev engineEvent, rid string) {
	reqPath := filepath.Join(requestsDir(), rid+".json")
	resPath := filepath.Join(requestsDir(), rid+".result.json")
	defer dropRequest(rid)
	deadline := time.After(approvalWait)
	tick := time.NewTicker(300 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-a.done:
			return
		case <-deadline:
			a.e.send(map[string]any{"type": "decide", "id": ev.ID, "allow": false, "message": "Nobody answered in time."})
			go s.refresh()
			return
		case <-tick.C:
			if !fileExists(reqPath) {
				return // cancelled
			}
			data, err := os.ReadFile(resPath)
			if err != nil {
				continue
			}
			var res approvalResult
			if json.Unmarshal(data, &res) != nil {
				continue
			}
			a.e.send(ownedDecision(ev, res))
			answered(a.session)
			go s.refresh()
			return
		}
	}
}

// ownedDecision is the engine command for an answer from the phone.
func ownedDecision(ev engineEvent, res approvalResult) map[string]any {
	switch {
	case ev.Type == "question" && res.Decision == "answer":
		return map[string]any{"type": "answer", "id": ev.ID, "answers": res.Answers}
	case ev.Type == "question":
		return map[string]any{"type": "decide", "id": ev.ID, "allow": false, "message": "The user didn't answer."}
	case res.Decision == "allow":
		return map[string]any{"type": "decide", "id": ev.ID, "allow": true}
	case res.Decision == "always":
		return map[string]any{"type": "decide", "id": ev.ID, "allow": true, "always": true}
	default:
		msg := "The user said no."
		if res.Note != "" {
			msg += " They said: " + res.Note
		}
		return map[string]any{"type": "decide", "id": ev.ID, "allow": false, "message": msg}
	}
}

// sendOwnedSuggestion sends a card's suggestion to an owned agent from
// outside the bridge (the Mac board), through the bridge with the local
// token, which may send suggestions.
var sendOwnedSuggestion = func(session string, i int, turn time.Time) error {
	data, err := os.ReadFile(serveInfoPath())
	var si serveInfo
	if err != nil || json.Unmarshal(data, &si) != nil || si.Port == 0 {
		return errors.New("agentpad serve isn't running")
	}
	tok, err := os.ReadFile(localTokenPath())
	if err != nil {
		return errors.New("agentpad serve isn't running")
	}
	body, _ := json.Marshal(sendBody{Suggestion: &i, Turn: turn.Format(time.RFC3339Nano)})
	req, _ := http.NewRequest("POST", fmt.Sprintf("http://127.0.0.1:%d/v1/agents/%s/send", si.Port, url.PathEscape(session)), bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(tok)))
	req.Header.Set("Content-Type", "application/json")
	res, err := (&http.Client{Timeout: 2 * time.Minute}).Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		var e struct {
			Error string `json:"error"`
		}
		json.NewDecoder(res.Body).Decode(&e)
		return errors.New(lowerFirst(orDefault(e.Error, res.Status)))
	}
	return nil
}

// stopAll ends every engine, when the bridge stops, and waits for each pump
// to record that its agent is idle. The wait is short, in case something the
// engine started still holds its output open.
func (o *ownedSet) stopAll() {
	o.mu.Lock()
	list := make([]*ownedAgent, 0, len(o.agents))
	for _, a := range o.agents {
		list = append(list, a)
	}
	o.mu.Unlock()
	var wg sync.WaitGroup
	for _, a := range list {
		wg.Add(1)
		go func(a *ownedAgent) {
			defer wg.Done()
			a.e.stop()
			select {
			case <-a.done:
			case <-time.After(2 * time.Second):
			}
		}(a)
	}
	wg.Wait()
}
