package main

import (
	"testing"
	"time"
)

func chatTestCard(by string) *Card {
	return &Card{Turn: time.Unix(100, 0), Made: time.Unix(110, 0), By: by,
		Points: []CardPoint{
			{Kind: "done", Text: "Drafted issue 112."},
			{Kind: "question", Text: "Choose: post it or keep it as a draft.", Key: []string{"post it"}},
		},
		Suggestions: []CardSuggestion{{Text: "Post issue 112"}, {Command: "/compact"}}}
}

func TestChatCardOnlyModelCardsWhenIdle(t *testing.T) {
	idle := Agent{State: stIdle, Card: chatTestCard("haiku")}
	if chatCard(idle, true) == nil {
		t.Fatal("an idle agent's model card should show")
	}
	if chatCard(idle, false) != nil {
		t.Error("no agent, no card")
	}
	working := idle
	working.State = stWorking
	if chatCard(working, true) != nil {
		t.Error("a working agent's card is for a turn that's over")
	}
	local := Agent{State: stIdle, Card: chatTestCard("local")}
	if chatCard(local, true) != nil {
		t.Error("a local card only repeats the reply under it")
	}
}

func TestCardMarkdownBoldsKeys(t *testing.T) {
	got := cardMarkdown(CardPoint{Text: "Choose: post *it* or `keep` it", Key: []string{"post it", "keep"}})
	if want := "Choose: **post it** or **keep** it"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestTabCyclesSuggestions(t *testing.T) {
	ch := &chatView{card: chatTestCard("haiku")}
	steps := []string{"Post issue 112", "/compact", "Post issue 112"}
	for _, want := range steps {
		got, ok := ch.nextChip()
		if !ok || got != want {
			t.Fatalf("Tab gave %q (%v), want %q", got, ok, want)
		}
		ch.in.set(got)
	}
	ch.in.set("something of my own")
	if _, ok := ch.nextChip(); ok {
		t.Error("Tab shouldn't replace what you typed")
	}
	ch.in.set("")
	ch.busy = true
	if _, ok := ch.nextChip(); ok {
		t.Error("no suggestions while it works")
	}
}

func TestSurfaceCard(t *testing.T) {
	c := chatTestCard("haiku")
	m := cardMessage(c)
	if m["card"] != true || m["tone"] != "warning" {
		t.Errorf("a decision should tone the card as a warning: %v", m)
	}
	if want := "• Drafted issue 112.\n• Choose: post it or keep it as a draft."; m["text"] != want {
		t.Errorf("text %q", m["text"])
	}
	sugs := surfaceSuggestions(c)
	if len(sugs) != 2 || sugs[1]["text"] != "/compact" || sugs[1]["index"] != 1 {
		t.Errorf("suggestions %v", sugs)
	}
	if len(surfaceSuggestions(nil)) != 0 {
		t.Error("no card, no suggestions")
	}
}

// Every component the chat surface names exists.
func TestChatSurfaceViewResolves(t *testing.T) {
	ids := map[string]bool{}
	for _, c := range chatSurfaceView().Compact {
		ids[c["id"].(string)] = true
	}
	for _, c := range chatSurfaceView().Compact {
		var refs []string
		if ch, ok := c["children"].([]string); ok {
			refs = append(refs, ch...)
		}
		for _, k := range []string{"child", "template"} {
			if s, ok := c[k].(string); ok {
				refs = append(refs, s)
			}
		}
		for _, r := range refs {
			if !ids[r] {
				t.Errorf("%s names %s, which isn't there", c["id"], r)
			}
		}
	}
}
