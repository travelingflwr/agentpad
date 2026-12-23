package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"rsc.io/qr"
)

func TestStoryReadsIncrementally(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	first := `{"type":"permission-mode","permissionMode":"auto"}
{"type":"assistant","gitBranch":"main","message":{"content":[{"type":"tool_use","name":"Edit","input":{"file_path":"/p/a.go"}}]}}
{"type":"system","subtype":"away_summary","content":"Fixed the thing. Next, ship it. (turn off recaps in /config)"}
`
	os.WriteFile(path, []byte(first), 0o600)
	s := storyOf(path)
	if s.Mode != "auto" || s.Branch != "main" || s.Recap != "Fixed the thing. Next, ship it." || len(s.Files) != 1 {
		t.Fatalf("first read: %+v", s)
	}
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(`{"type":"pr-link","prNumber":7,"prUrl":"https://x/pull/7","prRepository":"me/x"}
{"type":"attachment","attachment":{"type":"edited_text_file","filename":"/p/b.go"}}
{"type":"attachment","attachment":{"type":"edited_text_file","filename":"/p/a.go"}}
{"type":"assistant","isSidechain":true,"gitBranch":"other"}
{"type":"system","subtype":"away_summary","content":"partial`)
	f.Close()
	s = storyOf(path)
	if s.PR == nil || s.PR.Number != 7 || s.Branch != "main" {
		t.Fatalf("second read: %+v", s)
	}
	if len(s.Files) != 2 || s.Files[0] != "/p/a.go" || s.Files[1] != "/p/b.go" {
		t.Fatalf("files: %v", s.Files)
	}
	if s.Recap != "Fixed the thing. Next, ship it." {
		t.Fatalf("a half-written line was read: %q", s.Recap)
	}
}

func TestTrailKeepsChangesOnly(t *testing.T) {
	trailOf("t1", "Reading a.go", testTime(1))
	trailOf("t1", "Reading a.go", testTime(2))
	got := trailOf("t1", "Running tests", testTime(3))
	if len(got) != 2 || got[0].Text != "Running tests" || got[1].Text != "Reading a.go" {
		t.Fatalf("trail: %+v", got)
	}
	if got := trailOf("t1", "", testTime(4)); len(got) != 2 {
		t.Fatalf("empty activity changed the trail: %+v", got)
	}
}

func TestFactsFromStatusLine(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	noteFacts([]byte(`{"session_id":"s1","model":{"display_name":"Opus 5.5"},"effort":{"level":"medium"},"cost":{"total_cost_usd":1.5,"total_lines_added":10,"total_lines_removed":2}}`))
	f, ok := factsOf("s1")
	if !ok || f.Cost.USD != 1.5 || f.Cost.LinesAdded != 10 || f.Model != "Opus 5.5" || f.Effort != "medium" {
		t.Fatalf("facts: %+v %v", f, ok)
	}
}

func testTime(s int) time.Time { return time.Unix(1_800_000_000+int64(s), 0) }

func TestStoryTitle(t *testing.T) {
	var s story
	s.consume([]byte(`{"type":"ai-title","aiTitle":"First"}`))
	s.consume([]byte(`{"type":"ai-title","aiTitle":"Better"}`))
	if s.Title != "Better" {
		t.Errorf("title %q", s.Title)
	}
	s.consume([]byte(`{"type":"custom-title","customTitle":"Mine"}`))
	s.consume([]byte(`{"type":"ai-title","aiTitle":"Later"}`))
	if s.Title != "Mine" {
		t.Errorf("your own name was lost: %q", s.Title)
	}
}

func TestQRRows(t *testing.T) {
	c, err := qr.Encode("nod://pair?c=1", qr.M)
	if err != nil {
		t.Fatal(err)
	}
	rows := qrRows(c)
	// Every code starts with a 7-module finder pattern in its corner.
	if len(rows) != c.Size || len(rows[0]) != c.Size || rows[0][:8] != "11111110" || rows[1][:8] != "10000010" {
		t.Errorf("%d rows, first %s", len(rows), rows[0])
	}
}
