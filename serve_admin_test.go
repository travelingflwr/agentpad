package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSettingsFileAndEnv(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("AGENTPAD_CARDS", "")
	if err := saveSettings(map[string]string{"cards": "local", "theme": "dark"}); err != nil {
		t.Fatal(err)
	}
	file := loadSettingsFile()
	if got := fromFile(file, "AGENTPAD_CARDS"); got != "local" {
		t.Errorf("cards from the file: %q", got)
	}
	if err := saveSettings(map[string]string{"cards": "sometimes"}); err == nil {
		t.Error("a value that isn't allowed was saved")
	}
	if err := saveSettings(map[string]string{"nope": "x"}); err == nil {
		t.Error("an unknown setting was saved")
	}
	// The default comes out of the file.
	saveSettings(map[string]string{"theme": "auto"})
	if _, ok := loadSettingsFile()["theme"]; ok {
		t.Error("the default stayed in the file")
	}
	// An environment variable wins, and says so.
	t.Setenv("AGENTPAD_CARDS", "off")
	for _, s := range currentSettings() {
		if s.Key == "cards" && (s.Value != "off" || !s.FromEnv) {
			t.Errorf("cards with the variable set: %+v", s)
		}
	}
}

func TestAdminIsLocalOnly(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	s := &server{subs: map[chan []byte]bool{}, known: map[string]bool{}, pushed: map[string]bool{}, fails: map[string][]time.Time{}}
	// A paired phone.
	_, tok, err := addDeviceForTest("phone")
	if err != nil {
		t.Fatal(err)
	}
	h := s.local(s.handleSaveSettings)
	r := httptest.NewRequest("PUT", "/v1/settings", bytes.NewReader([]byte(`{"cards":"off"}`)))
	r.Header.Set("Authorization", "Bearer "+tok)
	w := httptest.NewRecorder()
	h(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatalf("phone: got %d", w.Code)
	}
	// The local token, from loopback.
	ltok := "local-test-token"
	s.localHash = hashToken(ltok)
	r = httptest.NewRequest("PUT", "/v1/settings", bytes.NewReader([]byte(`{"cards":"off"}`)))
	r.RemoteAddr = "127.0.0.1:5555"
	r.Header.Set("Authorization", "Bearer "+ltok)
	w = httptest.NewRecorder()
	h(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("local: got %d %s", w.Code, w.Body)
	}
	var out struct {
		Settings []apiSetting `json:"settings"`
	}
	json.Unmarshal(w.Body.Bytes(), &out)
	for _, st := range out.Settings {
		if st.Key == "cards" && st.Value != "off" {
			t.Errorf("cards after saving: %q", st.Value)
		}
	}
	if !strings.Contains(w.Body.String(), `"label"`) {
		t.Error("settings came back without their labels")
	}
}

// addDeviceForTest pairs a device the way the pairing endpoint does.
func addDeviceForTest(name string) (device, string, error) {
	tok := randomToken(32)
	d := device{ID: newID(), Name: name, TokenHash: hashToken(tok)}
	return d, tok, saveDevices(append(loadDevices(), d))
}
