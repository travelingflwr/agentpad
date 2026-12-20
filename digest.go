package main

// The turn digest: facts about a finished turn that agentpad reads for
// itself, so the card doesn't depend only on what the reply mentions. The
// prompt, the files edited, the commands run with their exit codes and last
// error line, the working tree's git state, and the pull request. Plain
// lines, this turn only, sidechains left out, secrets redacted.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	digestTail     = 4 << 20 // read at most the transcript's last 4 MB
	digestCommands = 8
	digestCmdLen   = 80
	digestLineLen  = 100
	digestFiles    = 6
	gitTimeout     = 2 * time.Second
)

// turnFacts is what the transcript says about the last turn.
type turnFacts struct {
	Prompt   string
	Edited   []string // in the order first edited
	Commands []turnCommand
}

type turnCommand struct {
	Command string
	Exit    int    // 0 when it worked; -1 when it was denied or interrupted
	Note    string // "denied", "interrupted", or ""
	Line    string // the error-like line of its output, or the last one
}

// readTurn reads the transcript's last turn: from the last prompt you
// typed to the end.
func readTurn(transcript string) turnFacts {
	f, err := os.Open(transcript)
	if err != nil {
		return turnFacts{}
	}
	defer f.Close()
	if st, err := f.Stat(); err == nil && st.Size() > digestTail {
		f.Seek(st.Size()-digestTail, io.SeekStart)
	}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 64<<20)

	var t turnFacts
	pending := map[string]int{} // tool_use_id → index in t.Commands
	seenFile := map[string]bool{}
	for sc.Scan() {
		var e struct {
			Type        string `json:"type"`
			IsSidechain bool   `json:"isSidechain"`
			IsMeta      bool   `json:"isMeta"`
			Cwd         string `json:"cwd"`
			Message     *struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
			ToolUseResult json.RawMessage `json:"toolUseResult"`
		}
		if json.Unmarshal(sc.Bytes(), &e) != nil || e.IsSidechain || e.Message == nil {
			continue
		}
		var text string
		var blocks []struct {
			Type      string          `json:"type"`
			Text      string          `json:"text"`
			ID        string          `json:"id"`
			Name      string          `json:"name"`
			Input     json.RawMessage `json:"input"`
			ToolUseID string          `json:"tool_use_id"`
			IsError   bool            `json:"is_error"`
			Content   json.RawMessage `json:"content"`
		}
		if json.Unmarshal(e.Message.Content, &text) != nil {
			json.Unmarshal(e.Message.Content, &blocks)
		}

		switch e.Type {
		case "user":
			if e.IsMeta {
				continue
			}
			prompt, isPrompt := text, text != ""
			for _, b := range blocks {
				if b.Type == "tool_result" {
					isPrompt = false
					break
				}
				if b.Type == "text" {
					prompt, isPrompt = prompt+b.Text, true
				}
			}
			if isPrompt {
				if p := promptText(prompt); p != "" {
					t = turnFacts{Prompt: p}
					pending = map[string]int{}
					seenFile = map[string]bool{}
				}
				continue
			}
			for _, b := range blocks {
				i, ok := pending[b.ToolUseID]
				if b.Type != "tool_result" || !ok {
					continue
				}
				delete(pending, b.ToolUseID)
				t.Commands[i] = commandResult(t.Commands[i], b.IsError, blockText(b.Content), e.ToolUseResult)
			}
		case "assistant":
			for _, b := range blocks {
				if b.Type != "tool_use" {
					continue
				}
				var in struct {
					FilePath     string `json:"file_path"`
					NotebookPath string `json:"notebook_path"`
					Command      string `json:"command"`
				}
				json.Unmarshal(b.Input, &in)
				switch b.Name {
				case "Edit", "Write", "MultiEdit", "NotebookEdit":
					p := in.FilePath
					if p == "" {
						p = in.NotebookPath
					}
					if p = shortPath(p, e.Cwd); p != "" && !seenFile[p] {
						seenFile[p] = true
						t.Edited = append(t.Edited, p)
					}
				case "Bash":
					if in.Command == "" || readOnlyCommand(in.Command) {
						continue
					}
					pending[b.ID] = len(t.Commands)
					t.Commands = append(t.Commands, turnCommand{Command: in.Command, Exit: 0})
				}
			}
		}
	}
	return t
}

var slashCommandName = regexp.MustCompile(`<command-name>/?([^<]+)</command-name>`)

// promptText is what you typed, with a slash command shown as one.
func promptText(s string) string {
	if m := slashCommandName.FindStringSubmatch(s); m != nil {
		return "/" + strings.TrimSpace(m[1])
	}
	t := strings.TrimSpace(s)
	for _, p := range notTyped {
		if strings.HasPrefix(t, p) {
			return ""
		}
	}
	return t
}

// notTyped start user entries that Claude Code wrote, not you.
var notTyped = []string{"<local-command", "<system-reminder", "<bash-stdout", "<bash-stderr", "<task-notification", "<command-message"}

func blockText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var parts []struct {
		Text string `json:"text"`
	}
	json.Unmarshal(raw, &parts)
	var b strings.Builder
	for _, p := range parts {
		b.WriteString(p.Text)
		b.WriteString("\n")
	}
	return b.String()
}

var exitLine = regexp.MustCompile(`^Exit code (\d+)\b`)

// commandResult fills in how a command ended. A failed command's result
// starts "Exit code N"; a denied one is an error without it.
func commandResult(c turnCommand, isError bool, text string, raw json.RawMessage) turnCommand {
	var r struct {
		Stdout      string `json:"stdout"`
		Stderr      string `json:"stderr"`
		Interrupted bool   `json:"interrupted"`
	}
	json.Unmarshal(raw, &r)
	switch {
	case r.Interrupted:
		c.Exit, c.Note = -1, "interrupted"
	case isError:
		text = strings.TrimPrefix(strings.TrimSpace(text), "Error: ")
		if m := exitLine.FindStringSubmatch(text); m != nil {
			c.Exit, _ = strconv.Atoi(m[1])
			text = strings.TrimSpace(text[len(m[0]):])
		} else if strings.Contains(strings.ToLower(text), "denied") || strings.Contains(text, "doesn't want to proceed") {
			c.Exit, c.Note, text = -1, "denied", ""
		} else {
			c.Exit = 1
		}
		c.Line = errorLine(text)
	default:
		c.Line = errorLine(r.Stderr + "\n" + r.Stdout)
		if c.Line != "" && !errorish(c.Line) {
			c.Line = "" // a command that worked needs no quote unless it complained
		}
	}
	return c
}

var errorWords = regexp.MustCompile(`(?i)\b(fail(ed|ure)?|error|panic|fatal|exception|denied|not found|no such|cannot|can't|refused|timed? ?out)\b`)

func errorish(s string) bool { return errorWords.MatchString(s) }

// errorLine is the output's last error-like line, or its last line.
func errorLine(out string) string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	last := ""
	for i := len(lines) - 1; i >= 0; i-- {
		l := strings.TrimSpace(lines[i])
		if l == "" {
			continue
		}
		if last == "" {
			last = l
		}
		if errorish(l) {
			return oneLine(l, digestLineLen)
		}
	}
	return oneLine(last, digestLineLen)
}

// readOnlyWords start commands that only look around. They say nothing about
// what the turn did.
var readOnlyWords = map[string]bool{
	"ls": true, "cat": true, "head": true, "tail": true, "grep": true, "rg": true,
	"find": true, "fd": true, "wc": true, "echo": true, "pwd": true, "which": true,
	"file": true, "stat": true, "tree": true, "less": true, "type": true,
	"sed -n": true, "git status": true, "git log": true, "git diff": true,
	"git show": true, "git branch": true, "git remote": true,
}

var commandSteps = regexp.MustCompile(`&&|\|\||;|\||\n`)

// readOnlyCommand reports whether every step of a command only looks around.
func readOnlyCommand(cmd string) bool {
	for _, part := range commandSteps.Split(cmd, -1) {
		f := strings.Fields(part)
		for len(f) > 0 && (f[0] == "command" || strings.Contains(f[0], "=")) {
			f = f[1:] // "command ls", "FOO=1 grep"
		}
		if len(f) == 0 || f[0] == "cd" {
			continue
		}
		two := f[0]
		if len(f) > 1 {
			two += " " + f[1]
		}
		if !readOnlyWords[f[0]] && !readOnlyWords[two] {
			return false
		}
	}
	return true
}

// shortPath shows a file relative to the session's folder, or from ~.
func shortPath(p, cwd string) string {
	if p == "" {
		return ""
	}
	if cwd != "" {
		if rel, err := filepath.Rel(cwd, p); err == nil && !strings.HasPrefix(rel, "..") {
			return rel
		}
	}
	if home, err := os.UserHomeDir(); err == nil && strings.HasPrefix(p, home+"/") {
		return "~/" + p[len(home)+1:]
	}
	return p
}

// gitState is one line about the working tree, or "" when it isn't a repo.
func gitState(dir string) string {
	if dir == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "-C", dir, "status", "--porcelain=v2", "--branch")
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0") // never take the index lock from an agent
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return gitSummary(out)
}

func gitSummary(out []byte) string {
	var branch string
	var hasUpstream bool
	ahead, behind, changed, untracked := 0, 0, 0, 0
	for _, l := range bytes.Split(out, []byte("\n")) {
		s := string(l)
		switch {
		case strings.HasPrefix(s, "# branch.head "):
			branch = strings.TrimPrefix(s, "# branch.head ")
		case strings.HasPrefix(s, "# branch.upstream "):
			hasUpstream = true
		case strings.HasPrefix(s, "# branch.ab "):
			fmt.Sscanf(strings.TrimPrefix(s, "# branch.ab "), "+%d -%d", &ahead, &behind)
		case strings.HasPrefix(s, "? "):
			untracked++
		case strings.HasPrefix(s, "1 "), strings.HasPrefix(s, "2 "), strings.HasPrefix(s, "u "):
			changed++
		}
	}
	if branch == "(detached)" {
		branch = "detached HEAD"
	} else {
		branch = "branch " + branch
	}
	parts := []string{branch}
	switch {
	case changed == 0 && untracked == 0:
		parts = append(parts, "clean")
	default:
		files := fmt.Sprintf("%d %s changed", changed, pluralWord(changed, "file", "files"))
		if untracked > 0 {
			files += fmt.Sprintf(", %d untracked", untracked)
		}
		parts = append(parts, files, "not committed")
	}
	if hasUpstream {
		ab := fmt.Sprintf("%d ahead of upstream", ahead)
		if behind > 0 {
			ab += fmt.Sprintf(", %d behind", behind)
		}
		parts = append(parts, ab)
	} else if branch != "detached HEAD" {
		parts = append(parts, "not pushed")
	}
	return strings.Join(parts, ", ")
}

func pluralWord(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// buildDigest is the digest for a session's last turn.
func buildDigest(a Agent) string {
	t := readTurn(a.Transcript)
	var b strings.Builder
	if p := oneLine(redact(t.Prompt), 200); p != "" {
		fmt.Fprintf(&b, "Prompt: %s\n", p)
	}
	if n := len(t.Edited); n > 0 {
		shown := t.Edited
		if n > digestFiles {
			shown = shown[:digestFiles]
		}
		list := strings.Join(shown, ", ")
		if n > digestFiles {
			list += fmt.Sprintf(" and %d more", n-digestFiles)
		}
		fmt.Fprintf(&b, "Edited: %s (%d %s)\n", list, n, pluralWord(n, "file", "files"))
	}
	cmds := t.Commands
	if len(cmds) > digestCommands {
		fmt.Fprintf(&b, "Ran %d more commands before these.\n", len(cmds)-digestCommands)
		cmds = cmds[len(cmds)-digestCommands:]
	}
	for _, c := range cmds {
		line := "Ran: " + oneLine(redact(c.Command), digestCmdLen)
		switch {
		case c.Note != "":
			line += " -> " + c.Note
		default:
			line += fmt.Sprintf(" -> exit %d", c.Exit)
		}
		if c.Line != "" {
			line += fmt.Sprintf(", %q", redact(c.Line))
		}
		b.WriteString(line + "\n")
	}
	if g := gitState(a.Cwd); g != "" {
		fmt.Fprintf(&b, "Git: %s\n", g)
	}
	if a.Transcript != "" {
		if s := storyOf(a.Transcript); s.PR != nil {
			fmt.Fprintf(&b, "PR: #%d %s\n", s.PR.Number, s.PR.URL)
		} else {
			b.WriteString("PR: none\n")
		}
	}
	return strings.TrimSpace(b.String())
}

// redact hides what looks like a secret in a line that leaves the machine:
// KEY=value pairs, Authorization headers, credentials in URLs, secret
// flags, and the shapes of well-known tokens.
func redact(s string) string {
	for _, r := range redactions {
		s = r.re.ReplaceAllString(s, r.with)
	}
	return s
}

var redactions = []struct {
	re   *regexp.Regexp
	with string
}{
	// Authorization: Bearer abc, X-Api-Key: abc
	{regexp.MustCompile(`(?i)\b(authorization|proxy-authorization|x-api-key|api-key|cookie)(\s*[:=]\s*)(bearer\s+|basic\s+|token\s+)?[^\s'"]+`), "$1$2$3…"},
	// https://user:pass@host
	{regexp.MustCompile(`(://)[^/\s:@]+:[^/\s@]+@`), "$1…@"},
	// --token abc, --password=abc
	{regexp.MustCompile(`(?i)(--?(?:[a-z-]*-)?(?:token|password|passwd|secret|api-?key|auth))([= ])[^\s'"]+`), "$1$2…"},
	// GITHUB_TOKEN=abc, export AWS_SECRET_ACCESS_KEY="abc"
	{regexp.MustCompile(`(?i)\b([a-z0-9_]*(?:key|token|secret|password|passwd|pwd|credential|auth)[a-z0-9_]*)=("[^"]*"|'[^']*'|[^\s'"]+)`), "$1=…"},
	// Token shapes: Anthropic and OpenAI keys, GitHub, Slack, AWS, JWTs.
	{regexp.MustCompile(`\b(sk-ant-[a-zA-Z0-9_-]{8,}|sk-[a-zA-Z0-9_-]{20,}|gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|xox[abprs]-[A-Za-z0-9-]{10,}|AKIA[0-9A-Z]{16}|eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,})`), "…"},
}
