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

func TestUsageLimitActivity(t *testing.T) {
	for _, c := range []struct{ err, msg, want string }{
		{"rate_limit", "You've hit your 5-hour limit · resets 7pm (America/Phoenix) · out of usage credits", "Usage limit · resets 7pm"},
		{"rate_limit", "You've hit your session limit · resets 3:45pm", "Usage limit · resets 3:45pm"},
		{"rate_limit", "API Error: Rate limit reached", "Stopped with an error"},
		{"server_error", "The limit resets 7pm", "Stopped with an error"},
	} {
		if got := failureActivity(hookInput{Error: c.err, LastMessage: c.msg}); got != c.want {
			t.Errorf("%s %q: got %q, want %q", c.err, c.msg, got, c.want)
		}
	}
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	recordEvent(hookInput{SessionID: "lim", Event: "UserPromptSubmit"})
	recordEvent(hookInput{SessionID: "lim", Event: "StopFailure", Error: "rate_limit", LastMessage: "You've hit your session limit · resets 3:45pm"})
	if a, _ := loadAgent("lim"); a.State != stIdle || a.Activity != "Usage limit · resets 3:45pm" {
		t.Errorf("at the limit: %s %q", a.State, a.Activity)
	}
	// Claude Code carries on by itself after the reset.
	recordEvent(hookInput{SessionID: "lim", Event: "PreToolUse", ToolName: "Read"})
	if a, _ := loadAgent("lim"); a.State != stWorking || a.Activity == "Usage limit · resets 3:45pm" {
		t.Errorf("after the reset: %s %q", a.State, a.Activity)
	}
}
