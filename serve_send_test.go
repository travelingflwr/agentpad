package main

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func postSend(t *testing.T, session, body string, d device) (int, string) {
	t.Helper()
	s := &server{subs: map[chan []byte]bool{}, known: map[string]bool{}, pushed: map[string]bool{}}
	r := httptest.NewRequest("POST", "/v1/agents/"+session+"/send", strings.NewReader(body))
	r.SetPathValue("session", session)
	w := httptest.NewRecorder()
	s.handleSend(w, r, d)
	return w.Code, w.Body.String()
}

func TestBridgeSendsSuggestionFromAnyDevice(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	got := typed(t)
	c := idleWithCard(t, "s1", CardSuggestion{Text: "Post issue 112"})
	turn := c.Turn.Format(time.RFC3339Nano)
	if code, body := postSend(t, "s1", `{"suggestion":0,"turn":"`+turn+`"}`, device{ID: "d", Name: "iPhone"}); code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	if len(*got) != 1 || (*got)[0] != "sess/block: Post issue 112" {
		t.Errorf("typed %v", *got)
	}
	old := c.Turn.Add(-time.Minute).Format(time.RFC3339Nano)
	if code, _ := postSend(t, "s1", `{"suggestion":0,"turn":"`+old+`"}`, device{ID: "d"}); code != 409 {
		t.Errorf("an old turn's suggestion went: %d", code)
	}
}

func TestBridgeTextNeedsTrust(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	got := typed(t)
	idleWithCard(t, "s1")
	if code, body := postSend(t, "s1", `{"text":"run the tests"}`, device{ID: "d"}); code != 403 || !strings.Contains(body, "serve trust d") {
		t.Errorf("an untrusted device typed: %d %s", code, body)
	}
	trusted := device{ID: "d", CanType: true}
	if code, body := postSend(t, "s1", `{"text":"  run the tests "}`, trusted); code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	for _, bad := range []string{`{"text":"!rm -rf ~"}`, `{"text":"   "}`, `{}`, `{"text":"a","suggestion":0}`} {
		if code, _ := postSend(t, "s1", bad, trusted); code == 200 {
			t.Errorf("%s was sent", bad)
		}
	}
	if len(*got) != 1 || (*got)[0] != "sess/block: run the tests" {
		t.Errorf("typed %v", *got)
	}
}

func TestBridgeTextWaitsForQuestions(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	typed(t)
	idleWithCard(t, "s1")
	recordEvent(hookInput{SessionID: "s1", Event: "PermissionRequest", ToolName: "Bash"})
	if a, _ := loadAgent("s1"); a.State != stWaiting {
		t.Fatalf("not waiting: %s", a.State)
	}
	if code, _ := postSend(t, "s1", `{"text":"hi"}`, device{ID: "d", CanType: true}); code != 409 {
		t.Errorf("text went into a question: %d", code)
	}
}

// An app on this machine can write to an agent, but not start one.
func TestLocalAppCanTypeButNotStartAgents(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	var typed string
	old := typeIntoPane
	typeIntoPane = func(session, block, text string) error { typed = block + ": " + text; return nil }
	t.Cleanup(func() { typeIntoPane = old })
	if _, err := updateAgent("s1", func(a *Agent) {
		a.State, a.RexSession, a.RexBlock, a.Updated = stIdle, "s", "b", time.Now()
	}); err != nil {
		t.Fatal(err)
	}
	local := device{ID: localDeviceID, Name: "This Mac"}
	if code, body := postSend(t, "s1", `{"text":"hi"}`, local); code != 200 || typed != "b: hi" {
		t.Errorf("message: %d %v, typed %q", code, body, typed)
	}
	if code, _ := postSend(t, "s1", `{"text":"!ls"}`, local); code != 400 {
		t.Errorf("shell command: %d", code)
	}
	if code, _ := postSend(t, "s1", `{"text":"hi"}`, device{ID: "phone"}); code != 403 {
		t.Errorf("untrusted phone: %d", code)
	}
	if w := postNewAgent(&server{}, local, map[string]string{"cwd": t.TempDir(), "text": "go"}); w.Code != 403 {
		t.Errorf("starting an agent: %d", w.Code)
	}
}
