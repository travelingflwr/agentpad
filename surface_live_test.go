package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestPhonePressOnALiveSurface(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	os.MkdirAll(surfacesDir(), 0o700)
	doc := `{"id":"rel","data":{},"view":{"catalogId":"live-surfaces/1","compact":[{"id":"root","component":"Column","children":[]}]},
	 "actions":{"stop":{"label":"Stop","confirm":{"ask":"Sure?","label":"Yes"}},"done":{"label":"Done","answer":"done"}}}`
	os.WriteFile(liveSurfacePath("rel"), []byte(doc), 0o600)
	if got := openSurfaces(); len(got) != 1 {
		t.Fatalf("serve should send the open surface: %d", len(got))
	}
	s := &server{subs: map[chan []byte]bool{}, known: map[string]bool{}, pushed: map[string]bool{}}
	press := func(body string) int {
		r := httptest.NewRequest("POST", "/v1/surfaces/rel/action", strings.NewReader(body))
		r.SetPathValue("id", "rel")
		w := httptest.NewRecorder()
		s.handleSurfaceAction(w, r, device{ID: "d", Name: "iPhone"})
		return w.Code
	}
	if c := press(`{"name":"stop"}`); c != http.StatusPreconditionRequired {
		t.Errorf("stop asks first, so it must come confirmed: %d", c)
	}
	if c := press(`{"name":"stop","confirm":true,"context":{"why":"x"}}`); c != http.StatusOK {
		t.Errorf("confirmed stop: %d", c)
	}
	if c := press(`{"name":"nope"}`); c != http.StatusBadRequest {
		t.Errorf("an action it doesn't have: %d", c)
	}
	if c := press(`{"name":"done"}`); c != http.StatusOK {
		t.Errorf("done: %d", c)
	}
	if got := openSurfaces(); len(got) != 0 {
		t.Error("an answer closes the surface everywhere")
	}
	if c := press(`{"name":"done"}`); c != http.StatusGone {
		t.Errorf("a closed surface takes nothing more: %d", c)
	}
	events, _ := os.ReadFile(liveSurfaceEventsPath("rel"))
	if n := strings.Count(string(events), "\n"); n != 2 || !strings.Contains(string(events), `"why":"x"`) {
		t.Errorf("two A2UI actions, with context: %s", events)
	}
}
