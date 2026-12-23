package main

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWholeConversationIsForLocalApps(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	path := filepath.Join(t.TempDir(), "t.jsonl")
	var b strings.Builder
	long := strings.Repeat("a", 3000)
	for i := 0; i < 60; i++ {
		fmt.Fprintf(&b, `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"%d %s"}]}}`+"\n", i, long)
	}
	os.WriteFile(path, []byte(b.String()), 0o600)
	if _, err := updateAgent("s1", func(a *Agent) { a.Transcript, a.State, a.Updated = path, stIdle, time.Now() }); err != nil {
		t.Fatal(err)
	}
	get := func(d device, query string) (turns []apiTurn, first int) {
		r := httptest.NewRequest("GET", "/v1/agents/s1"+query, nil)
		r.SetPathValue("session", "s1")
		w := httptest.NewRecorder()
		(&server{}).handleAgent(w, r, d)
		var out struct {
			Turns []apiTurn `json:"turns"`
			First int       `json:"first"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out.Turns, out.First
	}
	local, phone := device{ID: localDeviceID}, device{ID: "phone"}
	if turns, first := get(local, "?whole=1"); len(turns) != 60 || first != 0 || len(turns[0].Text) < 3000 {
		t.Errorf("local: %d turns from %d", len(turns), first)
	}
	for _, c := range []struct {
		d     device
		query string
	}{{phone, "?whole=1"}, {local, ""}} {
		if turns, first := get(c.d, c.query); len(turns) != 40 || first != 20 || len([]rune(turns[0].Text)) != maxTextLen {
			t.Errorf("%s%s: %d turns from %d", c.d.ID, c.query, len(turns), first)
		}
	}
}
