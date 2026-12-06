package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNotices(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	drop := func(id, body string) error {
		r, w, _ := os.Pipe()
		w.WriteString(body)
		w.Close()
		old := os.Stdin
		os.Stdin = r
		defer func() { os.Stdin = old }()
		return runNotice([]string{id})
	}
	if err := drop("one", `{"title":"First","at":"2026-12-06T10:00:00Z"}`); err != nil {
		t.Fatal(err)
	}
	if err := drop("two", `{"title":"Second","lines":[{"op":"-","text":"gone"}],"at":"2026-12-06T11:00:00Z"}`); err != nil {
		t.Fatal(err)
	}
	if err := drop("bad/id", `{"title":"x"}`); err == nil {
		t.Error("took an unsafe id")
	}
	if err := drop("notitle", `{}`); err == nil {
		t.Error("took a notice with no title")
	}
	ns := loadNotices()
	if len(ns) != 2 || ns[0].ID != "two" || ns[1].ID != "one" {
		t.Fatalf("got %+v", ns)
	}
	// A file whose id doesn't match its name is ignored.
	os.WriteFile(filepath.Join(noticesDir(), "three.json"), []byte(`{"id":"other","title":"x"}`), 0o600)
	if len(loadNotices()) != 2 {
		t.Error("loaded a mismatched notice")
	}
	if err := runNotice([]string{"--clear", "two"}); err != nil {
		t.Fatal(err)
	}
	if err := runNotice([]string{"--clear", "two"}); err != nil {
		t.Error("clearing twice should be fine")
	}
	if ns := loadNotices(); len(ns) != 1 || !strings.EqualFold(ns[0].Title, "first") {
		t.Fatalf("after clear: %+v", ns)
	}
}
