package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func postInterrupt(s *server, session string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/v1/agents/"+session+"/interrupt", nil)
	r.SetPathValue("session", session)
	s.handleInterrupt(w, r, device{ID: "d", Name: "phone"})
	return w
}

func TestInterruptOnlyAWorkingAgent(t *testing.T) {
	s, _ := ownedServer(t)
	updateAgent("idle-1", func(a *Agent) { a.State, a.RexSession, a.RexBlock = stIdle, "s", "b" })
	pressed := false
	old := pressEsc
	pressEsc = func(session, block string) error { pressed = true; return nil }
	t.Cleanup(func() { pressEsc = old })
	if w := postInterrupt(s, "idle-1"); w.Code != http.StatusConflict || pressed {
		t.Errorf("idle agent: got %d, pressed=%v", w.Code, pressed)
	}
	if w := postInterrupt(s, "nobody"); w.Code != http.StatusNotFound {
		t.Errorf("unknown agent: got %d", w.Code)
	}
}

func TestInterruptAPaneAgent(t *testing.T) {
	s, _ := ownedServer(t)
	transcript := filepath.Join(t.TempDir(), "t.jsonl")
	updateAgent("pane-1", func(a *Agent) {
		a.State, a.RexSession, a.RexBlock, a.Transcript = stWorking, "s", "b", transcript
	})
	old := pressEsc
	pressEsc = func(session, block string) error {
		// What Claude Code writes when Esc stops a turn.
		line := fmt.Sprintf(`{"type":"user","timestamp":%q,"message":{"role":"user","content":[{"type":"text","text":"[Request interrupted by user]"}]}}`+"\n",
			time.Now().UTC().Format(time.RFC3339Nano))
		return os.WriteFile(transcript, []byte(line), 0o600)
	}
	t.Cleanup(func() { pressEsc = old })
	if w := postInterrupt(s, "pane-1"); w.Code != http.StatusOK {
		t.Fatalf("got %d %s", w.Code, w.Body)
	}
	waitFor(t, "the agent to settle", func() bool {
		a, _ := loadAgent("pane-1")
		return a.State == stIdle && a.Said == "Interrupted"
	})
}

func TestInterruptAnOwnedAgent(t *testing.T) {
	logPath := fakeEngine(t)
	s, dir := ownedServer(t)
	postNewAgent(s, device{CanType: true}, map[string]string{"cwd": dir, "text": "hello"})
	updateAgent("owned-1", func(a *Agent) { a.State = stWorking })
	if w := postInterrupt(s, "owned-1"); w.Code != http.StatusOK {
		t.Fatalf("got %d %s", w.Code, w.Body)
	}
	waitFor(t, "the engine to be told", func() bool {
		b, _ := os.ReadFile(logPath)
		return strings.Contains(string(b), `"type":"interrupt"`)
	})
	waitFor(t, "the agent to settle", func() bool {
		a, _ := loadAgent("owned-1")
		return a.State == stIdle
	})
}

func TestInterruptedSinceIgnoresOldOnes(t *testing.T) {
	transcript := filepath.Join(t.TempDir(), "t.jsonl")
	os.WriteFile(transcript, []byte(`{"type":"user","timestamp":"2026-01-01T00:00:00Z","message":{"content":"[Request interrupted by user]"}}`+"\n"), 0o600)
	if interruptedSince(transcript, time.Now().Add(-time.Minute)) {
		t.Error("an old interruption counted")
	}
}
