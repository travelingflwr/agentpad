package main

import (
	"encoding/json"
	"os"
	"strconv"
	"testing"
)

var strconvQuote = strconv.Quote

func TestParseTofu(t *testing.T) {
	cases := []struct {
		cmd      string
		ok       bool
		verb     string
		planfile string
	}{
		{"tofu apply plan.tfplan", true, "apply", "plan.tfplan"},
		{"terraform -chdir=infra apply -input=false out.plan", true, "apply", "out.plan"},
		{"/opt/homebrew/bin/tofu apply", true, "apply", ""},
		{"tofu destroy -auto-approve", true, "destroy", ""},
		{"tofu apply plan.tfplan && rm -rf x", false, "", ""},
		{"cd ~/x && tofu apply destroy.tfplan", true, "apply", "destroy.tfplan"},
		{"cd a b && tofu apply p", false, "", ""},
		{"cd x && tofu apply p && rm y", false, "", ""},
		{"tofu apply $(cat f)", false, "", ""},
		{"echo tofu apply p", false, "", ""},
		{"tofu apply -no-color done.tfplan 2>&1 | grep -E '^Apply|destroyed'", true, "apply", "done.tfplan"},
		{"cd ~/x && tofu apply p 2>&1 | tail -n 5 | grep \"Apply\"", true, "apply", "p"},
		{"tofu apply p 2>&1", true, "apply", "p"},
		{"tofu apply p | grep x |sh", false, "", ""},
		{"tofu apply p | sh", false, "", ""},
		{"tofu apply p | grep x > out", false, "", ""},
		{"tofu apply p | grep \"$(id)\"", false, "", ""},
		{"tofu apply p | grep 'open", false, "", ""},
	}
	for _, c := range cases {
		tc, ok := parseTofu(c.cmd)
		if ok != c.ok || tc.verb != c.verb || tc.planfile != c.planfile {
			t.Errorf("%q: got %+v %v", c.cmd, tc, ok)
		}
	}
	if tc, _ := parseTofu("tofu plan -out=p"); tc.changesState() {
		t.Error("plan shouldn't count as changing state")
	}
}

func TestSummarise(t *testing.T) {
	raw := `{"resource_changes":[
	 {"address":"rex_window.a","change":{"actions":["create"]}},
	 {"address":"rex_window.b","change":{"actions":["delete","create"],"replace_paths":[["layout"]]}},
	 {"address":"rex_session.s","change":{"actions":["update"],"before":{"label":"x","id":"1"},"after":{"label":"y","id":"1"}}},
	 {"address":"rex_window.c","change":{"actions":["delete"]}},
	 {"address":"rex_window.d","change":{"actions":["no-op"]}}],
	 "output_changes":{"shape":{"actions":["update"]},"same":{"actions":["no-op"]}}}`
	var p planJSON
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		t.Fatal(err)
	}
	s := summarise(p)
	if s.counts != "1 to add · 1 to change · 1 to replace · 1 to destroy" {
		t.Errorf("counts: %q", s.counts)
	}
	want := []codeLine{
		{lnDel, "destroy rex_window.c"},
		{lnDel, "replace rex_window.b (layout changed)"},
		{lnPlain, "~ change rex_session.s: label"},
		{lnAdd, "add rex_window.a"},
		{lnNote, "outputs: shape"},
	}
	if len(s.lines) != len(want) {
		t.Fatalf("lines: %+v", s.lines)
	}
	for i := range want {
		if s.lines[i] != want[i] {
			t.Errorf("line %d: %+v, want %+v", i, s.lines[i], want[i])
		}
	}
}

func TestCarefulSheets(t *testing.T) {
	for _, c := range []struct {
		cmd    string
		sheet  bool
		danger bool
	}{
		{"tofu destroy -auto-approve", true, true},
		{"tofu apply", true, true},
		{"tofu apply plan.tfplan; echo done", true, true},
		{"FOO=1 terraform apply -auto-approve", true, true},
		{"tofu plan -out=p", false, false},
		{"ls", false, false},
	} {
		sh := &sheet{}
		got := tofuSheet(sh, c.cmd, "", t.TempDir())
		if got != c.sheet || sh.danger != c.danger {
			t.Errorf("%q: sheet %v danger %v", c.cmd, got, sh.danger)
		}
		if c.danger && newSheet(approvalRequest{Tool: "Bash", Cwd: t.TempDir(),
			Input:       []byte(`{"command":` + strconvQuote(c.cmd) + `}`),
			Suggestions: []byte(`[{"type":"addRules","rules":[{"toolName":"Bash","ruleContent":"tofu:*"}],"behavior":"allow","destination":"localSettings"}]`),
		}).always != "" {
			t.Errorf("%q: offers Always allow", c.cmd)
		}
		if false {
			t.Errorf("%q: sheet %v danger %v", c.cmd, got, sh.danger)
		}
	}
}

func TestShowsMore(t *testing.T) {
	for cmd, want := range map[string]bool{
		"cd x && tofu apply p.tfplan": true,
		"tofu destroy":                true,
		"tofu plan -out=p":            false,
		"ls -la":                      false,
	} {
		in := hookInput{ToolName: "Bash", ToolInput: []byte(`{"command":` + strconvQuote(cmd) + `}`)}
		if showsMore(in) != want {
			t.Errorf("%q: want %v", cmd, want)
		}
	}
}

func TestFindToolBarePath(t *testing.T) {
	if _, err := os.Stat("/opt/homebrew/bin/tofu"); err != nil {
		t.Skip("no Homebrew tofu here")
	}
	t.Setenv("PATH", "/usr/bin:/bin:/usr/sbin:/sbin")
	if p, err := findTool("tofu"); err != nil || p != "/opt/homebrew/bin/tofu" {
		t.Errorf("got %q, %v", p, err)
	}
}
