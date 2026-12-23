package main

// POST /v1/agents/{session}/send: Gadwall sends a message to an agent, which
// agentpad types into its pane as you would.
//
// Any paired device can send one of the turn card's suggestions, by number,
// while the agent is idle on that card's turn. Only a device trusted on the
// Mac (agentpad serve trust) can send text of its own; a working agent
// takes it as Claude Code takes typing, after the current step. An app on
// this machine can too: whatever can read the local token could already run
// `rex send`. That's for messages only; it can't start an agent. Nothing
// starting with "!" goes from a phone: that runs a shell command without
// Claude Code asking anyone. The log says who sent what kind of message
// where, and how long it was, never the words.

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"
)

const maxSendText = 10000

type sendBody struct {
	Suggestion *int   `json:"suggestion,omitempty"`
	Turn       string `json:"turn,omitempty"` // the card's turn the suggestion is from
	Text       string `json:"text,omitempty"`
}

func mayType(d device) bool { return d.CanType || d.ID == localDeviceID }

func (s *server) handleSend(w http.ResponseWriter, r *http.Request, d device) {
	id := r.PathValue("session")
	var in sendBody
	if safeName(id) != id || json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in) != nil ||
		(in.Suggestion == nil) == (in.Text == "") {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Send a suggestion or a message"})
		return
	}
	entry := map[string]any{"event": "send", "device_id": d.ID, "device": d.Name, "addr": clientAddr(r), "session": id}
	reply := func(code int, outcome, msg string) {
		entry["outcome"] = outcome
		logRemote(entry)
		if code == http.StatusOK {
			writeJSON(w, code, map[string]any{"ok": true})
		} else {
			writeJSON(w, code, map[string]string{"error": msg})
		}
	}
	a, ok := loadAgent(id)
	if !ok {
		reply(http.StatusNotFound, "gone", "That agent has gone")
		return
	}
	entry["project"] = a.Project()

	text := ""
	if in.Suggestion != nil {
		entry["kind"] = "suggestion"
		c, ok := loadCard(id)
		i := *in.Suggestion
		if !ok || i < 0 || i >= len(c.Suggestions) {
			reply(http.StatusConflict, "gone", "No suggestion to send")
			return
		}
		if in.Turn != "" {
			if t, err := time.Parse(time.RFC3339Nano, in.Turn); err != nil || !t.Equal(c.Turn) {
				reply(http.StatusConflict, "moved on", "Not sent: it has moved on")
				return
			}
		}
		if err := canSend(a); err != nil {
			reply(http.StatusConflict, "busy", err.Error())
			return
		}
		text = suggestionText(c.Suggestions[i])
	} else {
		entry["kind"] = "text"
		if !mayType(d) {
			reply(http.StatusForbidden, "not trusted",
				"This device can send suggestions only. To let it type, run on your Mac: agentpad serve trust "+d.ID)
			return
		}
		text = strings.TrimSpace(in.Text)
		switch {
		case text == "":
			reply(http.StatusBadRequest, "empty", "Nothing to send")
			return
		case len(text) > maxSendText:
			reply(http.StatusBadRequest, "too long", "That's too long to send from here")
			return
		}
		switch {
		case a.State == stWaiting:
			reply(http.StatusConflict, "busy", "It's asking you something first")
			return
		case a.State == stEnded && !a.Owned, a.State == "":
			reply(http.StatusConflict, "gone", "That session has ended")
			return
		case !a.Owned && (a.RexSession == "" || a.RexBlock == ""):
			reply(http.StatusConflict, "gone", "That session isn't in Rex")
			return
		}
	}
	entry["chars"] = len([]rune(text))
	if strings.HasPrefix(text, "!") {
		reply(http.StatusBadRequest, "shell", "Shell commands (!) can't be sent from a phone")
		return
	}
	if a.Owned {
		entry["owned"] = true
		if _, err := s.owned.send(s, a, text); err != nil {
			reply(http.StatusBadGateway, "failed", "Couldn't reach the agent: "+err.Error())
			return
		}
		reply(http.StatusOK, "sent", "")
		go s.refresh()
		return
	}
	if err := typeIntoPane(a.RexSession, a.RexBlock, text); err != nil {
		reply(http.StatusBadGateway, "failed", "Couldn't reach the agent: "+err.Error())
		return
	}
	reply(http.StatusOK, "sent", "")
}
