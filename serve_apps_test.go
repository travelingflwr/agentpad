package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func until(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("never: " + what)
		}
	}
}

// appBridge is a bridge with an app on this machine reading its events.
func appBridge(t *testing.T) (s *server, local device, leave func()) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir()) // not this machine's own paired devices
	os.MkdirAll(stateDir(), 0o700)
	s = &server{subs: map[chan []byte]bool{}}
	s.saveInfo(func(si *serveInfo) { si.PID, si.Port = os.Getpid(), 1 })
	local = device{ID: localDeviceID, Name: localDeviceName()}
	ctx, cancel := context.WithCancel(context.Background())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { s.handleEvents(w, r, local) }))
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+"/v1/events?answers=1", nil)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	leave = func() { cancel(); res.Body.Close() }
	t.Cleanup(func() { leave(); srv.Close() })
	return s, local, leave
}

func look(s *server, d device, looking string) {
	s.handleLooking(httptest.NewRecorder(), httptest.NewRequest("PUT", "/v1/looking", strings.NewReader(`{"looking":`+looking+`}`)), d)
}

func TestAnAppHereMakesTheBridgeWorthAsking(t *testing.T) {
	s, local, leave := appBridge(t)
	until(t, "active with an app", serveActive)
	if appLooking() {
		t.Error("looking before the app said so")
	}
	look(s, local, "true")
	if !appLooking() {
		t.Error("not looking")
	}
	leave()
	until(t, "inactive once it left", func() bool { return !serveActive() && !appLooking() })
	look(s, local, "true")
	if appLooking() {
		t.Error("looking with no app there")
	}
}

const askUnits = `{"questions":[{"question":"Units?","options":[{"label":"Metric"},{"label":"US"}]}]}`

func TestAQuestionGoesToTheAppYoureLookingAt(t *testing.T) {
	s, local, _ := appBridge(t)
	in := hookInput{SessionID: "s1", Event: "PreToolUse", ToolName: "AskUserQuestion", ToolInput: json.RawMessage(askUnits)}
	until(t, "active", serveActive)
	if out := askQuestion(in); out != nil || len(openRequests()) != 0 {
		t.Fatal("held a question nobody is looking at")
	}

	look(s, local, "true")
	got := make(chan []byte, 1)
	go func() { got <- askQuestion(in) }()
	until(t, "the question is open", func() bool { return len(openRequests()) == 1 })
	id := openRequests()[0].req.ID
	time.Sleep(armDelay)
	r := httptest.NewRequest("POST", "/", strings.NewReader(`{"decision":"answer","answers":{"Units?":"Metric"}}`))
	r.SetPathValue("id", id)
	w := httptest.NewRecorder()
	s.known, s.pushed = map[string]bool{}, map[string]bool{}
	s.handleAnswer(w, r, local)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if out := string(<-got); !strings.Contains(out, `"Units?":"Metric"`) {
		t.Errorf("hook said %s", out)
	}
}

func TestAQuestionGoesBackToTheTerminal(t *testing.T) {
	old := awayFor
	awayFor = 200 * time.Millisecond
	t.Cleanup(func() { awayFor = old })
	s, local, _ := appBridge(t)
	until(t, "active", serveActive)
	look(s, local, "true")
	got := make(chan []byte, 1)
	go func() {
		got <- askQuestion(hookInput{SessionID: "s1", ToolName: "AskUserQuestion", ToolInput: json.RawMessage(askUnits)})
	}()
	until(t, "the question is open", func() bool { return len(openRequests()) == 1 })
	look(s, local, "false")
	select {
	case out := <-got:
		if out != nil {
			t.Errorf("answered itself: %s", out)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("kept the question from the terminal")
	}
	if left, _ := filepath.Glob(filepath.Join(requestsDir(), "*")); len(left) != 0 {
		t.Errorf("left behind %v", left)
	}
}
