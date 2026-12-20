package main

import "testing"

func TestAnsweredGoesBackToWorking(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	recordEvent(hookInput{SessionID: "s", Event: "UserPromptSubmit"})
	recordEvent(hookInput{SessionID: "s", Event: "PreToolUse", ToolName: "Bash"})
	recordEvent(hookInput{SessionID: "s", Event: "PermissionRequest", ToolName: "Bash"})
	if a, _ := loadAgent("s"); a.State != stWaiting {
		t.Fatalf("before the answer: %s", a.State)
	}
	answered("s")
	if a, _ := loadAgent("s"); a.State != stWorking || a.Waiting != 0 {
		t.Fatalf("after the answer: %s, waiting %d", a.State, a.Waiting)
	}
	recordEvent(hookInput{SessionID: "s", Event: "PostToolUse", ToolName: "Bash"})
	if a, _ := loadAgent("s"); a.State != stWorking || a.Waiting != 0 {
		t.Fatalf("after the tool: %s, waiting %d", a.State, a.Waiting)
	}
}
