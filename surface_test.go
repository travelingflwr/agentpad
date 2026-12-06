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
