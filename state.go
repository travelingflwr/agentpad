package main

// What each Claude Code session is doing, kept as one small JSON file per
// session. Claude Code's hooks write it (agentpad hook) and the board reads
// it. The files live in ~/.local/state/agentpad/agents.

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

type agentState string

const (
	stWorking agentState = "working"
	stWaiting agentState = "waiting" // asking you for permission
	stIdle    agentState = "idle"    // finished its turn, your move
	stEnded   agentState = "ended"
)

type Agent struct {
	SessionID  string      `json:"session_id"`
	Cwd        string      `json:"cwd"`
	Transcript string      `json:"transcript_path,omitempty"`
	RexSession string      `json:"rex_session,omitempty"`
	RexBlock   string      `json:"rex_block,omitempty"`
	RexServer  string      `json:"rex_server,omitempty"`
	Host       string      `json:"host,omitempty"`
	State      agentState  `json:"state"`
	Activity   string      `json:"activity,omitempty"` // what it's doing, or what it's asking
	Prompt     string      `json:"prompt,omitempty"`   // your last message
	Said       string      `json:"said,omitempty"`     // the start of its last reply
	Tools      int         `json:"tools"`              // tool calls this turn
	Subagents  int         `json:"subagents,omitempty"`
	Started    time.Time   `json:"started"`              // when this turn began
	Updated    time.Time   `json:"updated"`              // the last event
	Waiting    int         `json:"waiting,omitempty"`    // open permission requests
	Opened     time.Time   `json:"opened"`               // when the session began
	Tasks      []agentTask `json:"tasks,omitempty"`      // Claude's own task list, when it keeps one
	EndReason  string      `json:"end_reason,omitempty"` // why Claude Code said it ended
	// Owned is set for a session agentpad-engine runs (serve_owned.go). Kept
	// in its own marker file, which the bridge writes, so a hook from an older
	// agentpad can't lose it.
	Owned bool `json:"-"`

	// Card is the finished turn's card, when the agent is idle and has one.
	// Kept in its own file (card.go), so it's never saved in the record.
	Card *Card `json:"-"`
}

type agentTask struct {
	ID      string `json:"id"`
	Subject string `json:"subject"`
	Status  string `json:"status"` // pending, active, or done
}

// Project is the folder the agent works in, by name.
func (a Agent) Project() string {
	if a.Cwd == "" {
		return "Claude"
	}
	// A Claude Code worktree (claude --worktree) belongs to its repository.
	if repo, _, ok := strings.Cut(a.Cwd, "/.claude/worktrees/"); ok && repo != "" {
		return filepath.Base(repo)
	}
	return filepath.Base(a.Cwd)
}

func stateDir() string {
	base := os.Getenv("XDG_STATE_HOME")
	if base == "" {
		home, _ := os.UserHomeDir()
		base = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(base, "agentpad")
}

func agentsDir() string { return filepath.Join(stateDir(), "agents") }

func agentPath(session string) string {
	return filepath.Join(agentsDir(), safeName(session)+".json")
}

// safeName keeps a session ID usable as a file name, whatever it holds.
func safeName(s string) string {
	var b strings.Builder
	for _, c := range s {
		if c == '-' || c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' {
			b.WriteRune(c)
		}
	}
	if b.Len() == 0 {
		return "unknown"
	}
	return b.String()
}

// updateAgent changes one session's record under a lock, since Claude Code
// runs hooks for parallel tool calls at the same time.
func updateAgent(session string, change func(a *Agent)) (Agent, error) {
	if err := os.MkdirAll(agentsDir(), 0o700); err != nil {
		return Agent{}, err
	}
	path := agentPath(session)
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return Agent{}, err
	}
	defer lock.Close()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX); err != nil {
		return Agent{}, err
	}
	defer unix.Flock(int(lock.Fd()), unix.LOCK_UN)

	var a Agent
	if data, err := os.ReadFile(path); err == nil {
		json.Unmarshal(data, &a)
	}
	a.SessionID = session
	change(&a)
	a.Updated = time.Now()
	data, err := json.MarshalIndent(a, "", "  ")
	if err != nil {
		return a, err
	}
	return a, writeAtomic(path, data)
}

func writeAtomic(path string, data []byte) error {
	tmp := fmt.Sprintf("%s.%d.tmp", path, os.Getpid())
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// loadAgents reads every session's record, waiting first, then working,
// then the rest, most recent first within each.
func loadAgents() []Agent {
	paths, _ := filepath.Glob(filepath.Join(agentsDir(), "*.json"))
	var out []Agent
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var a Agent
		if strings.HasSuffix(p, ".card.json") || json.Unmarshal(data, &a) != nil || a.SessionID == "" {
			continue
		}
		applyOwned(&a)
		if c, ok := loadCard(a.SessionID); ok && a.State == stIdle {
			a.Card = &c
		}
		out = append(out, a)
	}
	rank := map[agentState]int{stWaiting: 0, stWorking: 1, stIdle: 2, stEnded: 3}
	sort.SliceStable(out, func(i, j int) bool {
		ri, rj := rank[out[i].State], rank[out[j].State]
		if ri != rj {
			return ri < rj
		}
		return out[i].Updated.After(out[j].Updated)
	})
	return out
}

// forgetAgent removes a session's record.
func forgetAgent(session string) {
	os.Remove(agentPath(session))
	os.Remove(agentPath(session) + ".lock")
	os.Remove(cardPath(session))
	os.Remove(pendingPath(session))
	os.Remove(ownedPath(session))
}

// loadAgent reads one session's record.
func loadAgent(session string) (Agent, bool) {
	data, err := os.ReadFile(agentPath(session))
	if err != nil {
		return Agent{}, false
	}
	var a Agent
	if json.Unmarshal(data, &a) != nil || a.SessionID == "" {
		return Agent{}, false
	}
	applyOwned(&a)
	return a, true
}

// answered settles one open request once its answer has gone to Claude
// Code: the agent is working again, without waiting for the tool to end
// (a long command would otherwise read as asking you until it finished).
// The tool's own PostToolUse then finds nothing left to count down.
func answered(session string) {
	updateAgent(session, func(a *Agent) {
		if a.Waiting > 0 {
			a.Waiting--
		}
		if a.Waiting == 0 && a.State == stWaiting {
			a.State = stWorking
		}
	})
}

func ownedPath(session string) string {
	return filepath.Join(agentsDir(), safeName(session)+".owned")
}

// markOwned records that agentpad-engine runs this session.
func markOwned(session string) error {
	if err := os.MkdirAll(agentsDir(), 0o700); err != nil {
		return err
	}
	return os.WriteFile(ownedPath(session), nil, 0o600)
}

// applyOwned sets Owned from the marker. An owned session that ended is
// one whose idle engine agentpad stopped: the next message resumes it, so
// to you it's still there, idle.
func applyOwned(a *Agent) {
	a.Owned = fileExists(ownedPath(a.SessionID))
	if a.Owned && a.State == stEnded {
		a.State, a.Waiting, a.Activity = stIdle, 0, ""
	}
}

// pruneAgents forgets sessions that ended over an hour ago, or that haven't
// been heard from in a day.
func pruneAgents(agents []Agent, now time.Time) {
	for _, a := range agents {
		if a.State == stEnded && now.Sub(a.Updated) > time.Hour || now.Sub(a.Updated) > 24*time.Hour {
			forgetAgent(a.SessionID)
		}
	}
}

// --- hook events ----------------------------------------------------------

// hookInput is what Claude Code sends a hook on stdin; each event fills in
// some of it.
type hookInput struct {
	SessionID      string          `json:"session_id"`
	TranscriptPath string          `json:"transcript_path"`
	Cwd            string          `json:"cwd"`
	Event          string          `json:"hook_event_name"`
	PermissionMode string          `json:"permission_mode"`
	AgentID        string          `json:"agent_id"`
	Source         string          `json:"source"`
	Prompt         string          `json:"prompt"`
	ToolName       string          `json:"tool_name"`
	ToolInput      json.RawMessage `json:"tool_input"`
	ToolUseID      string          `json:"tool_use_id"`
	Suggestions    json.RawMessage `json:"permission_suggestions"`
	Notification   string          `json:"notification_type"`
	Message        string          `json:"message"`
	LastMessage    string          `json:"last_assistant_message"`
	TaskID         string          `json:"task_id"`
	TaskSubject    string          `json:"task_subject"`
	Reason         string          `json:"reason"`
	Error          string          `json:"error"` // StopFailure: what kind of error
}

// recordEvent updates the session's record for one hook event.
func recordEvent(in hookInput) error {
	if in.SessionID == "" {
		return errors.New("no session_id")
	}
	if in.Event == "SessionEnd" && in.Reason == "clear" {
		// /clear ends one conversation and starts another in the same pane.
		forgetAgent(in.SessionID)
		return nil
	}
	_, err := updateAgent(in.SessionID, func(a *Agent) {
		if in.Cwd != "" && in.AgentID == "" {
			a.Cwd = in.Cwd
		}
		if in.TranscriptPath != "" && in.AgentID == "" {
			a.Transcript = in.TranscriptPath
		}
		if v := rexSession(); v != "" {
			a.RexSession, a.RexBlock, a.RexServer = v, os.Getenv("REX_BLOCK"), os.Getenv("REX_SERVER")
		}
		if a.Host == "" {
			a.Host, _ = os.Hostname()
		}
		switch in.Event {
		case "SessionStart":
			if a.State == "" || a.State == stEnded {
				a.State, a.Activity = stIdle, ""
				a.Started = time.Now()
			}
			if a.Opened.IsZero() || in.Source == "startup" || in.Source == "clear" {
				a.Opened, a.Tasks = time.Now(), nil
			}
		case "UserPromptSubmit":
			a.State, a.Activity, a.Said = stWorking, "Thinking", ""
			a.Prompt = oneLine(in.Prompt, 240)
			a.Tools, a.Waiting, a.Subagents = 0, 0, 0
			a.Started = time.Now()
		case "PreToolUse":
			a.Tools++
			if a.Waiting == 0 {
				a.State = stWorking
			}
			if in.ToolName == "Agent" || in.ToolName == "Task" {
				a.Subagents++
			}
			if in.AgentID == "" || a.Activity == "" || a.Activity == "Thinking" {
				a.Activity = describeTool(in.ToolName, in.ToolInput, a.Cwd)
			}
			if asksYou(in.ToolName) {
				a.State = stWaiting
				a.Waiting++
			}
		case "PermissionRequest":
			if asksYou(in.ToolName) {
				break // PreToolUse counted it
			}
			a.State = stWaiting
			a.Waiting++
			a.Activity = describeTool(in.ToolName, in.ToolInput, a.Cwd)
		case "TaskCreated":
			a.setTask(in.TaskID, in.TaskSubject, "pending")
		case "TaskCompleted":
			a.setTask(in.TaskID, in.TaskSubject, "done")
		case "PostToolUse", "PostToolUseFailure", "PermissionDenied":
			if in.Event == "PostToolUse" {
				a.trackTasks(in.ToolName, in.ToolInput)
			}
			if a.Waiting > 0 {
				a.Waiting--
			}
			if a.Waiting == 0 && a.State != stIdle {
				a.State = stWorking
			}
		case "Notification":
			switch in.Notification {
			case "idle_prompt":
				a.State = stIdle
			}
		case "Stop", "StopFailure":
			a.State, a.Waiting = stIdle, 0
			if in.LastMessage != "" {
				a.Said = oneLine(stripMarkdown(in.LastMessage), 240)
			}
			if in.Event == "StopFailure" {
				a.Activity = failureActivity(in)
			} else {
				a.Activity = ""
			}
		case "SessionEnd":
			a.State, a.Waiting, a.Activity = stEnded, 0, ""
			a.EndReason = in.Reason
			logf("session %s in %s ended: %s", in.SessionID, a.RexSession, orDefault(in.Reason, "no reason given"))
		}
	})
	return err
}

// limitReset finds when a usage limit resets in Claude Code's message:
// "You've hit your 5-hour limit · resets 7pm (America/Phoenix)".
var limitReset = regexp.MustCompile(`(?i)\blimit\b.*?\bresets (?:at )?([^(·\n]+)`)

// failureActivity says why a turn stopped. A usage limit isn't a fault: it
// says when it resets, and Claude Code itself carries on then, unless
// autoContinueAtUsageLimit is off. So agentpad never sends "continue" to a
// session in a pane; that would send it twice.
func failureActivity(in hookInput) string {
	if in.Error == "rate_limit" {
		if m := limitReset.FindStringSubmatch(in.LastMessage); m != nil {
			return limitActivity + oneLine(strings.TrimSpace(m[1]), 40)
		}
	}
	return "Stopped with an error"
}

const limitActivity = "Usage limit · resets "

// atLimit reports whether an agent is paused at a usage limit.
func atLimit(state agentState, activity string) bool {
	return state == stIdle && strings.HasPrefix(activity, limitActivity)
}

// setTask adds or updates one of Claude's tasks.
func (a *Agent) setTask(id, subject, status string) {
	if id == "" {
		return
	}
	for i := range a.Tasks {
		if a.Tasks[i].ID == id {
			if subject != "" {
				a.Tasks[i].Subject = subject
			}
			if status != "" {
				a.Tasks[i].Status = status
			}
			return
		}
	}
	if status == "" {
		status = "pending"
	}
	a.Tasks = append(a.Tasks, agentTask{id, subject, status})
}

// trackTasks follows Claude's task tools: TaskUpdate changes a task's
// status, and TodoWrite (the older checklist) replaces the whole list.
func (a *Agent) trackTasks(tool string, raw json.RawMessage) {
	var in map[string]any
	if json.Unmarshal(raw, &in) != nil {
		return
	}
	str := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := in[k].(string); ok && v != "" {
				return v
			}
		}
		return ""
	}
	status := map[string]string{"pending": "pending", "in_progress": "active", "completed": "done"}
	switch tool {
	case "TaskUpdate":
		id := str("taskId", "task_id", "id")
		if str("status") == "deleted" {
			for i, t := range a.Tasks {
				if t.ID == id {
					a.Tasks = append(a.Tasks[:i], a.Tasks[i+1:]...)
					break
				}
			}
			return
		}
		a.setTask(id, str("subject"), status[str("status")])
	case "TodoWrite":
		todos, _ := in["todos"].([]any)
		a.Tasks = nil
		for i, t := range todos {
			m, _ := t.(map[string]any)
			text, _ := m["content"].(string)
			st, _ := m["status"].(string)
			if st == "in_progress" {
				if af, _ := m["activeForm"].(string); af != "" {
					text = af
				}
			}
			a.Tasks = append(a.Tasks, agentTask{fmt.Sprint(i), text, status[st]})
		}
	}
}

// --- progress ---------------------------------------------------------------

// progress is how far along an agent's plan is.
type progress struct {
	done, active, total int
	current             string // the step it's on
}

// planOf reads the agent's plan: its rexpad list if it keeps one (in this
// session), or else Claude's own task list.
func planOf(a Agent) (progress, bool) {
	var p progress
	if a.RexBlock != "" {
		path := filepath.Join(rexpadDir(), "block-"+strings.TrimPrefix(a.RexBlock, "block:")+".json")
		if fi, err := os.Stat(path); err == nil && (a.Opened.IsZero() || fi.ModTime().After(a.Opened)) {
			var list struct {
				Groups []struct {
					Items []struct {
						Text   string `json:"text"`
						Status string `json:"status"`
					} `json:"items"`
				} `json:"groups"`
			}
			if data, err := os.ReadFile(path); err == nil && json.Unmarshal(data, &list) == nil {
				for _, g := range list.Groups {
					for _, it := range g.Items {
						p.add(it.Status, it.Text)
					}
				}
				if p.total > 0 {
					return p, true
				}
			}
		}
	}
	for _, t := range a.Tasks {
		p.add(t.Status, t.Subject)
	}
	return p, p.total > 0
}

func (p *progress) add(status, text string) {
	p.total++
	switch status {
	case "done":
		p.done++
	case "active":
		p.active++
		if p.current == "" {
			p.current = text
		}
	}
}

func rexpadDir() string {
	base := os.Getenv("XDG_STATE_HOME")
	if base == "" {
		home, _ := os.UserHomeDir()
		base = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(base, "rexpad")
}

// asksYou is whether a tool is itself a question for you, answered in the
// terminal rather than approved.
func asksYou(tool string) bool { return tool == "AskUserQuestion" || tool == "ExitPlanMode" }

// describeTool says in a few words what a tool call does.
func describeTool(name string, raw json.RawMessage, cwd string) string {
	var in map[string]any
	json.Unmarshal(raw, &in)
	str := func(k string) string { s, _ := in[k].(string); return s }
	rel := func(p string) string {
		if cwd != "" {
			if r, err := filepath.Rel(cwd, p); err == nil && !strings.HasPrefix(r, "..") {
				return r
			}
		}
		return filepath.Base(p)
	}
	switch name {
	case "Bash":
		if d := str("description"); d != "" {
			return oneLine(d, 80)
		}
		return "Running " + oneLine(str("command"), 60)
	case "Edit", "MultiEdit":
		return "Editing " + rel(str("file_path"))
	case "Write":
		return "Writing " + rel(str("file_path"))
	case "Read":
		return "Reading " + rel(str("file_path"))
	case "NotebookEdit":
		return "Editing " + rel(str("notebook_path"))
	case "Grep", "Glob":
		return "Searching for " + oneLine(str("pattern"), 50)
	case "WebFetch":
		if u, err := url.Parse(str("url")); err == nil && u.Host != "" {
			return "Reading " + u.Host
		}
		return "Reading the web"
	case "WebSearch":
		return "Searching the web for " + oneLine(str("query"), 50)
	case "Agent", "Task":
		if d := str("description"); d != "" {
			return "Subagent: " + oneLine(d, 60)
		}
		return "Running a subagent"
	case "Skill":
		return "Using the " + str("skill") + " skill"
	case "ToolSearch":
		return "Loading tools"
	case "AskUserQuestion":
		return "Asking you a question"
	case "ExitPlanMode":
		return "Presenting a plan"
	}
	if strings.HasPrefix(name, "mcp__") {
		parts := strings.Split(name, "__")
		return strings.ReplaceAll(parts[len(parts)-1], "_", " ")
	}
	return name
}

var markdownMarks = strings.NewReplacer("`", "", "**", "", "__", "", "## ", "", "# ", "")

// stripMarkdown drops the marks that would show as clutter in one line.
func stripMarkdown(s string) string { return markdownMarks.Replace(s) }

// oneLine folds s onto one line and cuts it to about n characters.
func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)[:n]
	return strings.TrimRight(string(r), " ,.;:") + "…"
}
