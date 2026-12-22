package main

// Notices are things worth knowing that aren't requests: nothing waits on
// them. A tool drops one off (`agentpad notice ID < notice.json`), the
// bridge shows it on Gadwall until it's dismissed or taken back
// (`agentpad notice --clear ID`). The first is rextask's "changed since
// you approved".

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type apiNotice struct {
	ID      string    `json:"id"`
	Title   string    `json:"title"`             // "Changed since you approved"
	Project string    `json:"project,omitempty"` // what it's about: a task, a project
	Text    string    `json:"text,omitempty"`
	Lines   []apiLine `json:"lines,omitempty"`
	At      time.Time `json:"at"`
}

const maxNotices = 20

func noticesDir() string { return filepath.Join(stateDir(), "notices") }

func loadNotices() []apiNotice {
	files, _ := filepath.Glob(filepath.Join(noticesDir(), "*.json"))
	var out []apiNotice
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		var n apiNotice
		if json.Unmarshal(data, &n) != nil || n.ID != strings.TrimSuffix(filepath.Base(f), ".json") {
			continue
		}
		out = append(out, n)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].At.After(out[j].At) })
	if len(out) > maxNotices {
		out = out[:maxNotices]
	}
	return out
}

// runNotice drops off a notice read from stdin, or takes one back.
func runNotice(args []string) error {
	usage := fmt.Errorf("usage: agentpad notice ID < notice.json, or agentpad notice --clear ID")
	if len(args) == 2 && args[0] == "--clear" {
		if safeName(args[1]) != args[1] {
			return usage
		}
		err := os.Remove(filepath.Join(noticesDir(), args[1]+".json"))
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if len(args) != 1 || safeName(args[0]) != args[0] {
		return usage
	}
	data, err := io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
	if err != nil {
		return err
	}
	var n apiNotice
	if err := json.Unmarshal(data, &n); err != nil {
		return fmt.Errorf("the notice isn't JSON: %v", err)
	}
	n.ID = args[0]
	n.Title = clip(strings.TrimSpace(noControl(n.Title)), 120)
	n.Project = clip(strings.TrimSpace(noControl(n.Project)), 120)
	n.Text = clip(strings.TrimSpace(n.Text), maxTextLen)
	if n.Title == "" {
		return fmt.Errorf("a notice needs a title")
	}
	if len(n.Lines) > maxLines {
		n.Lines = n.Lines[:maxLines]
	}
	for i := range n.Lines {
		n.Lines[i].Text = clip(n.Lines[i].Text, maxLineLen)
	}
	if n.At.IsZero() {
		n.At = time.Now()
	}
	if err := os.MkdirAll(noticesDir(), 0o700); err != nil {
		return err
	}
	out, _ := json.Marshal(n)
	return writeAtomic(filepath.Join(noticesDir(), n.ID+".json"), out)
}

// handleDismiss takes a notice away, from the phone.
func (s *server) handleDismiss(w http.ResponseWriter, r *http.Request, d device) {
	id := r.PathValue("id")
	if safeName(id) != id {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
		return
	}
	err := os.Remove(filepath.Join(noticesDir(), id+".json"))
	logRemote(map[string]any{"event": "dismiss", "device_id": d.ID, "device": d.Name, "notice": id, "ok": err == nil})
	if err != nil && !os.IsNotExist(err) {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "couldn't dismiss it"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"ok": "dismissed"})
}
