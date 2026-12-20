package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A stand-in agentpad-engine: this test binary, run with FAKE_ENGINE=1.
// A message containing "write" asks to use Write, one containing "ask"
// asks a question, and anything else just finishes. Every command it gets
// is appended to FAKE_ENGINE_LOG.
func init() {
	if os.Getenv("FAKE_ENGINE") != "1" {
		return
	}
	log, _ := os.OpenFile(os.Getenv("FAKE_ENGINE_LOG"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	emit := func(v map[string]any) {
		b, _ := json.Marshal(v)
		fmt.Println(string(b))
	}
	emit(map[string]any{"type": "ready"})
	sc := bufio.NewScanner(os.Stdin)
	started := false
	for sc.Scan() {
		log.Write(append(sc.Bytes(), '\n'))
		var c map[string]any
		json.Unmarshal(sc.Bytes(), &c)
		switch c["type"] {
		case "send":
			if !started {
				started = true
				emit(map[string]any{"type": "session", "id": "owned-1"})
			}
			text, _ := c["text"].(string)
			switch {
			case strings.Contains(text, "write"):
				emit(map[string]any{"type": "permission", "id": "p1", "tool": "Write",
					"input": map[string]any{"file_path": "/tmp/a.txt", "content": "hi"}})
			case strings.Contains(text, "ask"):
				emit(map[string]any{"type": "question", "id": "q1", "questions": []map[string]any{{
					"question": "Red or blue?", "header": "Color",
					"options": []map[string]any{{"label": "Red", "description": ""}, {"label": "Blue", "description": ""}},
				}}})
			default:
				emit(map[string]any{"type": "result", "ok": true})
			}
		case "decide", "answer":
			emit(map[string]any{"type": "settled", "id": c["id"]})
			emit(map[string]any{"type": "result", "ok": true})
		case "interrupt":
			emit(map[string]any{"type": "interrupted"})
		case "stop":
			os.Exit(0)
		}
	}
	os.Exit(0)
}

func fakeEngine(t *testing.T) (logPath string) {
	t.Helper()
	logPath = filepath.Join(t.TempDir(), "engine.log")
	self, _ := os.Executable()
	old := startOwned
	startOwned = func(cwd, resume, worktree string) (*sdkEngine, error) {
		env := append(os.Environ(), "FAKE_ENGINE=1", "FAKE_ENGINE_LOG="+logPath)
		e, err := startSDKEngine(self, env...)
		if err != nil {
			return nil, err
		}
		if _, err := e.until("ready", 5*time.Second, nil); err != nil {
			return nil, err
		}
		start := map[string]any{"type": "start", "cwd": cwd}
		if resume != "" {
			start["resume"] = resume
		}
		if worktree != "" {
			start["worktree"] = worktree
		}
		e.send(start)
		return e, nil
	}
	t.Cleanup(func() { startOwned = old })
	return logPath
}

func ownedServer(t *testing.T) (*server, string) {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	dir := t.TempDir()
	// A folder an agent has used, so it's one a new agent may start in.
	if _, err := updateAgent("watched-1", func(a *Agent) {
		a.Cwd, a.State, a.Updated = dir, stIdle, time.Now()
	}); err != nil {
		t.Fatal(err)
	}
	s := &server{subs: map[chan []byte]bool{}, known: map[string]bool{}, pushed: map[string]bool{}}
	t.Cleanup(s.owned.stopAll)
	return s, dir
}

func postNewAgent(s *server, d device, body any) *httptest.ResponseRecorder {
	b, _ := json.Marshal(body)
	w := httptest.NewRecorder()
	s.handleNewAgent(w, httptest.NewRequest("POST", "/v1/agents", bytes.NewReader(b)), d)
	return w
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestNewAgentNeedsTrustAndAKnownFolder(t *testing.T) {
	fakeEngine(t)
	s, dir := ownedServer(t)
	if w := postNewAgent(s, device{ID: "d", Name: "phone"}, map[string]string{"cwd": dir, "text": "hi"}); w.Code != http.StatusForbidden {
		t.Errorf("untrusted device: got %d, want 403", w.Code)
	}
	trusted := device{ID: "d", Name: "phone", CanType: true}
	if w := postNewAgent(s, trusted, map[string]string{"cwd": "/", "text": "hi"}); w.Code != http.StatusBadRequest {
		t.Errorf("unknown folder: got %d, want 400", w.Code)
	}
	if w := postNewAgent(s, trusted, map[string]string{"cwd": dir, "text": "!rm -rf ."}); w.Code != http.StatusBadRequest {
		t.Errorf("shell command: got %d, want 400", w.Code)
	}
	w := postNewAgent(s, trusted, map[string]string{"cwd": dir, "text": "hello"})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"session_id":"owned-1"`) {
		t.Fatalf("start: got %d %s", w.Code, w.Body)
	}
}

func TestOwnedApprovalGoesThroughARequestFile(t *testing.T) {
	logPath := fakeEngine(t)
	s, dir := ownedServer(t)
	if w := postNewAgent(s, device{CanType: true}, map[string]string{"cwd": dir, "text": "please write a file"}); w.Code != http.StatusOK {
		t.Fatalf("start: %d %s", w.Code, w.Body)
	}
	var open openRequest
	waitFor(t, "the request", func() bool {
		list := openRequests()
		if len(list) == 1 {
			open = list[0]
		}
		return len(list) == 1
	})
	if open.req.SessionID != "owned-1" || open.req.Tool != "Write" || !open.req.Remote {
		t.Fatalf("request: %+v", open.req)
	}
	// What handleAnswer writes when the phone says allow.
	writeExclusive(open.resPath, []byte(`{"decision":"allow","via":"phone"}`))
	waitFor(t, "the decision", func() bool {
		b, _ := os.ReadFile(logPath)
		return strings.Contains(string(b), `"type":"decide"`) && strings.Contains(string(b), `"allow":true`)
	})
	waitFor(t, "the request to go", func() bool { return len(openRequests()) == 0 })
}

func TestOwnedQuestionAnswer(t *testing.T) {
	logPath := fakeEngine(t)
	s, dir := ownedServer(t)
	postNewAgent(s, device{CanType: true}, map[string]string{"cwd": dir, "text": "ask me"})
	var open openRequest
	waitFor(t, "the question", func() bool {
		list := openRequests()
		if len(list) == 1 {
			open = list[0]
		}
		return len(list) == 1
	})
	if open.req.Tool != "AskUserQuestion" {
		t.Fatalf("tool %q", open.req.Tool)
	}
	answers, err := checkAnswers(open.req, map[string]string{"Red or blue?": "Blue"})
	if err != nil {
		t.Fatal(err)
	}
	res, _ := json.Marshal(approvalResult{Decision: "answer", Answers: answers})
	writeExclusive(open.resPath, res)
	waitFor(t, "the answer", func() bool {
		b, _ := os.ReadFile(logPath)
		return strings.Contains(string(b), `"answers":{"Red or blue?":"Blue"}`)
	})
}

func TestOwnedSendResumesAStoppedEngine(t *testing.T) {
	logPath := fakeEngine(t)
	s, dir := ownedServer(t)
	updateAgent("owned-1", func(a *Agent) {
		a.Cwd, a.State, a.Updated = dir, stEnded, time.Now()
	})
	markOwned("owned-1")
	a, _ := loadAgent("owned-1")
	if !a.Owned || a.State != stIdle {
		t.Fatalf("an owned session whose engine stopped should read as idle: %+v", a)
	}
	if ok, err := s.owned.send(s, a, "carry on"); !ok || err != nil {
		t.Fatalf("send: ok=%v err=%v", ok, err)
	}
	b, _ := os.ReadFile(logPath)
	if !strings.Contains(string(b), `"resume":"owned-1"`) {
		t.Errorf("no resume in %s", b)
	}
	if ok, _ := s.owned.send(s, Agent{SessionID: "watched-1"}, "x"); ok {
		t.Error("a watched agent went to an engine")
	}
}

func TestOwnedDecision(t *testing.T) {
	perm := engineEvent{Type: "permission", ID: "1"}
	if d := ownedDecision(perm, approvalResult{Decision: "always"}); d["always"] != true || d["allow"] != true {
		t.Errorf("always: %v", d)
	}
	if d := ownedDecision(perm, approvalResult{Decision: "deny", Note: "not that file"}); d["allow"] != false || !strings.Contains(d["message"].(string), "not that file") {
		t.Errorf("deny: %v", d)
	}
	q := engineEvent{Type: "question", ID: "2"}
	if d := ownedDecision(q, approvalResult{Decision: "answer", Answers: map[string]string{"a": "b"}}); d["type"] != "answer" {
		t.Errorf("answer: %v", d)
	}
}

func TestNewAgentInAWorktree(t *testing.T) {
	logPath := fakeEngine(t)
	s, dir := ownedServer(t)
	trusted := device{CanType: true}
	// Not a git repository yet.
	if w := postNewAgent(s, trusted, map[string]any{"cwd": dir, "text": "hi", "worktree": true}); w.Code != http.StatusBadRequest {
		t.Fatalf("not git: got %d", w.Code)
	}
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.email=t@example.com", "-c", "user.name=t", "commit", "-q", "--allow-empty", "-m", "x"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	if w := postNewAgent(s, trusted, map[string]any{"cwd": dir, "text": "Fix the login redirect!", "worktree": true}); w.Code != http.StatusOK {
		t.Fatalf("start: %d %s", w.Code, w.Body)
	}
	b, _ := os.ReadFile(logPath)
	if !strings.Contains(string(b), `"worktree":"nod-fix-the-login-redirect-`) {
		t.Errorf("no worktree in %s", b)
	}
	ex, _ := os.ReadFile(filepath.Join(dir, ".git", "info", "exclude"))
	if strings.Count(string(ex), "/.claude/worktrees/") != 1 {
		t.Errorf("exclude: %q", ex)
	}
	excludeWorktrees(dir) // again: no second line
	if ex, _ := os.ReadFile(filepath.Join(dir, ".git", "info", "exclude")); strings.Count(string(ex), "/.claude/worktrees/") != 1 {
		t.Errorf("exclude after a second time: %q", ex)
	}
	if p := (Agent{Cwd: dir + "/.claude/worktrees/nod-x-1234"}).Project(); p != filepath.Base(dir) {
		t.Errorf("project of a worktree: %q", p)
	}
}
