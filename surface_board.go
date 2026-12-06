package main

// The agent board as a live surface: the second kind of surface, and the
// first that isn't an approval. It needs what an approval didn't: a List
// that repeats a template for each item in the data (paths without a
// leading / are read from the item), a tone that comes from the data, and
// a status Dot.
//
//   agentpad surface board   the board as it is now

import (
	"fmt"
	"strings"
	"time"
)

func boardSurface(snap apiSnapshot, now time.Time) surfaceDoc {
	var agents []map[string]any
	counts := map[agentState]int{}
	for _, a := range snap.Agents {
		if a.State == stEnded {
			continue
		}
		counts[a.State]++
		tone, state := "muted", "Idle: your move"
		switch {
		case a.NeedsYou || a.State == stWaiting:
			tone, state = "attention", "Needs you"
		case a.State == stWorking:
			tone, state = "accent", "Working"
		}
		// Working or waiting: what it's doing. Idle: what it last said. Never machine text.
		tries := []string{a.Activity, a.Prompt, a.Said}
		if a.State == stIdle {
			tries = []string{a.Said, a.Recap, a.Prompt}
		}
		doing := ""
		for _, s := range tries {
			if s = strings.TrimSpace(s); s != "" && !strings.HasPrefix(s, "<") {
				doing = s
				break
			}
		}
		project := a.Project
		if a.Branch != "" {
			project += " · " + a.Branch
		}
		agents = append(agents, map[string]any{
			"project": project, "tone": tone, "state": strings.TrimSuffix(state+" · "+agoText(now, a.Updated), " · "),
			"doing": oneLine(doing, 160),
		})
	}
	var parts []string
	if n := counts[stWaiting]; n > 0 {
		parts = append(parts, fmt.Sprintf("%d need%s you", n, map[bool]string{true: "s", false: ""}[n == 1]))
	}
	if n := counts[stWorking]; n > 0 {
		parts = append(parts, fmt.Sprintf("%d working", n))
	}
	if n := counts[stIdle]; n > 0 {
		parts = append(parts, fmt.Sprintf("%d idle", n))
	}
	summary := strings.Join(parts, " · ")
	if summary == "" {
		summary = "Nothing running"
	}
	host := snap.Host
	if host == "" {
		host = "This Mac"
	}
	return surfaceDoc{
		Surface: 2, ID: "agentpad-board", Title: "Agents on " + host,
		Why:    "What your agents are doing.",
		MadeBy: map[string]string{"agent": "agentpad"},
		Data:   map[string]any{"title": "Agents on " + host, "summary": summary, "agents": agents},
		View: surfaceView{CatalogID: "live-surfaces/1", Compact: []map[string]any{
			{"id": "root", "component": "Column", "children": []string{"title", "summary", "line", "agents"}},
			{"id": "title", "component": "Text", "variant": "title", "text": path("/title")},
			{"id": "summary", "component": "Text", "tone": "muted", "text": path("/summary")},
			{"id": "line", "component": "Divider"},
			{"id": "agents", "component": "List", "items": path("/agents"), "template": "agent", "empty": "Nothing running."},
			{"id": "agent", "component": "Column", "gap": 3, "children": []string{"agent-head", "agent-doing"}},
			{"id": "agent-head", "component": "Row", "children": []string{"agent-dot", "agent-project", "agent-state"}},
			{"id": "agent-dot", "component": "Dot", "tone": path("tone")},
			{"id": "agent-project", "component": "Text", "variant": "heading", "text": path("project")},
			{"id": "agent-state", "component": "Text", "variant": "caption", "tone": path("tone"), "align": "end", "text": path("state")},
			{"id": "agent-doing", "component": "Text", "tone": "muted", "text": path("doing")},
		}},
		Actions: map[string]surfaceAction{},
	}
}
