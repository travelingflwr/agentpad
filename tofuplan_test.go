package main

import (
	"encoding/json"
	"testing"
)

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
		{"tofu apply $(cat f)", false, "", ""},
		{"echo tofu apply p", false, "", ""},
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
