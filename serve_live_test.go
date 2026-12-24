package main

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestLiveStateOf(t *testing.T) {
	snap := apiSnapshot{Agents: []apiAgent{
		{Project: "idle-one", State: stIdle},
		{Project: "gone", State: stEnded},
		{Project: "busy", State: stWorking, Activity: "Running go test ./secret/..."},
		{Project: "asks", State: stWaiting, NeedsYou: true},
	}}
	st := liveStateOf(snap, nil)
	if st.Needs != 1 || st.Working != 1 || len(st.Agents) != 3 {
		t.Fatalf("got %+v", st)
	}
	if st.Agents[0].Name != "asks" || st.Agents[0].State != "needs" || st.Agents[2].State != "idle" {
		t.Fatalf("order: %+v", st.Agents)
	}
	// Only names and states go through Apple: never what an agent is doing.
	data, _ := json.Marshal(st)
	if strings.Contains(string(data), "secret") || strings.Contains(string(data), "Running") {
		t.Fatalf("activity text leaked into the live state: %s", data)
	}
}

func TestLiveStateUsesSessionLabels(t *testing.T) {
	snap := apiSnapshot{Agents: []apiAgent{
		{Project: "amyde", RexSession: "s1", State: stWorking},
		{Project: "amyde", RexSession: "s2", State: stIdle},
		{Project: "amyde", State: stIdle},
	}}
	st := liveStateOf(snap, map[string]string{"s1": "fix-nod-names", "s2": ""})
	got := []string{st.Agents[0].Name, st.Agents[1].Name, st.Agents[2].Name}
	if got[0] != "fix-nod-names" || got[1] != "amyde" || got[2] != "amyde" {
		t.Fatalf("names: %v", got)
	}
}

func TestLiveStateCapsRows(t *testing.T) {
	var snap apiSnapshot
	for i := 0; i < 10; i++ {
		snap.Agents = append(snap.Agents, apiAgent{Project: "p", State: stIdle})
	}
	if n := len(liveStateOf(snap, nil).Agents); n != liveRows {
		t.Fatalf("%d rows, want %d", n, liveRows)
	}
}

func TestHexToken(t *testing.T) {
	if !hexToken("") || !hexToken(strings.Repeat("ab", 32)) || hexToken("zz"+strings.Repeat("a", 40)) || hexToken("abc") {
		t.Fatal("hexToken")
	}
}

type fakeAPNs struct{ events []string }

func (f *fakeAPNs) RoundTrip(r *http.Request) (*http.Response, error) {
	var in struct {
		APS struct {
			Event string `json:"event"`
		} `json:"aps"`
	}
	json.NewDecoder(r.Body).Decode(&in)
	f.events = append(f.events, in.APS.Event)
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("")), Header: http.Header{}}, nil
}

// A phone that never hands over its activity's token gets one activity, not a
// new one every liveStartGap, even when the bridge restarts.
func TestLiveStartsDoNotStack(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	if err := saveDevices([]device{{ID: "d1", LiveOn: true, LiveStart: strings.Repeat("ab", 32)}}); err != nil {
		t.Fatal(err)
	}
	apns := &fakeAPNs{}
	s := &server{
		live:   newLiveTracker(),
		pusher: &apnsDirect{client: &http.Client{Transport: apns}, jwt: "x", jwtMade: time.Now()},
		snap:   apiSnapshot{Agents: []apiAgent{{Project: "p", State: stWorking}}},
	}
	want := func(when, events string) {
		t.Helper()
		s.liveTick()
		if got := strings.Join(apns.events, " "); got != events {
			t.Fatalf("%s: sent %q, want %q", when, got, events)
		}
	}
	want("busy", "start")
	s.live.started["d1"] = time.Now().Add(-time.Hour)
	want("no token an hour later", "start")
	s.live = newLiveTracker()
	want("bridge restarted", "start")

	// The token arrives late: update that activity, then end it once idle.
	setLive("d1", func(x *device) { x.LiveToken = strings.Repeat("cd", 32) })
	want("token arrived", "start update")
	s.snap.Agents[0].State = stIdle
	s.live.idleSince = time.Now().Add(-time.Hour)
	want("idle a while", "start update end")

	// The bridge ended it, so the next busy spell starts another.
	s.snap.Agents[0].State = stWorking
	want("busy again", "start update end start")

	// iOS has ended the last one by itself.
	setLive("d1", func(x *device) { x.LiveStarted = time.Now().Add(-liveMaxAge) })
	s.live.started = map[string]time.Time{}
	want("eight hours on", "start update end start start")
}
