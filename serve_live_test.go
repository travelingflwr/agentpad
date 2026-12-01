package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestLiveStateOf(t *testing.T) {
	snap := apiSnapshot{Agents: []apiAgent{
		{Project: "idle-one", State: stIdle},
		{Project: "gone", State: stEnded},
		{Project: "busy", State: stWorking, Activity: "Running go test ./secret/..."},
		{Project: "asks", State: stWaiting, NeedsYou: true},
	}}
	st := liveStateOf(snap)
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

func TestLiveStateCapsRows(t *testing.T) {
	var snap apiSnapshot
	for i := 0; i < 10; i++ {
		snap.Agents = append(snap.Agents, apiAgent{Project: "p", State: stIdle})
	}
	if n := len(liveStateOf(snap).Agents); n != liveRows {
		t.Fatalf("%d rows, want %d", n, liveRows)
	}
}

func TestHexToken(t *testing.T) {
	if !hexToken("") || !hexToken(strings.Repeat("ab", 32)) || hexToken("zz"+strings.Repeat("a", 40)) || hexToken("abc") {
		t.Fatal("hexToken")
	}
}
