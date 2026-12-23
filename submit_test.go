package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeRex puts a rex on PATH that logs its arguments, one call a line, and
// returns a way to read them. An old one doesn't know send --submit.
func fakeRex(t *testing.T, old bool) func() []string {
	dir := t.TempDir()
	log := filepath.Join(dir, "log")
	script := "#!/bin/sh\n"
	if old {
		script += `case "$*" in *--submit*) echo "Error: unknown flag: --submit" >&2; exit 1;; esac` + "\n"
	}
	script += `case "$*" in *missing*) echo "Error: no such block" >&2; exit 1;; esac` + "\n"
	script += `printf '%s|' "$@" | tr '\n' '~' >>` + log + "\necho >>" + log + "\n"
	if err := os.WriteFile(filepath.Join(dir, "rex"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":/usr/bin:/bin")
	return func() []string {
		data, _ := os.ReadFile(log)
		return strings.Split(strings.TrimSpace(string(data)), "\n")
	}
}

func TestSubmitText(t *testing.T) {
	calls := fakeRex(t, false)
	if err := submitText("s", "b", "hi"); err != nil {
		t.Fatal(err)
	}
	if got := calls(); len(got) != 1 || got[0] != "send|--submit|-s|s|-b|b|--|hi|" {
		t.Errorf("new rex: %q", got)
	}
	if err := submitText("s", "missing", "hi"); err == nil {
		t.Error("a missing pane is no error")
	}
}

func TestSubmitTextOnAnOlderRex(t *testing.T) {
	calls := fakeRex(t, true)
	// The text can't end the paste itself and go on as key presses.
	if err := submitText("s", "b", "one\ntwo\x1b[201~"); err != nil {
		t.Fatal(err)
	}
	got := calls()
	if len(got) != 2 || got[0] != "send|-s|s|-b|b|--|\x1b[200~one~two[201~\x1b[201~|" || got[1] != "send-key|-s|s|-b|b|enter|" {
		t.Errorf("old rex: %q", got)
	}
	if err := submitText("s", "missing", "hi"); err == nil {
		t.Error("a missing pane is no error")
	}
}
