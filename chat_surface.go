package main

// agentpad chat --surface: the chat as a live surface. agentpad keeps what
// only it can do (the engine, the transcript, the hooks' view of Claude
// Code) and describes the conversation as a surface document in the
// live-surfaces/1 catalog. A renderer draws it: Rune in this pane today
// (`rexpane surface --live`), and any other renderer that knows the catalog.
//
// What the renderer sends back are A2UI actions in surfaces/ID.events:
// send (with the text), stop, mode and trust. The document is rewritten
// whole on each change, so a renderer only ever reads a complete one.

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const chatSurfaceItems = 200 // the conversation's tail that the document carries

// runeRenderer is the rexpane binary: $AGENTPAD_RUNE, else the local Rune
// checkout's release build.
func runeRenderer() (string, error) {
	p := os.Getenv("AGENTPAD_RUNE")
	if p == "" {
		home, _ := os.UserHomeDir()
		p = filepath.Join(home, "Projects", "Rune", "rune", "target", "release", "rexpane")
	}
	if _, err := os.Stat(p); err != nil {
		return "", fmt.Errorf("no Rune renderer at %s: build it (cargo build -p rexpane --release) or set AGENTPAD_RUNE", p)
	}
	return p, nil
}

// chatRenderer is the command that draws the chat, before the document's
// path: Rune's rexpane (pixels, the default) or, with AGENTPAD_CHAT_RENDERER=tui,
// the tui renderer in renderers/tui (terminal text: any terminal, SSH, native
// selection). AGENTPAD_TUI points at its chat.ts or a built binary.
func chatRenderer() ([]string, error) {
	if os.Getenv("AGENTPAD_CHAT_RENDERER") != "tui" {
		p, err := runeRenderer()
		if err != nil {
			return nil, err
		}
		return []string{p, "surface", "--live"}, nil
	}
	// The native build (npm run build in renderers/tui), else its source on Node.
	p := os.Getenv("AGENTPAD_TUI")
	if p == "" {
		home, _ := os.UserHomeDir()
		dir := filepath.Join(home, "Projects", "agentpad", "renderers", "tui")
		p = filepath.Join(dir, "build", "agentpad-chat-tui")
		if _, err := os.Stat(p); err != nil {
			p = filepath.Join(dir, "chat.ts")
		}
	}
	if _, err := os.Stat(p); err != nil {
		return nil, fmt.Errorf("no tui renderer at %s: set AGENTPAD_TUI", p)
	}
	if !strings.HasSuffix(p, ".ts") {
		return []string{p}, nil
	}
	node, err := exec.LookPath("node")
	if err != nil {
		node = "/opt/homebrew/bin/node" // a pane started without a shell may not have it on PATH
	}
	return []string{node, p}, nil
}

// chatSurfaceView is the chat's view: a list that follows the newest
// message, a status line, and a composer. Every message uses one template,
// and the item's kind picks which part of it shows.
func chatSurfaceView() surfaceView {
	view := surfaceView{CatalogID: "live-surfaces/1", Compact: []map[string]any{
		// maxWidth 0: the chat fills its pane at any width, as a terminal does.
		{"id": "root", "component": "Column", "maxWidth": 0, "children": []string{"head", "log", "status", "trust", "sugs", "composer", "meta", "controls"}},
		{"id": "head", "component": "Text", "variant": "caption", "tone": "muted", "text": path("/title")},
		{"id": "log", "component": "List", "items": path("/messages"), "template": "msg", "follow": "end", "copy": "text",
			"empty": "Ask Claude anything. Enter sends, Shift+Enter starts a new line, Ctrl+D closes."},
		{"id": "msg", "component": "Column", "gap": 6, "children": []string{"m-user", "m-claude", "m-tool", "m-note", "m-card"}},

		{"id": "m-user", "component": "Row", "visible": path("user"), "children": []string{"m-user-dot", "m-user-text"}},
		{"id": "m-user-dot", "component": "Dot", "tone": "accent"},
		{"id": "m-user-text", "component": "Text", "variant": "heading", "text": path("text")},

		{"id": "m-claude", "component": "Text", "markdown": true, "visible": path("claude"), "text": path("text")},

		{"id": "m-tool", "component": "Column", "gap": 4, "visible": path("tool"), "children": []string{"m-tool-head", "m-tool-lines"}},
		{"id": "m-tool-head", "component": "Row", "children": []string{"m-tool-dot", "m-tool-title"}},
		{"id": "m-tool-dot", "component": "Dot", "tone": path("tone")},
		{"id": "m-tool-title", "component": "Text", "variant": "caption", "text": path("title")},
		{"id": "m-tool-lines", "component": "Diff", "visible": path("hasLines"), "lines": path("lines")},

		{"id": "m-note", "component": "Text", "variant": "caption", "tone": "muted", "visible": path("note"), "text": path("text")},

		// The turn card: its points under the reply, toned by the one that matters most.
		{"id": "m-card", "component": "Notice", "tone": path("tone"), "visible": path("card"), "text": path("text")},

		// Its suggestions: a press sends one after a moment, and Esc takes it back.
		{"id": "sugs", "component": "List", "visible": path("/hasSugs"), "items": path("/suggestions"), "template": "sug"},
		{"id": "sug", "component": "Button", "child": "sug-label",
			"action": map[string]any{"event": map[string]any{"name": "suggest", "context": map[string]any{"index": path("index")}}}},
		{"id": "sug-label", "component": "Text", "text": path("text")},
		{"id": "undo", "component": "Button", "key": "escape", "visible": path("/queued"), "child": "undo-label",
			"action": map[string]any{"event": map[string]any{"name": "undo"}}},
		{"id": "undo-label", "component": "Text", "text": "Undo"},

		{"id": "status", "component": "Text", "variant": "caption", "tone": path("/statusTone"), "visible": path("/hasStatus"), "text": path("/status")},
		{"id": "trust", "component": "Button", "variant": "primary", "tone": "warning", "visible": path("/trustAsk"), "key": "ctrl+y",
			"child": "trust-label", "action": map[string]any{"event": map[string]any{"name": "trust"}}},
		{"id": "trust-label", "component": "Text", "text": "Trust this folder"},

		// The composer: the field's value lives at /draft while you type; the
		// renderer resolves the send action's context from it on Enter.
		{"id": "composer", "component": "TextField", "variant": "longText", "label": "Message", "value": path("/draft"),
			"placeholder": "Message Claude", "focus": true,
			"submit": map[string]any{"event": map[string]any{"name": "send", "context": map[string]any{"text": path("/draft")}}}},

		{"id": "controls", "component": "Row", "children": []string{"stop", "undo"}},
		{"id": "stop", "component": "Button", "key": "escape", "visible": path("/busy"), "child": "stop-label",
			"action": map[string]any{"event": map[string]any{"name": "stop"}}},
		{"id": "stop-label", "component": "Text", "text": "Stop"},
	}}
	view.Compact = append(view.Compact, chatMetaView()...)
	return view
}

// chatMessages turns the conversation's tail into the list's items.
func chatMessages(c *chatLog) []map[string]any {
	items := c.items
	if len(items) > chatSurfaceItems {
		items = items[len(items)-chatSurfaceItems:]
	}
	out := make([]map[string]any, 0, len(items))
	for i := range items {
		it := &items[i]
		m := map[string]any{"user": false, "claude": false, "tool": false, "note": false, "card": false}
		switch it.kind {
		case itUser:
			m["user"], m["text"] = true, it.text
		case itText:
			m["claude"], m["text"] = true, it.text
		case itNote:
			m["note"], m["text"] = true, it.text
		case itTool:
			title := describeTool(it.tool, it.input, c.cwd)
			tone := "warning" // still running
			if it.done {
				title, tone = pastTense(title), "success"
			}
			if it.isErr {
				tone = "error"
			}
			if it.denied {
				title, tone = title+" · denied", "muted"
			}
			lines := toolLines(it)
			m["tool"], m["title"], m["tone"], m["lines"], m["hasLines"] = true, title, tone, lines, len(lines) > 0
		}
		out = append(out, m)
	}
	return out
}

// toolLines is what a tool call shows under its title, as Diff lines: the
// command and the end of its output, an edit as a diff, a new file's start.
func toolLines(it *chatItem) []map[string]string {
	var in map[string]any
	json.Unmarshal(it.input, &in)
	str := func(k string) string { v, _ := in[k].(string); return v }
	var code []codeLine
	plain := func(s string, n int, fromEnd bool, kind lineKind) {
		ls := strings.Split(strings.TrimRight(ansiCodes.ReplaceAllString(s, ""), "\n"), "\n")
		if len(ls) > n {
			if fromEnd {
				code = append(code, codeLine{lnNote, fmt.Sprintf("… %d earlier lines", len(ls)-n)})
				ls = ls[len(ls)-n:]
			} else {
				defer func(more int) { code = append(code, codeLine{lnNote, fmt.Sprintf("… %d more lines", more)}) }(len(ls) - n)
				ls = ls[:n]
			}
		}
		for _, l := range ls {
			code = append(code, codeLine{kind, l})
		}
	}
	switch it.tool {
	case "Bash":
		plain("$ "+str("command"), 4, false, lnPlain)
		if it.done && strings.TrimSpace(it.result) != "" {
			plain(it.result, 5, true, lnNote)
		}
	case "Edit":
		code = diffLines(str("old_string"), str("new_string"))
	case "MultiEdit":
		edits, _ := in["edits"].([]any)
		for i, e := range edits {
			m, _ := e.(map[string]any)
			o, _ := m["old_string"].(string)
			n, _ := m["new_string"].(string)
			if i > 0 {
				code = append(code, codeLine{lnNote, "⋯"})
			}
			code = append(code, diffLines(o, n)...)
		}
	case "Write":
		ls := strings.Split(strings.TrimRight(str("content"), "\n"), "\n")
		for i, l := range ls {
			if i == 6 {
				code = append(code, codeLine{lnNote, fmt.Sprintf("… %d lines in all", len(ls))})
				break
			}
			code = append(code, codeLine{lnAdd, l})
		}
	case "TodoWrite", "TaskCreate", "TaskUpdate":
	default:
		if it.isErr {
			plain(it.result, 3, false, lnPlain)
		}
	}
	if it.isErr && it.tool != "Bash" && len(code) > 0 && it.result != "" {
		code = append(code, codeLine{lnNote, oneLine(it.result, 200)})
	}
	if len(code) > 12 {
		code = append(code[:11], codeLine{lnNote, fmt.Sprintf("… %d more lines", len(code)-11)})
	}
	ops := map[lineKind]string{lnPlain: " ", lnAdd: "+", lnDel: "-", lnNote: "…"}
	out := make([]map[string]string, 0, len(code))
	for _, l := range code {
		out = append(out, map[string]string{"op": ops[l.kind], "text": l.text})
	}
	return out
}

func runChatSurface(session, engine, dir string, stop func(gently bool), gone <-chan struct{}) error {
	argv, err := chatRenderer()
	if err != nil {
		return err
	}
	id := "chat-" + strings.TrimPrefix(engine, "block:")
	if len(id) > 18 {
		id = id[:18]
	}
	if err := os.MkdirAll(surfacesDir(), 0o700); err != nil {
		return err
	}
	project := filepath.Base(dir)
	host := computerName()
	data := map[string]any{"meta": chatMeta("", "", host), "title": "Claude Code · " + project, "messages": []any{}, "draft": "",
		"status": "Starting Claude Code…", "statusTone": "accent", "hasStatus": true, "busy": false, "trustAsk": false}
	doc := surfaceDoc{Surface: 2, ID: id, Title: "Claude Code · " + project,
		Why: "A conversation with Claude Code in " + project + ".", MadeBy: map[string]string{"agent": "agentpad"},
		Data: data, View: chatSurfaceView(),
		Actions: map[string]surfaceAction{"send": {Label: "Send"}, "stop": {Label: "Stop"},
			"trust": {Label: "Trust this folder"}}}
	raw, _ := json.Marshal(doc)
	var m map[string]any
	json.Unmarshal(raw, &m)
	m["opened"] = time.Now().UTC().Format(time.RFC3339Nano)
	raw, _ = json.Marshal(m)
	docPath := liveSurfacePath(id)
	if err := writeAtomic(docPath, raw); err != nil {
		return err
	}
	os.Remove(liveSurfaceEventsPath(id))
	defer closeSurface(id)

	// The renderer owns this pane; agentpad works beside it until it exits.
	r := exec.Command(argv[0], append(argv[1:], docPath)...)
	// The chat reads best a little smaller than the renderer's default.
	r.Env = append(os.Environ(), "REXPANE_ZOOM="+orDefault(os.Getenv("AGENTPAD_CHAT_ZOOM"), "0.9"))
	r.Stdin, r.Stdout, r.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := r.Start(); err != nil {
		return err
	}
	exited := make(chan error, 1)
	go func() { exited <- r.Wait() }()
	hup := hangups()

	c := &chatLog{byID: map[string]int{}, cwd: dir}
	started := time.Now()
	var agent Agent
	haveAgent, trustAsk := false, false
	lastStamp, lastLook := "", time.Time{}
	sent := 0
	var held []string
	flash := ""
	sendErr := make(chan error, 4)

	refresh := func() bool {
		changed := false
		if st := stampDir(); st != lastStamp {
			lastStamp = st
			a, ok := engineAgent(engine)
			if ok != haveAgent || a.Updated != agent.Updated || a.State != agent.State || a.Activity != agent.Activity {
				changed = true
			}
			agent, haveAgent = a, ok
			if ok && a.Transcript != "" && a.Transcript != c.path {
				*c = chatLog{path: a.Transcript, byID: map[string]int{}, cwd: dir}
				changed = true
			}
		}
		if !haveAgent && time.Since(lastLook) > time.Second {
			lastLook = time.Now()
			out, _ := exec.Command("rex", "capture", "-s", session, "-b", engine).Output()
			if ask := strings.Contains(string(out), "trust this folder"); ask != trustAsk {
				trustAsk, changed = ask, true
			}
		} else if haveAgent && trustAsk {
			trustAsk, changed = false, true
		}
		before := c.users
		if c.read() {
			changed = true
		}
		if c.users > before {
			sent = max(0, sent-(c.users-before))
		}
		return changed
	}

	var queued *queuedSend // a suggestion on its way
	status := func() (string, string) {
		switch {
		case queued != nil:
			return "Sending “" + cutBytes(queued.Text, 60) + "” · Esc undoes", "accent"
		case flash != "":
			return flash, "warning"
		case trustAsk:
			return "Claude Code hasn't worked in this folder before. Trust it? Ctrl+Y trusts it · Ctrl+O to look first", "warning"
		case !haveAgent && time.Since(started) > 12*time.Second:
			return "Claude Code hasn't started here. It may be asking something: Ctrl+O shows it", "warning"
		case !haveAgent:
			return "Starting Claude Code…", "accent"
		case agent.State == stWaiting:
			return "Needs you: " + orDefault(agent.Activity, "a permission"), "attention"
		case agent.State == stWorking || sent > 0:
			what := orDefault(agent.Activity, "Thinking")
			el := time.Since(agent.Started)
			if sent > 0 && agent.State != stWorking {
				what, el = "Sending", 0
			}
			if el > 2*time.Second {
				what += " · " + shortDur(el)
			}
			return what + " · Esc interrupts", "accent"
		}
		return "", "muted"
	}

	lastDoc := ""
	publish := func() {
		st, tone := status()
		busy := haveAgent && (agent.State == stWorking || agent.State == stWaiting || sent > 0)
		msgs := chatMessages(c)
		sid := ""
		if haveAgent {
			sid = agent.SessionID
		}
		meta := chatMeta(sid, c.mode, host)
		meta["ctxLabel"] = "ctx"
		card := chatCard(agent, haveAgent)
		if card != nil {
			msgs = append(msgs, cardMessage(card))
		}
		sugs := surfaceSuggestions(card)
		vals := map[string]any{"meta": meta, "messages": msgs, "status": st, "statusTone": tone, "hasStatus": st != "",
			"busy": busy, "trustAsk": trustAsk, "suggestions": sugs, "hasSugs": len(sugs) > 0 && !busy && queued == nil,
			"queued": queued != nil}
		key, _ := json.Marshal(vals)
		if string(key) == lastDoc {
			return
		}
		lastDoc = string(key)
		withSurface(id, func(d any) (any, error) {
			m, _ := d.(map[string]any)
			if m == nil {
				m = map[string]any{}
			}
			for k, v := range vals {
				m[k] = v
			}
			return m, nil
		})
	}

	send := func(text string) {
		text = strings.TrimSpace(text)
		if text == "" {
			return
		}
		if !haveAgent {
			flash = "Claude Code isn't ready yet"
			return
		}
		flash = ""
		if agent.State == stWaiting || trustAsk {
			held = append(held, text)
			flash = "Claude Code is asking you something: this sends once it's answered"
			return
		}
		sent++
		go func() { sendErr <- sendPrompt(session, engine, text) }()
	}

	act := func(name string, ctx map[string]any) {
		switch name {
		case "send":
			t, _ := ctx["text"].(string)
			send(t)
		case "suggest":
			i, _ := ctx["index"].(float64)
			if !haveAgent {
				return
			}
			q, err := queueSuggestion(agent.SessionID, int(i), time.Now())
			if err != nil {
				flash = err.Error()
				return
			}
			flash, queued = "", &q
		case "undo":
			queued = nil
		case "stop":
			if queued != nil {
				queued = nil
				return
			}
			if agent.State == stWorking || agent.State == stWaiting || sent > 0 {
				go sendKey(session, engine, "escape")
				flash = "Interrupting…"
			}
		case "mode":
			if haveAgent && agent.State != stWaiting {
				go sendKey(session, engine, "shift+tab")
			}
		case "trust":
			if trustAsk {
				go func() {
					sendKey(session, engine, "down")
					time.Sleep(150 * time.Millisecond)
					sendKey(session, engine, "enter")
				}()
				trustAsk, flash = false, "Trusted. Starting Claude Code…"
			}
		}
	}

	var evOff int64
	readEvents := func() {
		f, err := os.Open(liveSurfaceEventsPath(id))
		if err != nil {
			return
		}
		defer f.Close()
		f.Seek(evOff, io.SeekStart)
		r := bufio.NewReader(f)
		for {
			line, err := r.ReadBytes('\n')
			if err != nil {
				return // a partial line is read again next time
			}
			evOff += int64(len(line))
			var ev struct {
				Action struct {
					Name    string         `json:"name"`
					Context map[string]any `json:"context"`
				} `json:"action"`
			}
			if json.Unmarshal(line, &ev) == nil && ev.Action.Name != "" {
				logf("chat surface %s: %s", id, ev.Action.Name)
				act(ev.Action.Name, ev.Action.Context)
			}
		}
	}

	refresh()
	publish()
	tick := time.NewTicker(150 * time.Millisecond)
	defer tick.Stop()
	flashAt := time.Time{}
	lastFlash := ""
	for {
		select {
		case err := <-exited:
			// Ctrl+D or q in the renderer. If the pane is closing instead,
			// a hangup arrives with it: end the engine without waiting.
			select {
			case <-hup:
				stop(false)
			case <-time.After(100 * time.Millisecond):
			}
			logf("chat surface %s closed (%v)", id, err)
			return nil
		case sig := <-hup:
			logf("chat surface %s closed by %v", id, sig)
			stop(false)
			r.Process.Kill()
			return nil
		case <-gone:
			logf("chat surface %s closed: Claude Code quit", id)
			r.Process.Signal(syscall.SIGTERM)
			<-exited
			return nil
		case err := <-sendErr:
			if err != nil {
				flash, sent = "Couldn't reach Claude Code: "+err.Error(), 0
			}
		case <-tick.C:
			readEvents()
			refresh()
			if queued != nil && queued.due(time.Now()) {
				q := *queued
				queued = nil
				// Checked again now: still idle, on the same turn.
				if c, ok := loadCard(q.Session); !ok || !c.Turn.Equal(q.Turn) {
					flash = "Not sent: it has moved on"
				} else if a, ok := loadAgent(q.Session); !ok || canSend(a) != nil {
					flash = "Not sent: it isn't waiting for you now"
				} else {
					send(q.Text)
				}
			}
			if len(held) > 0 && haveAgent && agent.State != stWaiting && !trustAsk {
				next := held[0]
				held = held[1:]
				flash = ""
				send(next)
			}
			if flash != lastFlash {
				lastFlash, flashAt = flash, time.Now()
			}
			if flash != "" && time.Since(flashAt) > 6*time.Second && !strings.HasPrefix(flash, "Claude Code is asking") {
				flash = ""
			}
			publish()
		}
	}
}

// chatSurfaceDoc is the chat document for a transcript file, as the chat
// would show it with Claude idle.
func chatSurfaceDoc(transcript string) surfaceDoc {
	c := &chatLog{path: transcript, byID: map[string]int{}}
	c.read()
	project := filepath.Base(orDefault(c.cwd, "."))
	return surfaceDoc{Surface: 2, ID: "chat-demo", Title: "Claude Code · " + project,
		Why: "A conversation with Claude Code in " + project + ".", MadeBy: map[string]string{"agent": "agentpad"},
		Data: map[string]any{"meta": chatMeta("", c.mode, computerName()), "title": "Claude Code · " + project, "messages": chatMessages(c), "draft": "",
			"status": "", "statusTone": "muted", "hasStatus": false, "busy": false, "trustAsk": false},
		View: chatSurfaceView(),
		Actions: map[string]surfaceAction{"send": {Label: "Send"}, "stop": {Label: "Stop"},
			"trust": {Label: "Trust this folder"}}}
}

// chatMeta is the block under the composer, from what Claude Code tells its
// status line (claude-statusline keeps a copy per session) and the
// transcript: model and effort, this machine, the context used, the
// session's and week's limits, and the permission mode.
func chatMeta(sessionID, mode, host string) map[string]any {
	m := map[string]any{"host": host, "model": "", "effort": "", "hasCtx": false, "hasLimits": false,
		"ctx": 0.0, "ctxPct": "", "ctxTokens": "", "ctxTone": "success", "limits": ""}
	var st struct {
		Model struct {
			Name string `json:"display_name"`
		} `json:"model"`
		Effort struct {
			Level string `json:"level"`
		} `json:"effort"`
		Ctx struct {
			Used float64 `json:"total_input_tokens"`
			Size float64 `json:"context_window_size"`
		} `json:"context_window"`
		Limits struct {
			Five *struct {
				Used float64 `json:"used_percentage"`
			} `json:"five_hour"`
			Seven *struct {
				Used float64 `json:"used_percentage"`
			} `json:"seven_day"`
		} `json:"rate_limits"`
	}
	if sessionID != "" {
		cache := os.Getenv("XDG_CACHE_HOME")
		if cache == "" {
			home, _ := os.UserHomeDir()
			cache = filepath.Join(home, ".cache")
		}
		if raw, err := os.ReadFile(filepath.Join(cache, "claude-statusline.d", safeName(sessionID)+".json")); err == nil {
			json.Unmarshal(raw, &st)
		}
	}
	m["model"] = orDefault(st.Model.Name, "Claude")
	if st.Effort.Level != "" {
		m["effort"] = "· " + strings.ToUpper(st.Effort.Level[:1]) + st.Effort.Level[1:]
	}
	if st.Ctx.Size > 0 {
		f := min(1, st.Ctx.Used/st.Ctx.Size)
		tone := "success"
		switch {
		case f >= 0.9:
			tone = "error"
		case f >= 0.8:
			tone = "warning"
		}
		m["hasCtx"], m["ctx"], m["ctxTone"] = true, f, tone
		m["ctxPct"] = fmt.Sprintf("%d%%", int(f*100+0.5))
		m["ctxTokens"] = tokenCount(st.Ctx.Used) + "/" + tokenCount(st.Ctx.Size)
	}
	var lim []string
	if st.Limits.Five != nil {
		lim = append(lim, fmt.Sprintf("Session %d%%", int(st.Limits.Five.Used+0.5)))
	}
	if st.Limits.Seven != nil {
		lim = append(lim, fmt.Sprintf("Weekly %d%%", int(st.Limits.Seven.Used+0.5)))
	}
	m["limits"], m["hasLimits"] = strings.Join(lim, " · "), len(lim) > 0
	names := map[string]string{"auto": "auto mode on", "acceptEdits": "accept edits on", "plan": "plan mode on",
		"bypassPermissions": "bypass permissions on"}
	m["mode"], m["hasMode"] = "▸▸ "+names[mode], names[mode] != ""
	return m
}

// tokenCount is 268k, 1M, 950.
func tokenCount(n float64) string {
	switch {
	case n >= 1e6:
		s := fmt.Sprintf("%.1f", n/1e6)
		return strings.TrimSuffix(s, ".0") + "M"
	case n >= 1e3:
		return fmt.Sprintf("%dk", int(n/1e3+0.5))
	}
	return fmt.Sprintf("%d", int(n))
}

// computerName is this Mac's name as people know it ("Amy's Mac mini").
func computerName() string {
	if out, err := exec.Command("scutil", "--get", "ComputerName").Output(); err == nil {
		if s := strings.TrimSpace(string(out)); s != "" {
			return s
		}
	}
	h, _ := os.Hostname()
	return strings.Split(h, ".")[0]
}

// chatMetaView is the block's components, under the composer.
func chatMetaView() []map[string]any {
	t := func(id, text string, extra map[string]any) map[string]any {
		m := map[string]any{"id": id, "component": "Text", "variant": "caption", "tone": "muted", "text": path(text)}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}
	return []map[string]any{
		{"id": "meta", "component": "Column", "gap": 3, "children": []string{"meta-1", "meta-2", "meta-3"}},
		// The ✱ stands on its own so the machine's name can start under the model's: a ghost
		// ✱ (room, no ink) goes before it, as Claude Code's own status line indents it.
		{"id": "meta-1", "component": "Row", "children": []string{"meta-name", "meta-effort", "meta-ctx", "meta-bar", "meta-pct", "meta-tokens"}},
		{"id": "meta-name", "component": "Row", "gap": 4, "fit": true, "children": []string{"meta-star", "meta-model"}},
		{"id": "meta-star", "component": "Text", "variant": "label", "tone": "attention", "text": "✱"},
		t("meta-model", "/meta/model", map[string]any{"tone": "attention", "variant": "label"}),
		t("meta-effort", "/meta/effort", nil),
		t("meta-ctx", "/meta/ctxLabel", map[string]any{"align": "end", "visible": path("/meta/hasCtx")}),
		{"id": "meta-bar", "component": "Meter", "value": path("/meta/ctx"), "tone": path("/meta/ctxTone"), "visible": path("/meta/hasCtx")},
		t("meta-pct", "/meta/ctxPct", map[string]any{"tone": path("/meta/ctxTone"), "variant": "label", "visible": path("/meta/hasCtx")}),
		t("meta-tokens", "/meta/ctxTokens", map[string]any{"visible": path("/meta/hasCtx")}),
		{"id": "meta-2", "component": "Row", "children": []string{"meta-hostname", "meta-limits"}},
		{"id": "meta-hostname", "component": "Row", "gap": 4, "fit": true, "children": []string{"meta-indent", "meta-host"}},
		{"id": "meta-indent", "component": "Text", "variant": "label", "ghost": true, "text": "✱"},
		t("meta-host", "/meta/host", nil),
		t("meta-limits", "/meta/limits", map[string]any{"align": "end", "visible": path("/meta/hasLimits")}),
		// Shift+Tab cycles Claude Code's mode, as in its own terminal; the line shows the mode.
		{"id": "meta-3", "component": "Button", "variant": "plain", "key": "shift+tab", "child": "meta-mode",
			"action": map[string]any{"event": map[string]any{"name": "mode"}}},
		{"id": "meta-mode", "component": "Row", "visible": path("/meta/hasMode"), "children": []string{"meta-mode-text", "meta-mode-hint"}},
		t("meta-mode-text", "/meta/mode", map[string]any{"tone": "warning", "variant": "label"}),
		{"id": "meta-mode-hint", "component": "Text", "variant": "caption", "tone": "muted", "text": "(shift+tab to cycle)"},
	}
}
