package main

import "testing"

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
