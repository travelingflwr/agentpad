package main

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

// idleWithCard sets up a session that finished a turn and has a card.
func idleWithCard(t *testing.T, session string, sugs ...CardSuggestion) Card {
	t.Helper()
	// The hook records the Rex pane it runs in; this one is made up.
	t.Setenv("REX_SESSION", "sess")
	t.Setenv("REX_BLOCK", "block")
	t.Setenv("REX_SERVER", "")
	recordEvent(hookInput{SessionID: session, Cwd: "/p/app", Event: "UserPromptSubmit", Prompt: "fix it"})
	recordEvent(hookInput{SessionID: session, Event: "Stop", LastMessage: "Fixed."})
	c := Card{Turn: time.Now().UTC().Truncate(time.Second), Points: []CardPoint{{Kind: "done", Text: "Fixed."}},
		Suggestions: sugs, Made: time.Now().UTC()}
	if err := saveCard(session, c); err != nil {
		t.Fatal(err)
	}
	return c
}

// typed records what a send types, standing in for Rex.
func typed(t *testing.T) *[]string {
	var got []string
	old := typeIntoPane
	typeIntoPane = func(session, block, text string) error {
		got = append(got, session+"/"+block+": "+text)
		return nil
	}
	t.Cleanup(func() { typeIntoPane = old })
	return &got
}

func TestSendSuggestion(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	got := typed(t)
	idleWithCard(t, "s1", CardSuggestion{Text: "Commit this on fix-login"}, CardSuggestion{Command: "/review"})
	now := time.Now()

	q, err := queueSuggestion("s1", 1, now)
	if err != nil {
		t.Fatal(err)
	}
	if q.Text != "/review" || q.Project != "app" || q.due(now) || !q.due(now.Add(sendDelay)) {
		t.Errorf("queued %+v", q)
	}
	if !strings.Contains(q.sending(), "Esc") {
		t.Errorf("sending says %q", q.sending())
	}
	if err := q.send(); err != nil {
		t.Fatal(err)
	}
	if len(*got) != 1 || (*got)[0] != "sess/block: /review" {
		t.Errorf("typed %v", *got)
	}

	if _, err := queueSuggestion("s1", 2, now); err == nil {
		t.Error("a third suggestion that isn't there queued")
	}
	if _, err := queueSuggestion("nobody", 0, now); err == nil {
		t.Error("an agent that isn't there queued")
	}
}

func TestSendChecksAgain(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	got := typed(t)

	// You sent a prompt yourself while it waited: the turn moved on.
	idleWithCard(t, "s1", CardSuggestion{Text: "Commit"})
	q, _ := queueSuggestion("s1", 0, time.Now())
	recordEvent(hookInput{SessionID: "s1", Event: "UserPromptSubmit", Prompt: "something else"})
	cardEvent(hookInput{SessionID: "s1", Event: "UserPromptSubmit", Prompt: "something else"})
	if err := q.send(); err == nil || !strings.Contains(err.Error(), "moved on") {
		t.Errorf("moved on: %v", err)
	}

	// It started asking for permission while it waited.
	idleWithCard(t, "s2", CardSuggestion{Text: "Commit"})
	q, _ = queueSuggestion("s2", 0, time.Now())
	updateAgent("s2", func(a *Agent) { a.State = stWaiting })
	if err := q.send(); err == nil || !strings.Contains(err.Error(), "asking") {
		t.Errorf("asking: %v", err)
	}

	// Rex fails to type it.
	idleWithCard(t, "s3", CardSuggestion{Text: "Commit"})
	q, _ = queueSuggestion("s3", 0, time.Now())
	typeIntoPane = func(string, string, string) error { return errors.New("no such block") }
	if err := q.send(); err == nil || !strings.HasPrefix(err.Error(), "Not sent") {
		t.Errorf("rex fails: %v", err)
	}
	if len(*got) != 0 {
		t.Errorf("typed %v", *got)
	}
}

func TestQueueRefusesBusyAgents(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	idleWithCard(t, "s1", CardSuggestion{Text: "Commit"})
	for state, want := range map[agentState]string{stWorking: "working", stWaiting: "asking", stEnded: "ended"} {
		updateAgent("s1", func(a *Agent) { a.State = state })
		if _, err := queueSuggestion("s1", 0, time.Now()); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", state, err)
		}
	}
	updateAgent("s1", func(a *Agent) { a.State, a.RexBlock = stIdle, "" })
	if _, err := queueSuggestion("s1", 0, time.Now()); err == nil || !strings.Contains(err.Error(), "Rex") {
		t.Errorf("not in Rex: %v", err)
	}
}

func TestLeadPoint(t *testing.T) {
	c := Card{Points: []CardPoint{{Kind: "done", Text: "a"}, {Kind: "warning", Text: "b"}, {Kind: "question", Text: "c"}}}
	if p := leadPoint(c); p.Text != "c" {
		t.Errorf("lead %+v", p)
	}
	c.Points = append(c.Points, CardPoint{Kind: "error", Text: "d"})
	if p := leadPoint(c); p.Text != "d" {
		t.Errorf("lead %+v", p)
	}
	if p := leadPoint(Card{Points: []CardPoint{{Kind: "info", Text: "x"}, {Kind: "done", Text: "y"}}}); p.Text != "x" {
		t.Errorf("lead %+v", p)
	}
}

func TestLoadAgentsAttachesCards(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	idleWithCard(t, "s1", CardSuggestion{Text: "Commit"})
	idleWithCard(t, "s2")
	updateAgent("s2", func(a *Agent) { a.State = stWorking }) // a card left from before: not shown

	agents := loadAgents()
	if len(agents) != 2 {
		t.Fatalf("the card files were read as agents: %d", len(agents))
	}
	for _, a := range agents {
		if (a.SessionID == "s1") != (a.Card != nil) {
			t.Errorf("%s card %v", a.SessionID, a.Card)
		}
	}
	// The card stays out of the saved record.
	data, _ := os.ReadFile(agentPath("s1"))
	if strings.Contains(string(data), "Commit") {
		t.Error("the card was saved in the record")
	}
}

func TestBoardSurfaceShowsCards(t *testing.T) {
	now := time.Now()
	c := &Card{Points: []CardPoint{{Kind: "done", Text: "Drafted it."}, {Kind: "question", Text: "Choose: post or keep."}},
		Suggestions: []CardSuggestion{{Text: "Post it"}, {Command: "/review"}}}
	doc := boardSurface(apiSnapshot{Agents: []apiAgent{
		{SessionID: "s1", Project: "notes", State: stIdle, Said: "Drafted it.", Card: c},
		{SessionID: "s2", Project: "app", State: stIdle, Said: "Done."},
	}}, now)
	agents := doc.Data["agents"].([]map[string]any)
	a := agents[0]
	if a["doing"] != "Choose: post or keep." || a["tone"] != "attention" || a["state"] != "Your move" {
		t.Errorf("with a card: %v", a)
	}
	sugs := a["suggestions"].([]map[string]any)
	if len(sugs) != 2 || sugs[1]["label"] != "/review" || sugs[1]["index"] != 1 || sugs[0]["session"] != "s1" {
		t.Errorf("suggestions: %v", sugs)
	}
	if b := agents[1]; b["doing"] != "Done." || b["suggestions"] != nil && len(b["suggestions"].([]map[string]any)) != 0 {
		t.Errorf("without a card: %v", b)
	}
	if _, ok := doc.Actions["send"]; !ok {
		t.Error("no send action")
	}
}
