package main

import (
	"encoding/json"
	"testing"
	"time"
)

func TestRequestSurface(t *testing.T) {
	r := apiRequest{ID: "x", Project: "p", Title: "Apply a plan · destroys 2", Danger: true, Act: "Destroy 2",
		Warning: "Read this closely.", Confirm: "Are you sure?", Lines: []apiLine{{Op: "-", Text: "destroy a"}}}
	s := requestSurface(r)
	allow := s.Actions["allow"]
	if allow.Confirm == nil || allow.Confirm.Key != "d" || allow.Enter || allow.ArmAfter != "3s" {
		t.Fatalf("a destroying request must confirm, wait and refuse Enter: %+v", allow)
	}
	kinds := map[string]bool{}
	for _, c := range s.View.Compact {
		kinds[c["component"].(string)] = true
	}
	for _, k := range []string{"Notice", "Diff", "Button", "Column", "Row", "Text"} {
		if !kinds[k] {
			t.Errorf("no %s in the view", k)
		}
	}
	plain := requestSurface(apiRequest{ID: "y", Title: "Run a command", Text: "ls"})
	if a := plain.Actions["allow"]; a.Confirm != nil || !a.Enter || a.ArmAfter != "0.6s" {
		t.Errorf("an ordinary request shouldn't confirm: %+v", a)
	}
}

func TestSurfaceDrawing(t *testing.T) {
	r := apiRequest{ID: "x", Title: "Apply a plan · destroys 2", Danger: true, Act: "Destroy 2",
		Warning: "Read this closely.", Confirm: "Are you sure?", Lines: []apiLine{{Op: "-", Text: "destroy a"}}}
	raw, _ := json.Marshal(requestSurface(r))
	sd, err := loadSurfaceDrawing(raw)
	if err != nil {
		t.Fatal(err)
	}
	sd.confirming = "allow"
	if label, key := sd.buttonLabel(sd.comps["allow"]); label != "Yes, destroy 2" || key != "d" {
		t.Errorf("confirming should relabel the button: %q %q", label, key)
	}
	if !sd.holds("answers", "allow", 0) {
		t.Error("the answers row should hold the allow button, so the question shows above it")
	}
	if _, err := loadSurfaceDrawing([]byte(`{"view":{"catalogId":"live-surfaces/1","compact":[{"id":"root","component":"Marquee"}]}}`)); err == nil {
		t.Error("an unknown kind should be refused when the document is read")
	}
}

func TestSurfaceAlwaysAndTooLong(t *testing.T) {
	doc := requestSurface(apiRequest{ID: "a", Title: "Run a command", Text: "ls", Always: "ls in this folder"})
	if a, ok := doc.Actions["always"]; !ok || a.Confirm == nil || a.Answer != "always" {
		t.Errorf("Always should be offered, and asked twice: %+v", doc.Actions)
	}
	cut := requestSurface(apiRequest{ID: "b", Title: "Run a command", Text: "ls", Always: "ls", Truncated: true})
	if _, ok := cut.Actions["allow"]; ok {
		t.Error("what isn't shown whole can't be allowed")
	}
	if _, ok := cut.Actions["always"]; ok {
		t.Error("nor always allowed")
	}
	raw, _ := json.Marshal(doc)
	sd, err := loadSurfaceDrawing(raw)
	if err != nil {
		t.Fatal(err)
	}
	drawForTest(t, sd)
	if sd.keyAction('y') != "allow" || sd.keyAction('N') != "deny" || sd.keyAction(keyEnter) != "allow" {
		t.Error("keys should press their buttons, and Enter allow")
	}
	sd.confirming = "always"
	if sd.keyAction(keyEnter) != "" {
		t.Error("Enter shouldn't answer an are-you-sure")
	}
}

func TestBoardSurface(t *testing.T) {
	now := time.Now()
	doc := boardSurface(apiSnapshot{Host: "nova", Agents: []apiAgent{
		{Project: "a", State: stWorking, Activity: "Running tests", Updated: now},
		{Project: "b", State: stIdle, Prompt: "<task-notification>x</task-notification>", Said: "Done.", Updated: now},
		{Project: "c", State: stEnded},
	}}, now)
	agents := doc.Data["agents"].([]map[string]any)
	if len(agents) != 2 || agents[1]["doing"] != "Done." || agents[0]["tone"] != "accent" {
		t.Errorf("board data: %+v", agents)
	}
	raw, _ := json.Marshal(doc)
	sd, err := loadSurfaceDrawing(raw)
	if err != nil {
		t.Fatal(err)
	}
	sd.scope = sd.data.(map[string]any)["agents"].([]any)[0]
	if got := sd.str(sd.comps["agent-doing"], "text"); got != "Running tests" {
		t.Errorf("a relative path should read the list item: %q", got)
	}
	if sd.toneOf(sd.comps["agent-dot"]) != "accent" {
		t.Error("a tone can come from the data")
	}
}

func TestBoardRowsOpenTheirAgent(t *testing.T) {
	fonts, err := loadFonts()
	if err != nil {
		t.Skip("no fonts:", err)
	}
	mono, _ := loadMono()
	s := &screen{ws: winSize{rows: 30, cols: 60, xpix: 60 * 16, ypix: 30 * 34}, scale: 2, fonts: fonts, mono: mono}
	s.pal = s.colors.palette("dark")
	now := time.Now()
	raw, _ := json.Marshal(boardSurface(apiSnapshot{Agents: []apiAgent{
		{SessionID: "s1", Project: "a", State: stWorking, Activity: "x", Updated: now},
		{SessionID: "s2", Project: "b", State: stIdle, Said: "y", Updated: now},
	}}, now))
	sd, err := loadSurfaceDrawing(raw)
	if err != nil {
		t.Fatal(err)
	}
	sd.draw(s.renderer(), s.canvas(s.heightPt()), s.widthPt(), s.heightPt())
	var got []string
	for _, h := range sd.hits {
		if h.action == "open" {
			got = append(got, h.context["session"].(string))
		}
	}
	if len(got) != 2 || got[0] != "s1" || got[1] != "s2" {
		t.Errorf("each row should open its own agent: %v", got)
	}
	if _, ok := sd.actions["open"]; !ok || sd.actions["open"].Answer != "" {
		t.Error("open is an event, not an answer")
	}
}

func TestSetPointer(t *testing.T) {
	data := map[string]any{"steps": []any{map[string]any{"name": "build", "tone": "muted"}}}
	got, err := setPointer(data, "/steps/0/tone", "success")
	if err != nil || got.(map[string]any)["steps"].([]any)[0].(map[string]any)["tone"] != "success" {
		t.Errorf("set inside a list item: %v %v", got, err)
	}
	got, _ = setPointer(got, "/steps/-", map[string]any{"name": "test"})
	if n := len(got.(map[string]any)["steps"].([]any)); n != 2 {
		t.Errorf("- should append: %d", n)
	}
	got, _ = setPointer(got, "/steps/0", nil)
	if s := got.(map[string]any)["steps"].([]any); len(s) != 1 || s[0].(map[string]any)["name"] != "test" {
		t.Errorf("null should remove: %v", s)
	}
	got, _ = setPointer(got, "/a~1b/c", 1.0)
	if got.(map[string]any)["a/b"].(map[string]any)["c"] != 1.0 {
		t.Error("~1 is a slash, and missing objects are made")
	}
	if _, err := setPointer(got, "/steps/9", 1.0); err == nil {
		t.Error("an index past the end should be refused")
	}
	if _, err := setPointer(got, "steps", 1.0); err == nil {
		t.Error("a path needs its leading /")
	}
}

func TestSurfaceActionMessage(t *testing.T) {
	var m struct {
		Version string `json:"version"`
		Action  struct {
			Name, SurfaceID string
			Context         map[string]any
		} `json:"action"`
	}
	json.Unmarshal(surfaceActionMessage("build", "open", map[string]any{"step": "test"}), &m)
	if m.Version != "1.0" || m.Action.Name != "open" || m.Action.SurfaceID != "build" || m.Action.Context["step"] != "test" {
		t.Errorf("an A2UI action message: %+v", m)
	}
}

func TestVisibleFromData(t *testing.T) {
	fonts, err := loadFonts()
	if err != nil {
		t.Skip("no fonts:", err)
	}
	mono, _ := loadMono()
	s := &screen{ws: winSize{rows: 20, cols: 50, xpix: 50 * 16, ypix: 20 * 34}, scale: 2, fonts: fonts, mono: mono}
	s.pal = s.colors.palette("dark")
	raw := []byte(`{"data":{"done":false},"view":{"catalogId":"live-surfaces/1","compact":[
	 {"id":"root","component":"Row","children":["ok"]},
	 {"id":"ok","component":"Button","key":"d","visible":{"@path":"/done"},"child":"l","action":{"event":{"name":"ok"}}},
	 {"id":"l","component":"Text","text":"Looks good"}]},"actions":{"ok":{"answer":"ok"}}}`)
	sd, err := loadSurfaceDrawing(raw)
	if err != nil {
		t.Fatal(err)
	}
	sd.draw(s.renderer(), s.canvas(s.heightPt()), s.widthPt(), s.heightPt())
	if len(sd.hits) != 0 || sd.keyAction('d') != "" {
		t.Error("a hidden button is neither drawn nor pressed by its key")
	}
	sd.data = map[string]any{"done": true}
	sd.draw(s.renderer(), s.canvas(s.heightPt()), s.widthPt(), s.heightPt())
	if len(sd.hits) != 1 || sd.keyAction('d') != "ok" {
		t.Error("once the data says so, it shows and its key works")
	}
}

// drawForTest draws sd once at a usual size, as a pane would before keys count.
func drawForTest(t *testing.T, sd *surfaceDrawing) {
	t.Helper()
	fonts, err := loadFonts()
	if err != nil {
		t.Skip("no fonts:", err)
	}
	mono, _ := loadMono()
	s := &screen{ws: winSize{rows: 30, cols: 60, xpix: 60 * 16, ypix: 30 * 34}, scale: 2, fonts: fonts, mono: mono}
	s.pal = s.colors.palette("dark")
	sd.draw(s.renderer(), s.canvas(s.heightPt()), s.widthPt(), s.heightPt())
}
