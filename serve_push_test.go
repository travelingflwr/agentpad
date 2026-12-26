package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestAPushSaysWhichPairingItIsForAndNoMore(t *testing.T) {
	d := device{ID: "d1a2", Name: "My iPhone", APNsToken: "feed", TokenHash: "cafe", LastAddr: "100.1.2.3"}
	p := pushPayload(d, alert{Title: "Needs you", Body: "An agent needs you in demo", RequestID: "r1", Thread: "needs-you"})
	if p["did"] != "d1a2" || p["rid"] != "r1" {
		t.Fatalf("payload = %v", p)
	}
	data, _ := json.Marshal(p)
	for _, secret := range []string{d.Name, d.APNsToken, d.TokenHash, d.LastAddr} {
		if strings.Contains(string(data), secret) {
			t.Errorf("the push gives away %q: %s", secret, data)
		}
	}
	if p := pushPayload(d, alert{Title: "Test"}); p["did"] != nil || p["rid"] != nil {
		t.Errorf("a push about no request needs no IDs: %v", p)
	}
}
