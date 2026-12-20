package main

// Rex, reached through the rex CLI and its control API.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"sync"
)

const shellFlavor = "com.superlogical.terminal.shell"

func inRex() bool { return rexSession() != "" }

var rexSessionCache struct {
	sync.Once
	id string
}

// rexSession is the Rex session this process runs in. Rex stopped setting
// REX_SESSION in server preview.23 (2026-11-23); new terminals set only
// REX_BLOCK, so the session is looked up from the block, once per process.
func rexSession() string {
	if v := os.Getenv("REX_SESSION"); v != "" {
		return v
	}
	rexSessionCache.Do(func() {
		block := os.Getenv("REX_BLOCK")
		if block == "" {
			return
		}
		out, err := exec.Command("rex", "block", "inspect", block, "--json").Output()
		if err != nil {
			return
		}
		var res struct {
			SessionID string `json:"session_id"`
		}
		if json.Unmarshal(out, &res) == nil {
			rexSessionCache.id = res.SessionID
		}
	})
	return rexSessionCache.id
}

// rexAPI calls a control API method. server is a Rex server address (from
// REX_SERVER), or "" for the one this process belongs to.
func rexAPI(server, method string, args any, out any) error {
	data, err := json.Marshal(args)
	if err != nil {
		return err
	}
	argv := []string{"api", "call"}
	if server != "" {
		argv = append(argv, "-S", server)
	}
	cmd := exec.Command("rex", append(argv, method, string(data))...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	res, err := cmd.Output()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("rex %s: %s", method, strings.SplitN(msg, "\n", 2)[0])
	}
	if out != nil {
		return json.Unmarshal(res, out)
	}
	return nil
}

// paneCommand is argv wrapped so it runs with this process's environment
// rather than the Rex server's.
func paneCommand(argv ...string) []string {
	cmd := []string{"/usr/bin/env"}
	for _, k := range []string{"PATH", "HOME", "LANG", "XDG_STATE_HOME", "XDG_CONFIG_HOME", "AGENTPAD_SCALE", "AGENTPAD_THEME", "AGENTPAD_SURFACES"} {
		if v, ok := os.LookupEnv(k); ok {
			cmd = append(cmd, k+"="+v)
		}
	}
	return append(cmd, argv...)
}

type rect [4]float64 // x, y, w, h as fractions of the window

// floatPane opens argv in a new floating layer of session's active window
// and returns the layer and block IDs. The layer goes away when argv exits.
func floatPane(server, session, label string, argv []string, bounds rect, focus bool) (layer, block string, err error) {
	var res struct {
		LayerID  string   `json:"layer_id"`
		BlockIDs []string `json:"block_ids"`
	}
	err = rexAPI(server, "session.new_layer", map[string]any{
		"session_id": session,
		"bounds":     bounds,
		"focus":      focus,
		"layout": map[string]any{"block": map[string]any{
			"flavor":  shellFlavor,
			"label":   label,
			"options": map[string]any{"command": argv, "login": false, "cwd": stateDir()},
		}},
	}, &res)
	if err != nil {
		return "", "", err
	}
	if len(res.BlockIDs) == 0 {
		return res.LayerID, "", errors.New("rex made a floating layer with no pane")
	}
	return res.LayerID, res.BlockIDs[0], nil
}

// waitBlock returns when the program in block exits.
func waitBlock(server, session, block string) {
	argv := []string{"wait"}
	if server != "" {
		argv = append(argv, "-S", server)
	}
	exec.Command("rex", append(argv, "-s", session, block)...).Run()
}

func closeLayer(server, session, layer string) {
	rexAPI(server, "session.close_layer", map[string]any{"session_id": session, "layer_id": layer}, nil)
}

func focusBlock(server, session, block string) error {
	return rexAPI(server, "session.focus_block", map[string]any{"session_id": session, "block_id": block}, nil)
}

// showBlock asks this Mac's Rex app, the one showing from (this pane's
// session), to bring block forward: its session, and the tab it's in.
// Focusing a block only moves the focus inside its own tab; an app looking at
// another session or tab wouldn't see it. Apps on other machines are left
// alone. Without Remote Control the app refuses: that's the user's setting.
func showBlock(from, session, block string) error {
	args := map[string]any{"session_id": session}
	if v, err := viewSession("", session); err == nil {
		for _, w := range v.Windows {
			for _, l := range w.Layers {
				for _, b := range l.Blocks {
					if b.BlockID == block {
						args["window_id"] = w.WindowID
					}
				}
			}
		}
	}
	var list struct {
		Clients []struct {
			ID   string `json:"client_id"`
			Info struct {
				Platform string `json:"platform"`
			} `json:"info"`
			Principal struct {
				Kind string `json:"kind"`
			} `json:"principal"`
			Sessions []string `json:"session_ids"`
		} `json:"clients"`
	}
	if err := rexAPI("", "client.list", map[string]any{"kinds": []string{"app"}}, &list); err != nil {
		return err
	}
	platform := map[string]string{"darwin": "macos"}[runtime.GOOS]
	asked := false
	for _, c := range list.Clients {
		if c.Principal.Kind != "peer" || (platform != "" && c.Info.Platform != platform) || !slices.Contains(c.Sessions, from) {
			continue
		}
		asked = true
		if err := rexAPI("", "client.perform", map[string]any{"client_id": c.ID, "action": "session.select",
			"args": args, "origin": "api"}, nil); err != nil {
			return err
		}
	}
	if !asked {
		return fmt.Errorf("no Rex app here is showing this board")
	}
	return nil
}

type sessionView struct {
	ActiveWindow string `json:"active_window_id"`
	Windows      []struct {
		WindowID string `json:"window_id"`
		Label    string `json:"label"`
		Focused  string `json:"focused_block_id"`
		Layers   []struct {
			LayerID string `json:"layer_id"`
			Kind    string `json:"kind"`
			State   string `json:"state"`
			Blocks  []struct {
				BlockID string `json:"block_id"`
				Label   string `json:"label"`
			} `json:"blocks"`
		} `json:"layers"`
	} `json:"windows"`
}

func viewSession(server, session string) (sessionView, error) {
	var v sessionView
	err := rexAPI(server, "session.view", map[string]any{"session_id": session}, &v)
	return v, err
}

// focusedBlock is the block that has focus in the session's active window.
func (v sessionView) focusedBlock() string {
	for _, w := range v.Windows {
		if w.WindowID == v.ActiveWindow {
			return w.Focused
		}
	}
	return ""
}

// windowOf is the window holding block, and its label.
func (v sessionView) windowOf(block string) (id, label string) {
	for _, w := range v.Windows {
		for _, l := range w.Layers {
			for _, b := range l.Blocks {
				if b.BlockID == block {
					return w.WindowID, w.Label
				}
			}
		}
	}
	return "", ""
}

// lookingAt reports whether you're looking at a pane: its session is open
// in a Rex app, and the pane has focus in that session's active window.
func lookingAt(session, block string, watched []string) bool {
	if session == "" || block == "" || !contains(watched, session) {
		return false
	}
	v, err := viewSession("", session)
	return err == nil && v.focusedBlock() == block
}

// watchedSessions are the sessions a Rex app (not a CLI) has open: where
// you are looking.
func watchedSessions(server string) []string {
	var res struct {
		Clients []struct {
			Info struct {
				Kind string `json:"kind"`
			} `json:"info"`
			State    string   `json:"connection_state"`
			Sessions []string `json:"session_ids"`
		} `json:"clients"`
	}
	if rexAPI(server, "client.list", map[string]any{}, &res) != nil {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	// The most recently connected app first: that's usually the one in hand.
	for i := len(res.Clients) - 1; i >= 0; i-- {
		c := res.Clients[i]
		if c.Info.Kind != "app" || c.State != "connected" {
			continue
		}
		for _, s := range c.Sessions {
			if !seen[s] {
				seen[s] = true
				out = append(out, s)
			}
		}
	}
	return out
}
