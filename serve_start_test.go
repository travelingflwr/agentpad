package main

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A slow Tailscale must not keep apps on this machine waiting.
func TestBridgeAnswersHereBeforeTailscale(t *testing.T) {
	bin := t.TempDir()
	asked := filepath.Join(bin, "asked")
	script := "#!/bin/sh\n: > " + asked + "\nexec /bin/sleep 20\n"
	if err := os.WriteFile(filepath.Join(bin, "tailscale"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()

	done := make(chan error, 1)
	go func() { done <- serve(port, false) }()
	deadline := time.Now().Add(5 * time.Second)
	for !fileExists(asked) || !serveRunning() {
		if time.Now().After(deadline) {
			t.Fatal("no bridge on this machine while Tailscale is slow")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, _, err := pairingLink(port, false); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Errorf("pairing before Tailscale has answered: %v", err)
	}
	syscall.Kill(os.Getpid(), syscall.SIGTERM)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the bridge didn't stop")
	}
}
