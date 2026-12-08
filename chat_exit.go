package main

// Leaving a chat. A chat that started its own Claude Code ends it when it
// closes, so closing chats doesn't leave Claude Codes running out of sight.
// A chat attached to a Claude Code with --block leaves it alone.

import (
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"
)

// engineStopper returns the function a chat calls as it closes: it ends the
// engine if the chat started it, once, however the chat closes.
func engineStopper(owned bool, session, block string) func(gently bool) {
	if !owned {
		return func(bool) {}
	}
	var once sync.Once
	return func(gently bool) { once.Do(func() { stopEngine(session, block, gently) }) }
}

// stopEngine ends the Claude Code in block and the Rex session that holds
// it. Gently, it first stops any turn and asks Claude Code to quit (/exit),
// as you would, and waits a moment; then it ends the session if anything is
// left. It never touches the session this chat runs in.
func stopEngine(session, block string, gently bool) {
	if !strings.HasPrefix(session, "session:") || session == rexSession() {
		return
	}
	if gently && blockAlive(session, block) {
		sendKey(session, block, "escape")
		exec.Command("rex", "send", "-s", session, "-b", block, "--submit", "--", "/exit").Run()
		for end := time.Now().Add(2 * time.Second); time.Now().Before(end) && blockAlive(session, block); {
			time.Sleep(150 * time.Millisecond)
		}
	}
	// Run apart from this process, so it finishes even if the pane is
	// being torn down around it.
	kill := exec.Command("rex", "kill", session)
	kill.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if kill.Start() == nil {
		go kill.Wait()
	}
	logf("chat ended its Claude Code (%s)", session)
}

// blockAlive reports whether a Rex pane still exists. Rex looks only in the
// caller's own session unless it's told which one.
func blockAlive(session, block string) bool {
	return exec.Command("rex", "block", "inspect", "-s", session, block, "--json").Run() == nil
}

// engineGone closes when the engine's pane goes away: Claude Code quit
// (/exit, say) or someone closed its session.
func engineGone(session, block string) <-chan struct{} {
	gone := make(chan struct{})
	go func() {
		for misses := 0; ; {
			time.Sleep(2 * time.Second)
			if blockAlive(session, block) {
				misses = 0
				continue
			}
			// Twice in a row, so one slow answer from Rex doesn't close a chat.
			if misses++; misses >= 2 {
				close(gone)
				return
			}
		}
	}()
	return gone
}

// hangups delivers the signals a closing pane sends, so the chat can end its
// engine before it goes.
func hangups() <-chan os.Signal {
	c := make(chan os.Signal, 1)
	signal.Notify(c, syscall.SIGHUP, syscall.SIGTERM, syscall.SIGINT)
	return c
}
