package main

// POST /v1/agents/{session}/interrupt: stop what a working agent is doing,
// as Esc does in Claude Code. Any paired device can: stopping never runs
// anything. Only a working agent is interrupted, since Esc in its pane at
// another time would clear what you're typing or turn down its prompt.
//
// Claude Code runs no Stop hook after an interruption, so the bridge marks
// the agent idle itself once the interruption shows: in the transcript for
// an agent in a pane, from its engine for an owned one.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"time"
)

func (s *server) handleInterrupt(w http.ResponseWriter, r *http.Request, d device) {
	id := r.PathValue("session")
	entry := map[string]any{"event": "interrupt", "device_id": d.ID, "device": d.Name, "addr": clientAddr(r), "session": id}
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
	if safeName(id) != id || !ok {
		reply(http.StatusNotFound, "gone", "That agent has gone")
		return
	}
	entry["project"] = a.Project()
	if a.State != stWorking {
		reply(http.StatusConflict, "not working", "It isn't working on anything")
		return
	}
	if a.Owned {
		if err := s.owned.interrupt(id); err != nil {
			reply(http.StatusConflict, "failed", err.Error())
			return
		}
		reply(http.StatusOK, "interrupted", "")
		return
	}
	if a.RexSession == "" || a.RexBlock == "" {
		reply(http.StatusConflict, "gone", "That session isn't in Rex")
		return
	}
	sent := time.Now()
	if err := pressEsc(a.RexSession, a.RexBlock); err != nil {
		reply(http.StatusBadGateway, "failed", "Couldn't reach the agent: "+err.Error())
		return
	}
	reply(http.StatusOK, "interrupted", "")
	go func() {
		for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(250 * time.Millisecond) {
			if interruptedSince(a.Transcript, sent.Add(-time.Second)) {
				markInterrupted(id)
				s.refresh()
				return
			}
		}
	}()
}

// pressEsc is a variable, so tests can stand in for Rex.
var pressEsc = func(session, block string) error {
	sendKey(session, block, "escape")
	return nil
}

// markInterrupted settles an interrupted agent as idle, unless something
// newer has happened since.
func markInterrupted(session string) {
	updateAgent(session, func(a *Agent) {
		if a.State == stWorking {
			a.State, a.Activity = stIdle, ""
			a.Said = "Interrupted"
		}
	})
}

// interruptedSince reports whether the transcript's recent end records an
// interruption at or after t.
func interruptedSince(transcript string, t time.Time) bool {
	f, err := os.Open(transcript)
	if err != nil {
		return false
	}
	defer f.Close()
	if fi, err := f.Stat(); err == nil && fi.Size() > 64<<10 {
		f.Seek(-64<<10, io.SeekEnd)
	}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 8<<20)
	for sc.Scan() {
		line := sc.Bytes()
		if !bytes.Contains(line, []byte("[Request interrupted")) {
			continue
		}
		var e struct {
			Timestamp time.Time `json:"timestamp"`
		}
		if json.Unmarshal(line, &e) == nil && !e.Timestamp.Before(t) {
			return true
		}
	}
	return false
}

// interrupt stops an owned agent's turn.
func (o *ownedSet) interrupt(session string) error {
	o.mu.Lock()
	a := o.agents[session]
	o.mu.Unlock()
	if a == nil {
		return errors.New("It isn't running")
	}
	select {
	case <-a.done:
		return errors.New("It isn't running")
	default:
	}
	return a.e.send(map[string]any{"type": "interrupt"})
}
