package main

// Settings: what an app (Gadwall on the Mac) can change, kept in
// settings.json in the config folder. An AGENTPAD_* environment variable
// still wins over the file, so a setting made that way stays as it was.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// settingSpec is one setting: its key in settings.json, the environment
// variable that overrides it, and the values it takes ("" is the default).
type settingSpec struct {
	Key     string   `json:"key"`
	Env     string   `json:"env"`
	Label   string   `json:"label"`
	Help    string   `json:"help"`
	Values  []string `json:"values,omitempty"` // allowed values; empty means free text
	Default string   `json:"default"`
}

var settingSpecs = []settingSpec{
	{Key: "approvals", Env: "AGENTPAD_APPROVALS", Label: "Approval sheets",
		Help:   "Float a sheet for permission requests. Off keeps them in the terminal; the board still works.",
		Values: []string{"on", "off"}, Default: "on"},
	{Key: "questions", Env: "AGENTPAD_QUESTIONS", Label: "Question sheets",
		Help:   "Float a sheet for Claude's questions. Off keeps them in the terminal.",
		Values: []string{"on", "off"}, Default: "on"},
	{Key: "always_float", Env: "AGENTPAD_ALWAYS_FLOAT", Label: "Float over the agent's own pane",
		Help:   "Float the sheet even when you're looking at the agent's pane.",
		Values: []string{"off", "on"}, Default: "off"},
	{Key: "theme", Env: "AGENTPAD_THEME", Label: "Colors",
		Help:   "Follow Rex, or always light or dark.",
		Values: []string{"auto", "light", "dark"}, Default: "auto"},
	{Key: "cards", Env: "AGENTPAD_CARDS", Label: "Turn cards",
		Help:   "On: a model writes each card. Local: from the reply alone, no model call. Off: no cards.",
		Values: []string{"on", "local", "off"}, Default: "on"},
	{Key: "cards_model", Env: "AGENTPAD_CARDS_MODEL", Label: "Card model",
		Help:   "The model that writes turn cards.",
		Values: []string{"haiku", "sonnet", "opus"}, Default: "haiku"},
	{Key: "surfaces", Env: "AGENTPAD_SURFACES", Label: "Live surface sheets (experimental)",
		Help:   "Draw approval sheets from their live surface; anything it can't show whole falls back to the classic sheet.",
		Values: []string{"off", "on"}, Default: "off"},
}

func settingsPath() string { return filepath.Join(configDir(), "settings.json") }

var (
	settingsOnce sync.Once
	settingsFile map[string]string
)

func loadSettingsFile() map[string]string {
	m := map[string]string{}
	if data, err := os.ReadFile(settingsPath()); err == nil {
		json.Unmarshal(data, &m)
	}
	return m
}

// setting is the value of the setting an environment variable names: the
// variable when it's set, else settings.json, else "". A file value equal
// to the default reads as "", as an unset variable would. A hook runs once,
// so the file is read once a process; the bridge reads it fresh (fileSetting).
func setting(env string) string {
	if v := os.Getenv(env); v != "" {
		return v
	}
	settingsOnce.Do(func() { settingsFile = loadSettingsFile() })
	return fromFile(settingsFile, env)
}

func fromFile(file map[string]string, env string) string {
	for _, s := range settingSpecs {
		if s.Env == env {
			if v := file[s.Key]; v != "" && v != s.Default {
				return v
			}
			return ""
		}
	}
	return ""
}

// apiSetting is a setting as an app shows it.
type apiSetting struct {
	settingSpec
	Value   string `json:"value"`    // in effect
	FromEnv bool   `json:"from_env"` // an environment variable sets it, so the app can't
}

// currentSettings reads settings.json fresh, for the bridge.
func currentSettings() []apiSetting {
	file := loadSettingsFile()
	out := make([]apiSetting, 0, len(settingSpecs))
	for _, s := range settingSpecs {
		a := apiSetting{settingSpec: s, Value: s.Default}
		if v := file[s.Key]; v != "" {
			a.Value = v
		}
		if v := os.Getenv(s.Env); v != "" {
			a.Value, a.FromEnv = v, true
		}
		out = append(out, a)
	}
	return out
}

// saveSettings checks and stores changed settings. A value equal to the
// default is taken out of the file.
func saveSettings(change map[string]string) error {
	specs := map[string]settingSpec{}
	for _, s := range settingSpecs {
		specs[s.Key] = s
	}
	for k, v := range change {
		s, ok := specs[k]
		if !ok {
			return fmt.Errorf("no setting %q", k)
		}
		if len(s.Values) > 0 && v != "" && !contains(s.Values, v) {
			return fmt.Errorf("%s is one of %s", k, strings.Join(s.Values, ", "))
		}
	}
	file := loadSettingsFile()
	for k, v := range change {
		if v == "" || v == specs[k].Default {
			delete(file, k)
		} else {
			file[k] = v
		}
	}
	if err := os.MkdirAll(configDir(), 0o700); err != nil {
		return err
	}
	data, _ := json.MarshalIndent(file, "", "  ")
	return writeAtomic(settingsPath(), append(data, '\n'))
}
