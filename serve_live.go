package main

// Live Activities: Gadwall's Lock Screen and Dynamic Island view of your agents,
// for devices that turned it on in Gadwall's settings. Each agent's name and
// state go through Apple's push service, never commands or files.
//
// With it on, the bridge starts an activity (push-to-start) when an agent
// gets busy, updates it when an agent's state changes, and ends it once
// everything has been idle for a while.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

// liveRow and liveState are the activity's content state; their JSON must
// match NodActivityAttributes.ContentState in NodKit.
type liveRow struct {
	Name  string `json:"name"`
	State string `json:"state"` // needs, working, idle
}

type liveState struct {
	Agents  []liveRow `json:"agents"`
	Needs   int       `json:"needs"`
	Working int       `json:"working"`
}

const (
	liveRows     = 6                // most agents an activity lists
	liveIdleEnd  = 15 * time.Minute // all idle this long: the activity ends
	liveStartGap = 2 * time.Minute  // between tries, when a push-to-start doesn't go through
	liveMaxAge   = 8 * time.Hour    // iOS ends an activity by itself after this long
)

// mayStart reports whether the device can have no activity showing. A start
// that went through counts as showing until the bridge ends it or iOS does:
// its token can be late, or never come (the phone is off Tailscale, or Gadwall
// was force-quit), and starting again then stacks a second one on the Lock
// Screen.
func (d device) mayStart(now time.Time) bool {
	return d.LiveToken == "" && d.LiveStart != "" && now.Sub(d.LiveStarted) >= liveMaxAge
}

// liveStateOf names each agent by its Rex session's label when it has one,
// since several agents in one folder would otherwise share a name.
func liveStateOf(snap apiSnapshot, labels map[string]string) liveState {
	var st liveState
	rank := map[string]int{"needs": 0, "working": 1, "idle": 2}
	for _, a := range snap.Agents {
		if a.State == stEnded {
			continue
		}
		name := labels[a.RexSession]
		if name == "" {
			name = a.Project
		}
		row := liveRow{Name: clip(name, 24), State: "idle"}
		switch {
		case a.NeedsYou:
			row.State = "needs"
			st.Needs++
		case a.State == stWorking:
			row.State = "working"
			st.Working++
		}
		st.Agents = append(st.Agents, row)
	}
	sort.SliceStable(st.Agents, func(i, j int) bool { return rank[st.Agents[i].State] < rank[st.Agents[j].State] })
	if len(st.Agents) > liveRows {
		st.Agents = st.Agents[:liveRows]
	}
	return st
}

func (st liveState) busy() bool { return st.Needs+st.Working > 0 }

// liveTracker is what the bridge last did for each device's activity.
type liveTracker struct {
	mu        sync.Mutex
	sent      map[string]string    // device -> content state last sent
	started   map[string]time.Time // device -> last push-to-start
	idleSince time.Time

	labelMu  sync.Mutex
	labels   map[string]string // Rex session -> label
	labelsAt time.Time
}

func newLiveTracker() *liveTracker {
	return &liveTracker{sent: map[string]string{}, started: map[string]time.Time{}}
}

// liveTick runs every few seconds: start, update or end each device's activity.
func (s *server) liveTick() {
	ap, ok := s.pusher.(*apnsDirect)
	if !ok {
		return
	}
	s.mu.Lock()
	snap := s.snap
	s.mu.Unlock()
	st := liveStateOf(snap, s.live.labelsFor(snap))
	data, _ := json.Marshal(st)
	now := time.Now()

	t := s.live
	if !t.mu.TryLock() { // the last tick is still sending
		return
	}
	defer t.mu.Unlock()
	if st.busy() {
		t.idleSince = time.Time{}
	} else if t.idleSince.IsZero() {
		t.idleSince = now
	}
	idleLong := !st.busy() && now.Sub(t.idleSince) > liveIdleEnd

	for _, d := range loadDevices() {
		if !d.LiveOn {
			continue
		}
		switch {
		case d.LiveToken != "" && idleLong:
			s.liveSend(ap, d, d.LiveToken, map[string]any{
				"timestamp": now.Unix(), "event": "end", "content-state": st,
				"dismissal-date": now.Add(time.Minute).Unix(),
			}, 5)
			setLive(d.ID, func(x *device) { x.LiveToken, x.LiveStarted = "", time.Time{} })
			delete(t.sent, d.ID)
		case d.LiveToken != "" && t.sent[d.ID] != string(data):
			prio := 5
			if st.Needs > 0 {
				prio = 10
			}
			payload := map[string]any{"timestamp": now.Unix(), "event": "update", "content-state": st}
			if st.Needs > 0 && !hasNeeds(t.sent[d.ID]) {
				payload["alert"] = map[string]string{"title": "Needs you", "body": "An agent needs you"}
			}
			if s.liveSend(ap, d, d.LiveToken, payload, prio) {
				t.sent[d.ID] = string(data)
			}
		case d.mayStart(now) && st.busy() && now.Sub(t.started[d.ID]) > liveStartGap:
			t.started[d.ID] = now
			if s.liveSend(ap, d, d.LiveStart, map[string]any{
				"timestamp": now.Unix(), "event": "start", "content-state": st,
				"attributes-type": "NodActivityAttributes",
				"attributes":      map[string]string{"host": snap.Host},
				"alert":           map[string]string{"title": "Agents at work", "body": "Following your agents on " + snap.Host},
			}, 10) {
				setLive(d.ID, func(x *device) { x.LiveStarted = now })
				t.sent[d.ID] = string(data)
			}
		}
	}
}

func hasNeeds(sent string) bool {
	var st liveState
	return json.Unmarshal([]byte(sent), &st) == nil && st.Needs > 0
}

func setLive(id string, change func(*device)) {
	changeDevices(func(list []device) []device {
		for i := range list {
			if list[i].ID == id {
				change(&list[i])
			}
		}
		return list
	})
}

// liveSend sends one Live Activity push; a token Apple says is gone is forgotten.
func (s *server) liveSend(p *apnsDirect, d device, token string, aps map[string]any, prio int) bool {
	err := p.pushLive(d.APNsEnv, token, map[string]any{"aps": aps}, prio)
	if err == nil {
		return true
	}
	logf("serve: live activity push to %s: %v", d.Name, err)
	if _, gone := err.(pushGone); gone {
		setLive(d.ID, func(x *device) {
			if x.LiveToken == token {
				x.LiveToken = ""
			}
			if x.LiveStart == token {
				x.LiveStart = ""
			}
		})
	}
	return false
}

func (p *apnsDirect) pushLive(env, token string, payload any, prio int) error {
	host := "https://api.push.apple.com"
	if env != "production" {
		host = "https://api.sandbox.push.apple.com"
	}
	body, _ := json.Marshal(payload)
	jwt, err := p.token()
	if err != nil {
		return err
	}
	req, _ := http.NewRequest("POST", host+"/3/device/"+token, bytes.NewReader(body))
	req.Header.Set("authorization", "bearer "+jwt)
	req.Header.Set("apns-topic", p.cfg.Topic+".push-type.liveactivity")
	req.Header.Set("apns-push-type", "liveactivity")
	req.Header.Set("apns-priority", fmt.Sprint(prio))
	resp, err := p.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == 200 {
		return nil
	}
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	var why struct {
		Reason string `json:"reason"`
	}
	json.Unmarshal(msg, &why)
	if resp.StatusCode == 410 || why.Reason == "BadDeviceToken" || why.Reason == "Unregistered" || why.Reason == "ExpiredToken" {
		return pushGone{why.Reason}
	}
	return fmt.Errorf("apns %d %s", resp.StatusCode, why.Reason)
}

// handleLive turns Live Activities on or off for the device, and takes its
// push-to-start token and its current activity's token as Gadwall gets them.
func (s *server) handleLive(w http.ResponseWriter, r *http.Request, d device) {
	var in struct {
		Enabled       *bool  `json:"enabled"`
		StartToken    string `json:"start_token"`
		ActivityToken string `json:"activity_token"`
	}
	if json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&in) != nil ||
		!hexToken(in.StartToken) || !hexToken(in.ActivityToken) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad live activity registration"})
		return
	}
	if d.ID == localDeviceID {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Live Activities are for paired devices"})
		return
	}
	var old device
	now := time.Now()
	setLive(d.ID, func(x *device) {
		old = *x
		if in.Enabled != nil {
			x.LiveStarted = time.Time{} // Gadwall ends its activities when turned off
			x.LiveOn = *in.Enabled
			if !x.LiveOn {
				x.LiveStart, x.LiveToken = "", ""
			}
		}
		if in.StartToken != "" {
			x.LiveStart = in.StartToken
		}
		if in.ActivityToken != "" {
			x.LiveToken = in.ActivityToken
			if now.Sub(x.LiveStarted) >= liveMaxAge {
				x.LiveStarted = now // Gadwall started this one itself
			}
		}
	})
	s.live.mu.Lock()
	if in.ActivityToken != "" && in.ActivityToken != old.LiveToken {
		delete(s.live.sent, d.ID) // a new activity: bring it up to date
	}
	s.live.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "push_ready": s.pusher != nil})
}

// hexToken accepts an empty token or an APNs-looking hex one.
func hexToken(t string) bool {
	if t == "" {
		return true
	}
	if len(t) < 32 || len(t) > 400 {
		return false
	}
	for _, c := range t {
		if !('0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F') {
			return false
		}
	}
	return true
}

// labelsFor maps Rex session IDs to their labels, asking each Rex server the
// agents run on at most every 30 seconds.
func (t *liveTracker) labelsFor(snap apiSnapshot) map[string]string {
	t.labelMu.Lock()
	defer t.labelMu.Unlock()
	if t.labels != nil && time.Since(t.labelsAt) < 30*time.Second {
		return t.labels
	}
	labels := map[string]string{}
	asked := map[string]bool{}
	for _, a := range snap.Agents {
		if a.RexSession == "" || asked[a.RexServer] {
			continue
		}
		asked[a.RexServer] = true
		var res struct {
			Sessions []struct {
				ID    string `json:"session_id"`
				Label string `json:"label"`
			} `json:"sessions"`
		}
		if rexAPI(a.RexServer, "session.list", map[string]any{}, &res) != nil {
			continue
		}
		for _, x := range res.Sessions {
			labels[x.ID] = strings.TrimSpace(x.Label)
		}
	}
	t.labels, t.labelsAt = labels, time.Now()
	return labels
}
