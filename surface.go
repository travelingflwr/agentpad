package main

// A request as a live surface: the approval sheet described as data (an A2UI
// view in the live-surfaces/1 catalog) instead of drawn, so any renderer can
// show it: agentpad's own, Rune in a Rex pane, or Gadwall. The view says what's
// there; the actions say what the answers do and how carefully they're
// asked. Waiting before the button wakes and "are you sure?" live with the
// action, so a renderer can't leave them out by drawing differently.
//
//   agentpad surface [REQUEST.json]   a request as serve sends it to Gadwall
//   agentpad surface board [SNAPSHOT.json]   the agent board (surface_board.go)
//   agentpad surface show|update|wait  live surfaces anyone can drive (surface_live.go)

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

type surfaceDoc struct {
	Surface int                      `json:"surface"`
	ID      string                   `json:"id"`
	Title   string                   `json:"title"`
	Why     string                   `json:"why"`
	MadeBy  map[string]string        `json:"made_by"`
	Data    map[string]any           `json:"data"`
	View    surfaceView              `json:"view"`
	Actions map[string]surfaceAction `json:"actions"`
}

type surfaceView struct {
	CatalogID string           `json:"catalogId"`
	Compact   []map[string]any `json:"compact"`
}

// surfaceAction is what pressing a button does. Every renderer must honour
// ArmAfter and Confirm: they're rules about the answer, not about looks.
type surfaceAction struct {
	Label    string          `json:"label"`
	Answer   string          `json:"answer,omitempty"`   // allow, deny; none: an event for the host, and the surface stays
	ArmAfter string          `json:"armAfter,omitempty"` // the button sleeps this long first
	Confirm  *surfaceConfirm `json:"confirm,omitempty"`  // ask once more before it counts
	Enter    bool            `json:"enter,omitempty"`    // Enter may press it
}

type surfaceConfirm struct {
	Ask      string `json:"ask"`
	Label    string `json:"label"`
	Key      string `json:"key"`
	ArmAfter string `json:"armAfter,omitempty"`
}

func path(p string) map[string]string { return map[string]string{"@path": p} }

func requestSurface(r apiRequest) surfaceDoc {
	who := "Claude"
	if r.Project != "" {
		who += " · " + r.Project
	}
	act := r.Act
	if act == "" {
		act = "Allow"
	}
	data := map[string]any{"who": who, "title": r.Title, "detail": r.Detail,
		"warning": r.Warning, "lines": r.Lines, "prose": r.Prose, "act": act}

	tone := "neutral"
	if r.Danger {
		tone = "error"
	}
	var head []string
	comps := []map[string]any{}
	add := func(c map[string]any) { comps = append(comps, c) }
	part := func(id string, c map[string]any) {
		c["id"] = id
		head = append(head, id)
		add(c)
	}
	part("who", map[string]any{"component": "Text", "variant": "caption", "tone": "muted", "text": path("/who")})
	part("title", map[string]any{"component": "Text", "variant": "title", "text": path("/title")})
	if r.Detail != "" {
		part("detail", map[string]any{"component": "Text", "tone": "muted", "text": path("/detail")})
	}
	if r.Warning != "" {
		part("warning", map[string]any{"component": "Notice", "tone": "error", "flash": r.Danger, "text": path("/warning")})
	}
	if len(r.Lines) > 0 {
		part("change", map[string]any{"component": "Diff", "lines": path("/lines")})
	} else if r.Text != "" {
		data["text"] = r.Text
		part("change", map[string]any{"component": "Text", "variant": "code", "text": path("/text")})
	}
	if r.Prose != "" {
		part("prose", map[string]any{"component": "Text", "tone": "muted", "text": path("/prose")})
	}

	// What isn't shown in full can't be allowed: say so, and offer only Deny.
	answers := []string{"allow", "deny"}
	if r.Always != "" && !r.Danger {
		answers = []string{"allow", "always", "deny"}
	}
	if r.Truncated {
		answers = []string{"deny"}
		part("cut", map[string]any{"component": "Notice", "tone": "warning",
			"text": "This is too long to show here in full: answer it at the Mac, or deny it."})
	}
	add(map[string]any{"id": "root", "component": "Column", "justify": "spaceBetween", "children": []string{"head", "answers"}})
	add(map[string]any{"id": "head", "component": "Column", "children": head})
	add(map[string]any{"id": "answers", "component": "Row", "children": answers})
	add(map[string]any{"id": "allow", "component": "Button", "variant": "primary", "tone": tone, "key": "y",
		"child": "allow-label", "action": map[string]any{"event": map[string]string{"name": "allow"}}})
	add(map[string]any{"id": "allow-label", "component": "Text", "text": path("/act")})
	add(map[string]any{"id": "always", "component": "Button", "key": "a",
		"child": "always-label", "action": map[string]any{"event": map[string]string{"name": "always"}}})
	add(map[string]any{"id": "always-label", "component": "Text", "text": "Always"})
	add(map[string]any{"id": "deny", "component": "Button", "tone": tone, "key": "n",
		"child": "deny-label", "action": map[string]any{"event": map[string]string{"name": "deny"}}})
	add(map[string]any{"id": "deny-label", "component": "Text", "text": "Deny"})

	allow := surfaceAction{Label: act, Answer: "allow", ArmAfter: armAfter(armDelay.Milliseconds()), Enter: true}
	if r.Danger {
		allow.ArmAfter, allow.Enter = armAfter(dangerArmDelay.Milliseconds()), false
		ask := r.Confirm
		if ask == "" {
			ask = "Are you sure?"
		}
		allow.Confirm = &surfaceConfirm{Ask: ask, Label: "Yes, " + strings.ToLower(act), Key: "d", ArmAfter: armAfter(confirmDelay.Milliseconds())}
	}
	actions := map[string]surfaceAction{"allow": allow, "deny": {Label: "Deny", Answer: "deny"}}
	if r.Always != "" && !r.Danger {
		data["always"] = r.Always
		actions["always"] = surfaceAction{Label: "Always", Answer: "always", ArmAfter: allow.ArmAfter,
			Confirm: &surfaceConfirm{Ask: "Always allow " + r.Always + "? Claude won't ask again for this.", Label: "Yes, always", Key: "a", ArmAfter: "0.6s"}}
	}
	if r.Truncated {
		delete(actions, "allow")
		delete(actions, "always")
	}
	return surfaceDoc{
		Surface: 2, ID: "agentpad-request-" + r.ID, Title: r.Title,
		Why:     "An agent is waiting for your answer.",
		MadeBy:  map[string]string{"agent": "agentpad"},
		Data:    data,
		View:    surfaceView{CatalogID: "live-surfaces/1", Compact: comps},
		Actions: actions,
	}
}

func armAfter(ms int64) string {
	if ms%1000 == 0 {
		return fmt.Sprintf("%ds", ms/1000)
	}
	return fmt.Sprintf("%gs", float64(ms)/1000)
}

func runSurface(args []string) error {
	if len(args) >= 1 {
		switch args[0] {
		case "show", "update", "wait", "pane":
			return runSurfaceLive(args[0], args[1:])
		}
	}
	if len(args) == 2 && args[0] == "chat" { // a transcript as the chat would show it, for demos and tests
		return printSurface(chatSurfaceDoc(args[1]))
	}
	if len(args) >= 1 && args[0] == "board" {
		if len(args) == 2 { // a snapshot as serve sends it, for demos and tests
			raw, err := os.ReadFile(args[1])
			if err != nil {
				return err
			}
			var snap apiSnapshot
			if err := json.Unmarshal(raw, &snap); err != nil {
				return fmt.Errorf("the snapshot isn't JSON: %v", err)
			}
			return printSurface(boardSurface(snap, time.Now()))
		}
		host, _ := os.Hostname()
		return printSurface(boardSurface(buildSnapshot(strings.Split(host, ".")[0]), time.Now()))
	}
	in := io.Reader(os.Stdin)
	if len(args) == 1 && args[0] != "-" {
		f, err := os.Open(args[0])
		if err != nil {
			return err
		}
		defer f.Close()
		in = f
	} else if len(args) > 1 {
		return fmt.Errorf("usage: agentpad surface [REQUEST.json]")
	}
	var r apiRequest
	if err := json.NewDecoder(io.LimitReader(in, 4<<20)).Decode(&r); err != nil {
		return fmt.Errorf("the request isn't JSON: %v", err)
	}
	return printSurface(requestSurface(r))
}

func printSurface(doc surfaceDoc) error {
	out := json.NewEncoder(os.Stdout)
	out.SetIndent("", "  ")
	out.SetEscapeHTML(false)
	return out.Encode(doc)
}
