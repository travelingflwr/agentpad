package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// transcript builds a Claude Code transcript, one JSON entry per line, in
// the shapes Claude Code writes them.
type transcript struct {
	t     *testing.T
	cwd   string
	lines []string
	n     int
}

func (tr *transcript) add(v map[string]any) {
	v["cwd"] = tr.cwd
	data, _ := json.Marshal(v)
	tr.lines = append(tr.lines, string(data))
}

func (tr *transcript) prompt(text string) {
	tr.add(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": text}})
}

func (tr *transcript) tool(name string, input map[string]any) string {
	tr.n++
	id := "toolu_" + string(rune('a'+tr.n))
	tr.add(map[string]any{"type": "assistant", "message": map[string]any{"content": []any{
		map[string]any{"type": "tool_use", "id": id, "name": name, "input": input},
	}}})
	return id
}

// bash runs a command that worked, with its output.
func (tr *transcript) bash(cmd, stdout, stderr string) {
	id := tr.tool("Bash", map[string]any{"command": cmd})
	tr.add(map[string]any{"type": "user",
		"message":       map[string]any{"content": []any{map[string]any{"type": "tool_result", "tool_use_id": id, "content": stdout, "is_error": false}}},
		"toolUseResult": map[string]any{"stdout": stdout, "stderr": stderr, "interrupted": false}})
}

// bashError runs a command that ended in an error result, as Claude Code
// writes a failed or denied one.
func (tr *transcript) bashError(cmd, content string) {
	id := tr.tool("Bash", map[string]any{"command": cmd})
	tr.add(map[string]any{"type": "user",
		"message":       map[string]any{"content": []any{map[string]any{"type": "tool_result", "tool_use_id": id, "content": content, "is_error": true}}},
		"toolUseResult": "Error: " + content})
}

func (tr *transcript) edit(path string) {
	id := tr.tool("Edit", map[string]any{"file_path": path, "old_string": "a", "new_string": "b"})
	tr.add(map[string]any{"type": "user", "message": map[string]any{"content": []any{
		map[string]any{"type": "tool_result", "tool_use_id": id, "content": "The file has been updated."}}}})
}

func (tr *transcript) write() string {
	path := filepath.Join(tr.t.TempDir(), "t.jsonl")
	os.WriteFile(path, []byte(strings.Join(tr.lines, "\n")+"\n"), 0o600)
	return path
}

func TestReadTurn(t *testing.T) {
	tr := &transcript{t: t, cwd: "/p/app"}
	tr.prompt("an earlier request")
	tr.edit("/p/app/old.go")
	tr.bashError("go test ./...", "Exit code 1\nok old")

	tr.prompt("fix the login redirect test")
	tr.bash("cd /p/app && git status --short", " M auth.go", "") // only looking: left out
	tr.edit("/p/app/auth.go")
	tr.edit("/p/app/auth_test.go")
	tr.edit("/p/app/auth.go") // twice, listed once
	tr.bashError("go test ./...", "Exit code 1\n--- FAIL: TestRedirect (0.00s)\n    auth_test.go:42: want /home, got /login\nFAIL\nFAIL\tapp/auth\t0.01s")
	tr.bash("go test ./auth", "ok  \tapp/auth\t0.02s", "")
	tr.bashError("rm -rf build", "Permission to use Bash has been denied.")
	// A subagent's work isn't the turn's.
	tr.add(map[string]any{"type": "assistant", "isSidechain": true, "message": map[string]any{"content": []any{
		map[string]any{"type": "tool_use", "id": "side", "name": "Edit", "input": map[string]any{"file_path": "/p/app/side.go"}}}}})
	// A reminder Claude Code adds isn't a new prompt.
	tr.add(map[string]any{"type": "user", "isMeta": true, "message": map[string]any{"content": "Caveat: ..."}})
	tr.add(map[string]any{"type": "user", "message": map[string]any{"content": "<local-command-stdout>done</local-command-stdout>"}})

	got := readTurn(tr.write())
	if got.Prompt != "fix the login redirect test" {
		t.Errorf("prompt %q", got.Prompt)
	}
	if strings.Join(got.Edited, ",") != "auth.go,auth_test.go" {
		t.Errorf("edited %v", got.Edited)
	}
	if len(got.Commands) != 3 {
		t.Fatalf("commands %+v", got.Commands)
	}
	if c := got.Commands[0]; c.Exit != 1 || !strings.Contains(c.Line, "FAIL") {
		t.Errorf("failed test: %+v", c)
	}
	if c := got.Commands[1]; c.Exit != 0 || c.Line != "" {
		t.Errorf("passing test: %+v", c)
	}
	if c := got.Commands[2]; c.Note != "denied" {
		t.Errorf("denied: %+v", c)
	}
}

func TestReadTurnSlashCommand(t *testing.T) {
	tr := &transcript{t: t, cwd: "/p"}
	tr.prompt("first")
	tr.prompt("<command-name>/review</command-name>\n<command-args></command-args>")
	if got := readTurn(tr.write()); got.Prompt != "/review" {
		t.Errorf("prompt %q", got.Prompt)
	}
}

func TestErrorLine(t *testing.T) {
	for out, want := range map[string]string{
		"building\npanic: nil map\ngoroutine 1\n": "panic: nil map",
		"line one\nlast line\n\n":                 "last line",
		"":                                        "",
		"Error: cannot find module 'x'\nat foo.js": "Error: cannot find module 'x'",
	} {
		if got := errorLine(out); got != want {
			t.Errorf("errorLine(%q) = %q, want %q", out, got, want)
		}
	}
}

func TestReadOnlyCommand(t *testing.T) {
	for cmd, want := range map[string]bool{
		"ls -la":                          true,
		"cd /p && git status --short":     true,
		"command grep -n foo *.go | head": true,
		"sed -n '1,20p' main.go":          true,
		"FOO=1 rg x":                      true,
		"go test ./...":                   false,
		"cd /p && go build ./...":         false,
		"cat a.txt | sh":                  false,
		"git commit -m x":                 false,
		"sed -i '' s/a/b/ f":              false,
		"grep x f\nmake":                  false,
	} {
		if got := readOnlyCommand(cmd); got != want {
			t.Errorf("readOnlyCommand(%q) = %v", cmd, got)
		}
	}
}

func TestGitSummary(t *testing.T) {
	for out, want := range map[string]string{
		"# branch.oid abc\n# branch.head fix-login\n# branch.upstream origin/fix-login\n# branch.ab +2 -0\n1 .M N... 100644 100644 100644 a b auth.go\n1 .M N... 100644 100644 100644 a b auth_test.go\n? notes.txt\n": "branch fix-login, 2 files changed, 1 untracked, not committed, 2 ahead of upstream",
		"# branch.oid abc\n# branch.head main\n# branch.upstream origin/main\n# branch.ab +0 -3\n":                                                                                                                     "branch main, clean, 0 ahead of upstream, 3 behind",
		"# branch.oid abc\n# branch.head new-idea\n1 M. N... 100644 100644 100644 a b x.go\n":                                                                                                                          "branch new-idea, 1 file changed, not committed, not pushed",
		"# branch.oid abc\n# branch.head (detached)\n":                                                                                                                                                                 "detached HEAD, clean",
	} {
		if got := gitSummary([]byte(out)); got != want {
			t.Errorf("gitSummary:\n got %q\nwant %q", got, want)
		}
	}
}

func TestGitStateRealRepo(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	dir := t.TempDir()
	run := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	run("init", "-q", "-b", "main")
	os.WriteFile(filepath.Join(dir, "a.go"), []byte("package a\n"), 0o600)
	run("add", "a.go")
	run("commit", "-q", "-m", "first")
	os.WriteFile(filepath.Join(dir, "a.go"), []byte("package b\n"), 0o600)
	if got := gitState(dir); got != "branch main, 1 file changed, not committed, not pushed" {
		t.Errorf("gitState = %q", got)
	}
	if got := gitState(t.TempDir()); got != "" {
		t.Errorf("not a repo: %q", got)
	}
}

func TestRedact(t *testing.T) {
	for in, want := range map[string]string{
		`curl -H "Authorization: Bearer abc.def" https://api.x`:       `curl -H "Authorization: Bearer …" https://api.x`,
		`GITHUB_TOKEN=ghp_abcdefghijklmnopqrstuvwx gh pr list`:        `GITHUB_TOKEN=… gh pr list`,
		`export AWS_SECRET_ACCESS_KEY="a b c" && aws s3 ls`:           `export AWS_SECRET_ACCESS_KEY=… && aws s3 ls`,
		`git clone https://me:hunter2@github.com/x/y`:                 `git clone https://…@github.com/x/y`,
		`mysql --password=hunter2 -u root`:                            `mysql --password=… -u root`,
		`tool --api-key sk-ant-api03-abcdefghij run`:                  `tool --api-key … run`,
		`echo sk-ant-api03-abcdefghijklmnop`:                          `echo …`,
		`deploy eyJhbGciOiJIUzI1.eyJzdWIiOiIxMjM0.SflKxwRJSMeKKF2QT4`: `deploy …`,
		`go test ./... -run TestKeys`:                                 `go test ./... -run TestKeys`,
		`git log --oneline 9f37ce6`:                                   `git log --oneline 9f37ce6`,
	} {
		if got := redact(in); got != want {
			t.Errorf("redact(%q)\n got %q\nwant %q", in, got, want)
		}
	}
}

func TestBuildDigest(t *testing.T) {
	tr := &transcript{t: t, cwd: t.TempDir()} // not a repo: no Git line
	tr.prompt("deploy it with DEPLOY_TOKEN=abc123")
	tr.edit(filepath.Join(tr.cwd, "deploy.sh"))
	for i := 0; i < 10; i++ {
		tr.bash("make step"+string(rune('0'+i)), "", "")
	}
	tr.bashError("./deploy.sh", "Exit code 2\nerror: no route to host")
	d := buildDigest(Agent{Cwd: tr.cwd, Transcript: tr.write()})
	for _, want := range []string{
		"Prompt: deploy it with DEPLOY_TOKEN=…\n",
		"Edited: deploy.sh (1 file)\n",
		"Ran 3 more commands before these.\n",
		"Ran: make step3 -> exit 0\n",
		`Ran: ./deploy.sh -> exit 2, "error: no route to host"`,
		"PR: none",
	} {
		if !strings.Contains(d, want) {
			t.Errorf("digest lacks %q:\n%s", want, d)
		}
	}
	if strings.Contains(d, "abc123") || strings.Contains(d, "Git:") || strings.Contains(d, "make step2") {
		t.Errorf("digest:\n%s", d)
	}
	if len(d) > cardDigestLen {
		t.Errorf("digest is %d long", len(d))
	}
}
