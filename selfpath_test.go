package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// Under launchd PATH is bare; rex in ~/.local/bin is found anyway.
func TestFindRexWithBarePath(t *testing.T) {
	home := t.TempDir()
	bin := filepath.Join(home, ".local", "bin")
	os.MkdirAll(bin, 0o755)
	os.WriteFile(filepath.Join(bin, "rex"), []byte("#!/bin/sh\n"), 0o755)
	t.Setenv("HOME", home)
	// Not the real /usr/bin: a Linux package puts rex there.
	t.Setenv("PATH", t.TempDir())
	findRex()
	got, err := exec.LookPath("rex")
	if err != nil || got != filepath.Join(bin, "rex") {
		t.Fatalf("rex at %q (%v)", got, err)
	}
}
