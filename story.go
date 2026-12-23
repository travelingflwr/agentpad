package main

// The story of an agent, for the bridge's richer cards: Claude Code's own
// recap, the pull request it opened, the files it touched, its branch and
// permission mode (all from the transcript, read a little at a time); its
// cost, model and effort (from the status line); the trail of what it has
// been doing; and the ports its pane listens on (from Rex).

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type apiPR struct {
	Number int    `json:"number"`
	URL    string `json:"url"`
	Repo   string `json:"repo,omitempty"`
}

type apiCost struct {
	USD          float64 `json:"usd"`
	LinesAdded   int     `json:"lines_added"`
	LinesRemoved int     `json:"lines_removed"`
}

type apiTrail struct {
	Text string    `json:"text"`
	At   time.Time `json:"at"`
}

// story is what the transcript says beyond the hooks.
type story struct {
	Recap   string
	RecapAt time.Time // when Claude Code wrote it: it can be long before the latest turn
	PR      *apiPR
	Files   []string // most recent first
	Branch  string
	Title   string // what Claude Code calls the conversation, or you did with /rename
	named   bool   // you named it, so Claude Code's own titles don't count
	Mode    string
}

type storyReader struct {
	offset  int64
	partial []byte
	s       story
	used    time.Time
}

var stories = struct {
	sync.Mutex
	m map[string]*storyReader
}{m: map[string]*storyReader{}}

const storyFiles = 6

// storyOf reads what's new in a transcript since the last call.
func storyOf(path string) story {
	if path == "" {
		return story{}
	}
	stories.Lock()
	defer stories.Unlock()
	r := stories.m[path]
	if r == nil {
		r = &storyReader{}
		stories.m[path] = r
	}
	r.used = time.Now()
	// Forget transcripts nobody has asked about in a while.
	for p, other := range stories.m {
		if time.Since(other.used) > time.Hour {
			delete(stories.m, p)
		}
	}
	fi, err := os.Stat(path)
	if err != nil {
		return r.s
	}
	if fi.Size() < r.offset { // replaced or truncated: start over
		*r = storyReader{used: r.used}
	}
	if fi.Size() == r.offset {
		return r.s
	}
	f, err := os.Open(path)
	if err != nil {
		return r.s
	}
	defer f.Close()
	if _, err := f.Seek(r.offset, io.SeekStart); err != nil {
		return r.s
	}
	data, err := io.ReadAll(io.LimitReader(f, 64<<20))
	if err != nil {
		return r.s
	}
	r.offset += int64(len(data))
	data = append(r.partial, data...)
	last := bytes.LastIndexByte(data, '\n')
	if last < 0 {
		r.partial = data
		return r.s
	}
	r.partial = append([]byte(nil), data[last+1:]...)
	for _, line := range bytes.Split(data[:last], []byte{'\n'}) {
		if len(line) > 0 {
			r.s.consume(line)
		}
	}
	return r.s
}

func (s *story) touched(path string) {
	out := []string{path}
	for _, f := range s.Files {
		if f != path && len(out) < storyFiles {
			out = append(out, f)
		}
	}
	s.Files = out
}

func (s *story) consume(line []byte) {
	var e struct {
		Type        string    `json:"type"`
		Subtype     string    `json:"subtype"`
		Content     any       `json:"content"`
		IsSidechain bool      `json:"isSidechain"`
		GitBranch   string    `json:"gitBranch"`
		PRNumber    int       `json:"prNumber"`
		PRURL       string    `json:"prUrl"`
		PRRepo      string    `json:"prRepository"`
		Mode        string    `json:"permissionMode"`
		AITitle     string    `json:"aiTitle"`
		CustomTitle string    `json:"customTitle"`
		Timestamp   time.Time `json:"timestamp"`
		Attachment  *struct {
			Type     string `json:"type"`
			Filename string `json:"filename"`
		} `json:"attachment"`
		Message *struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &e) != nil || e.IsSidechain {
		return
	}
	if e.GitBranch != "" && e.GitBranch != "HEAD" {
		s.Branch = e.GitBranch
	}
	switch e.Type {
	case "system":
		if text, ok := e.Content.(string); e.Subtype == "away_summary" && ok {
			s.Recap, s.RecapAt = trimRecap(text), e.Timestamp
		}
	case "pr-link":
		if e.PRNumber > 0 && e.PRURL != "" {
			s.PR = &apiPR{Number: e.PRNumber, URL: e.PRURL, Repo: e.PRRepo}
		}
	case "ai-title":
		if e.AITitle != "" && !s.named {
			s.Title = e.AITitle
		}
	case "custom-title":
		if e.CustomTitle != "" {
			s.Title, s.named = e.CustomTitle, true
		}
	case "permission-mode":
		s.Mode = e.Mode
	case "attachment":
		if a := e.Attachment; a != nil && a.Type == "edited_text_file" && a.Filename != "" {
			s.touched(a.Filename)
		}
	case "assistant":
		if e.Message == nil {
			return
		}
		var parts []struct {
			Type  string `json:"type"`
			Name  string `json:"name"`
			Input struct {
				FilePath     string `json:"file_path"`
				NotebookPath string `json:"notebook_path"`
			} `json:"input"`
		}
		if json.Unmarshal(e.Message.Content, &parts) != nil {
			return
		}
		for _, p := range parts {
			if p.Type != "tool_use" {
				continue
			}
			switch p.Name {
			case "Edit", "Write", "MultiEdit", "NotebookEdit":
				if f := p.Input.FilePath + p.Input.NotebookPath; f != "" {
					s.touched(f)
				}
			}
		}
	}
}

// trimRecap drops Claude Code's "(turn off recaps in /config)" note.
func trimRecap(s string) string {
	if i := strings.LastIndex(s, "(turn off recaps"); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}

// --- the status line's view of a session -------------------------------

// sessionFacts is what the status line says about a session beyond its
// context: kept next to the context file as <session>.facts.json.
type sessionFacts struct {
	Cost   apiCost   `json:"cost"`
	Model  string    `json:"model,omitempty"`
	Effort string    `json:"effort,omitempty"`
	At     time.Time `json:"at"`
}

func factsPath(session string) string {
	return filepath.Join(usageDir(), safeName(session)+".facts.json")
}

// noteFacts keeps a status line input's cost, model and effort.
func noteFacts(in []byte) {
	var st struct {
		SessionID string `json:"session_id"`
		Model     struct {
			Name string `json:"display_name"`
		} `json:"model"`
		Effort struct {
			Level string `json:"level"`
		} `json:"effort"`
		Cost *struct {
			USD     float64 `json:"total_cost_usd"`
			Added   int     `json:"total_lines_added"`
			Removed int     `json:"total_lines_removed"`
		} `json:"cost"`
	}
	if json.Unmarshal(in, &st) != nil || st.SessionID == "" || st.Cost == nil {
		return
	}
	f := sessionFacts{
		Cost:  apiCost{USD: st.Cost.USD, LinesAdded: st.Cost.Added, LinesRemoved: st.Cost.Removed},
		Model: st.Model.Name, Effort: st.Effort.Level, At: time.Now(),
	}
	if data, err := json.Marshal(f); err == nil && os.MkdirAll(usageDir(), 0o700) == nil {
		writeAtomic(factsPath(st.SessionID), data)
	}
}

func factsOf(session string) (sessionFacts, bool) {
	var f sessionFacts
	data, err := os.ReadFile(factsPath(session))
	if err != nil || json.Unmarshal(data, &f) != nil {
		return f, false
	}
	return f, true
}

// --- the trail -----------------------------------------------------------

const trailLen = 8

var trails = struct {
	sync.Mutex
	m map[string][]apiTrail
}{m: map[string][]apiTrail{}}

// trailOf notes the agent's current activity, if it's new, and returns the
// last few, newest first.
func trailOf(session, activity string, at time.Time) []apiTrail {
	trails.Lock()
	defer trails.Unlock()
	t := trails.m[session]
	text := strings.TrimSpace(activity)
	if text != "" && (len(t) == 0 || t[0].Text != text) {
		if at.IsZero() {
			at = time.Now()
		}
		t = append([]apiTrail{{Text: clip(text, 200), At: at}}, t...)
		if len(t) > trailLen {
			t = t[:trailLen]
		}
		trails.m[session] = t
	}
	return append([]apiTrail(nil), t...)
}

// --- ports ---------------------------------------------------------------

type portsEntry struct {
	ports   []int
	at      time.Time
	pending bool
}

var portCache = struct {
	sync.Mutex
	m map[string]*portsEntry
}{m: map[string]*portsEntry{}}

// portsOf is what the agent's Rex pane listens on, such as a dev server,
// leaving out Claude Code's own. It answers from a cache and refreshes it in
// the background, so a slow Rex never holds up the snapshot.
func portsOf(a Agent) []int {
	if a.RexBlock == "" || a.RexSession == "" {
		return nil
	}
	key := a.RexServer + "|" + a.RexBlock
	portCache.Lock()
	e := portCache.m[key]
	if e == nil {
		e = &portsEntry{}
		portCache.m[key] = e
	}
	stale := time.Since(e.at) > 30*time.Second && !e.pending
	if stale {
		e.pending = true
	}
	out := append([]int(nil), e.ports...)
	portCache.Unlock()
	if stale {
		go func() {
			ports := lookUpPorts(a)
			portCache.Lock()
			e.ports, e.at, e.pending = ports, time.Now(), false
			portCache.Unlock()
		}()
	}
	return out
}

func lookUpPorts(a Agent) []int {
	var res struct {
		Ports []struct {
			Port int `json:"port"`
			PID  int `json:"pid"`
		} `json:"ports"`
		Processes []struct {
			PID  int    `json:"pid"`
			Path string `json:"path"`
		} `json:"processes"`
	}
	args := map[string]string{"session_id": a.RexSession, "block_id": a.RexBlock}
	if rexAPI(a.RexServer, "com.superlogical.terminal.ports", args, &res) != nil {
		return nil
	}
	claude := map[int]bool{}
	for _, p := range res.Processes {
		if strings.Contains(p.Path, "/claude/") {
			claude[p.PID] = true
		}
	}
	seen := map[int]bool{}
	var out []int
	for _, p := range res.Ports {
		if !claude[p.PID] && !seen[p.Port] {
			seen[p.Port] = true
			out = append(out, p.Port)
		}
	}
	return out
}
